#!/usr/bin/env bash
# Verifies the checksum manifest, unpacks both archives, checks structure
# against the mandatory file list plus the embedded version, and checks that
# the binary is a regular executable 64-bit x86-64 ELF with no dynamic
# interpreter.
# A non-root x86_64 caller also runs `abx version` from the unpacked binary
# archive. A root caller skips that, since abx refuses to run as root; a
# non-root caller on another host architecture skips only with --skip-exec.
# usage: bash scripts/package-smoke.sh [--skip-exec] [dir]   (default: dist)
set -euo pipefail
script=$(readlink -f -- "${BASH_SOURCE[0]}")
root=$(cd -- "$(dirname -- "$script")/.." && pwd -P)
cd -- "$root"
skip_exec=0
dir=dist
dir_set=0
for arg in "$@"; do
    case "$arg" in
    --skip-exec) skip_exec=1 ;;
    -*)
        printf 'error: unknown option %s\nusage: bash scripts/package-smoke.sh [--skip-exec] [dir]\n' "$arg" >&2
        exit 2
        ;;
    *)
        if [ "$dir_set" -eq 1 ]; then
            printf 'error: more than one archive directory\n' >&2
            exit 2
        fi
        dir=$arg
        dir_set=1
        ;;
    esac
done
version=$(<internal/app/VERSION)

check_amd64_elf() {
    local file=$1 header machine type
    local -a bytes
    header=$(od -An -v -t u1 -N 20 "$file" | LC_ALL=C tr -s '[:space:]' ' ')
    read -r -a bytes <<< "$header"
    if [ "${#bytes[@]}" -ne 20 ] ||
        [ "${bytes[0]}" -ne 127 ] || [ "${bytes[1]}" -ne 69 ] ||
        [ "${bytes[2]}" -ne 76 ] || [ "${bytes[3]}" -ne 70 ] ||
        [ "${bytes[4]}" -ne 2 ] || [ "${bytes[5]}" -ne 1 ] ||
        [ "${bytes[6]}" -ne 1 ]; then
        printf 'error: %s is not a 64-bit little-endian ELF file\n' "$file" >&2
        exit 1
    fi
    type=$((bytes[16] + 256 * bytes[17]))
    # The shipped build is a static non-PIE executable. ET_DYN also covers
    # shared objects, and a shared object with no PT_INTERP would otherwise
    # pass when execution is skipped (root or a non-x86_64 host).
    if [ "$type" -ne 2 ]; then
        printf 'error: %s is ELF type %d, want an executable (2)\n' "$file" "$type" >&2
        exit 1
    fi
    machine=$((bytes[18] + 256 * bytes[19]))
    if [ "$machine" -ne 62 ]; then
        printf 'error: %s is ELF machine %d, want x86-64 (62)\n' "$file" "$machine" >&2
        exit 1
    fi
}

# A static binary must not request a dynamic interpreter. Parse the program
# header table with od: no readelf or objdump dependency on a release host.
check_no_interp() {
    local file=$1 phoff phentsize phnum i type
    phoff=$(od -An -v -t u8 -j 32 -N 8 "$file" | LC_ALL=C tr -d '[:space:]')
    phentsize=$(od -An -v -t u2 -j 54 -N 2 "$file" | LC_ALL=C tr -d '[:space:]')
    phnum=$(od -An -v -t u2 -j 56 -N 2 "$file" | LC_ALL=C tr -d '[:space:]')
    if [ -z "$phoff" ] || [ -z "$phentsize" ] || [ -z "$phnum" ] || [ "$phentsize" -lt 4 ]; then
        printf 'error: %s has an invalid ELF program header table\n' "$file" >&2
        exit 1
    fi
    for ((i = 0; i < phnum; i++)); do
        type=$(od -An -v -t u4 -j $((phoff + i * phentsize)) -N 4 "$file" | LC_ALL=C tr -d '[:space:]')
        if [ -z "$type" ]; then
            printf 'error: %s has a truncated ELF program header table\n' "$file" >&2
            exit 1
        fi
        if [ "$type" -eq 3 ]; then
            printf 'error: %s requests a dynamic interpreter (PT_INTERP); expected a static binary\n' "$file" >&2
            exit 1
        fi
    done
}
for f in "abx-$version-linux-amd64.tar.gz" "abx-$version-source.tar.gz" "abx-$version-SHA256SUMS"; do
    test -f "$dir/$f" || {
        printf "error: %s is missing; run 'make package' first\n" "$dir/$f" >&2
        exit 1
    }
done
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT HUP INT TERM
(cd "$dir" && sha256sum -c "abx-$version-SHA256SUMS")
# A manifest that lists a duplicate or a substituted name still verifies; the
# name set catches a hand-edited or truncated file that would leave an archive
# unchecked, and reads a manifest without a trailing newline correctly.
manifest="$dir/abx-$version-SHA256SUMS"
want=$(printf '%s\n' "abx-$version-linux-amd64.tar.gz" "abx-$version-source.tar.gz" | LC_ALL=C sort)
got=$(awk '{print $2}' "$manifest" | LC_ALL=C sort)
if [ "$got" != "$want" ]; then
    printf 'error: %s lists unexpected entries:\n%s\nexpected:\n%s\n' "$manifest" "$got" "$want" >&2
    exit 1
fi
# Extract with the archived modes: the exact-mode check below is about what
# packaging put in the archive, not about the caller's umask, which GNU tar
# applies for a non-root extractor without -p.
tar -xpzf "$dir/abx-$version-linux-amd64.tar.gz" -C "$work"
binary="$work/abx-$version-linux-amd64/abx"
if [ -L "$binary" ]; then
    printf 'error: %s is a symlink, want a regular file\n' "$binary" >&2
    exit 1
fi
test -f "$binary"
test -x "$binary"
check_amd64_elf "$binary"
check_no_interp "$binary"
if [ "$skip_exec" -eq 1 ]; then
    echo "note: execution skipped by --skip-exec; structure and ELF checks still ran"
elif [ "$(id -u)" -eq 0 ]; then
    echo "note: built as root, so the archive was not executed: abx refuses to run as root, which is the correct behaviour, not a broken archive"
elif [ "$(uname -m)" = "x86_64" ]; then
    "$binary" version > "$work/version.out"
    printf 'abx %s\n' "$version" | cmp -s - "$work/version.out"
else
    printf 'error: archive is linux-amd64 and host is %s; pass --skip-exec to skip execution explicitly\n' "$(uname -m)" >&2
    exit 1
fi
test -f "$work/abx-$version-linux-amd64/LICENSE"
test -f "$work/abx-$version-linux-amd64/THIRD_PARTY_LICENSES"
test -f "$work/abx-$version-linux-amd64/README.md"
test -f "$work/abx-$version-linux-amd64/README.ru.md"
test -f "$work/abx-$version-linux-amd64/CHANGELOG.md"
test -d "$work/abx-$version-linux-amd64/docs"
test -d "$work/abx-$version-linux-amd64/docs/ru"
test ! -e "$work/abx-$version-linux-amd64/AGENTS.md"
test ! -e "$work/abx-$version-linux-amd64/AGENTS.ru.md"
tar -xpzf "$dir/abx-$version-source.tar.gz" -C "$work"
test -d "$work/abx-$version-source/cmd"
test -d "$work/abx-$version-source/internal"
test -d "$work/abx-$version-source/scripts"
test -d "$work/abx-$version-source/docs"
test -d "$work/abx-$version-source/.github"
test -f "$work/abx-$version-source/go.mod"
test -f "$work/abx-$version-source/go.sum"
test -f "$work/abx-$version-source/Makefile"
test -f "$work/abx-$version-source/README.md"
test -f "$work/abx-$version-source/README.ru.md"
test -f "$work/abx-$version-source/AGENTS.md"
test -f "$work/abx-$version-source/AGENTS.ru.md"
test -f "$work/abx-$version-source/CHANGELOG.md"
test -f "$work/abx-$version-source/LICENSE"
test -f "$work/abx-$version-source/THIRD_PARTY_LICENSES"
test -f "$work/abx-$version-source/.gitignore"
test -f "$work/abx-$version-source/.golangci.yml"
test "$(cat "$work/abx-$version-source/internal/app/VERSION")" = "$version"
# The source-tree links-check cannot see the different root set of the binary
# archive: a docs link to AGENTS.md resolves in the checkout but not after
# packaging. Check both unpacked trees with the set of files each one ships.
python3 scripts/check-links.py "$work/abx-$version-linux-amd64"
python3 scripts/check-links.py "$work/abx-$version-source"
# Each archive's member list must match its unpacked tree member for member,
# and every member must stay inside the archive's own prefix: a duplicate
# entry, a path escaping the prefix, or an added top-level path fails these
# checks.
for name in "abx-$version-linux-amd64" "abx-$version-source"; do
    listing=$(tar -tzf "$dir/$name.tar.gz")
    members=$(printf '%s\n' "$listing" | wc -l)
    unpacked=$(find "$work/$name" | wc -l)
    if [ "$members" -ne "$unpacked" ]; then
        printf 'error: %s lists %s members, %s entries extracted\n' "$name.tar.gz" "$members" "$unpacked" >&2
        exit 1
    fi
    # The prefix is literal: a regex would let version dots, or any future
    # metacharacter, match foreign members. Here-string, not a pipe: awk exits
    # at the first offending member and the writer would take SIGPIPE under
    # pipefail.
    bad=$(awk -v n="$name" '$0 != n && index($0, n "/") != 1 { print; exit }' <<< "$listing")
    if [ -n "$bad" ]; then
        printf 'error: %s contains a member outside %s/: %s\n' "$name.tar.gz" "$name" "$bad" >&2
        exit 1
    fi
    top=$(printf '%s\n' "$listing" | awk -F/ '{print $2}' | grep -v '^$' | LC_ALL=C sort -u | tr '\n' ' ')
    top=${top% }
    case "$name" in
    "abx-$version-source") want=".github .gitignore .golangci.yml AGENTS.md AGENTS.ru.md CHANGELOG.md LICENSE Makefile README.md README.ru.md THIRD_PARTY_LICENSES cmd docs go.mod go.sum internal scripts" ;;
    *) want="CHANGELOG.md LICENSE README.md README.ru.md THIRD_PARTY_LICENSES abx docs" ;;
    esac
    if [ "$top" != "$want" ]; then
        printf 'error: %s top-level entries are "%s", expected "%s"\n' "$name.tar.gz" "$top" "$want" >&2
        exit 1
    fi
done
# Packaging must keep every shell and Python tool at mode 0755 in the source
# archive. "executable" alone would also accept 0700, 0750 or 0777, and 0755 is
# the mode the project promises for scripts/*.sh. The tools that make check
# runs from the source tree are required first: an archive with an empty (or
# partial) scripts/ would otherwise make the mode loop below check nothing and
# still print ok.
for required in scripts/package.sh scripts/package-smoke.sh scripts/check-links.py; do
    if [ ! -f "$work/abx-$version-source/$required" ]; then
        printf 'error: %s is missing from the source archive\n' "$required" >&2
        exit 1
    fi
done
for tool in "$work/abx-$version-source"/scripts/*.sh "$work/abx-$version-source"/scripts/*.py; do
    [ -e "$tool" ] || continue
    mode=$(stat -c %a "$tool")
    [ "$mode" = 755 ] || {
        printf 'error: %s must stay 0755, not %s\n' "${tool#"$work/abx-$version-source/"}" "$mode" >&2
        exit 1
    }
done
(cd "$work/abx-$version-source" && CGO_ENABLED=0 go build -trimpath -buildvcs=false -o /dev/null ./cmd/abx)
printf 'package smoke ok: %s\n' "$version"
