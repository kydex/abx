package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSystemSourcesKeepArchTrustAndRejectProtectedOverlap(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"usr", "etc/ssl/certs", "etc/ca-certificates/extracted"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	bundle := filepath.Join(root, "etc/ca-certificates/extracted/tls-ca-bundle.pem")
	if err := os.WriteFile(bundle, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../ca-certificates/extracted/tls-ca-bundle.pem", filepath.Join(root, "etc/ssl/certs/ca-certificates.crt")); err != nil {
		t.Fatal(err)
	}
	in := fixture(t)
	if err := in.discoverSystem(root); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range in.System() {
		if s.Target == "/etc/ca-certificates" {
			found = true
			if s.Path != filepath.Join(root, "etc/ca-certificates") {
				t.Fatal(s)
			}
		}
	}
	if !found {
		t.Fatal("Arch trust source omitted")
	}
	for _, protected := range []string{"home", "data"} {
		other := fixture(t)
		if protected == "home" {
			other.account.Home = filepath.Join(root, "usr/private")
		} else {
			other.paths.Root = filepath.Join(root, "usr/private")
		}
		if err := other.discoverSystem(root); err == nil {
			t.Fatalf("exported %s through /usr", protected)
		}
	}
}

// A real compatibility directory that add() refuses must abort discovery:
// without the condition the failure was swallowed and the sandbox silently
// lost /bin. A FIFO reaches add() (not the symlink branch) and is refused by
// retain.
func TestCompatDirectoryAddFailureIsReturned(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"usr", "etc"} {
		if err := os.Mkdir(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mkfifo(filepath.Join(root, "bin"), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	in := fixture(t)
	if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "unsupported source") {
		t.Fatalf("compat add() failure = %v", err)
	}
}

func TestCompatSymlinkRevalidationDetectsSwap(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/bin", filepath.Join(root, "bin")); err != nil {
		t.Fatal(err)
	}
	in := fixture(t)
	if err := in.discoverSystem(root); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "bin")
	want, ok := in.links[link]
	if !ok || want == "" {
		t.Fatalf("compat symlink not recorded: %#v", in.links)
	}
	if err := in.Revalidate(); err != nil {
		t.Fatalf("unchanged compat symlink rejected: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr", link); err != nil {
		t.Fatal(err)
	}
	if err := in.Revalidate(); err == nil {
		t.Fatal("swapped compat symlink accepted")
	}
}

// A compatibility link can pass the text rule and still land outside the
// mounted tree: the text names one hop, and /usr itself may continue the chain
// with a link the text does not show. Such a link would appear inside the
// sandbox pointing at a directory it creates empty.
func TestCompatLinkResolvingOutsideMountedUsrRefused(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"usr", "opt"} {
		if err := os.Mkdir(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../opt", filepath.Join(root, "usr/lib")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	in := fixture(t)
	if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "outside mounted system sources") {
		t.Fatalf("compat link resolving outside the mounted /usr accepted: %v", err)
	}
}

// Missing host resources are skipped silently, and a dangling /etc entry is a
// resource that is absent, not a failure: it resolves nowhere, so there is
// nothing to mount and no reason to abort the session. The compat links keep
// their own stricter rule (TestDiscoverSystemRejectsUnsafeCompatLinks).
func TestDiscoverSystemSkipsDanglingCandidate(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"usr", "etc"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	broken := filepath.Join(root, "etc", "resolv.conf")
	if err := os.Symlink(filepath.Join(root, "missing-target"), broken); err != nil {
		t.Fatal(err)
	}
	in := fixture(t)
	if err := in.discoverSystem(root); err != nil {
		t.Fatalf("dangling candidate aborted discovery: %v", err)
	}
	for _, s := range in.System() {
		if s.Path == broken || s.Target == "/etc/resolv.conf" {
			t.Fatalf("dangling candidate was mounted: %+v", s)
		}
	}
}

func TestDiscoverSystemSkipsNotDirectoryCandidate(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"usr", "etc"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	notDirectory := filepath.Join(root, "etc", "resolv.conf")
	if err := os.Symlink(filepath.Join(blocker, "child"), notDirectory); err != nil {
		t.Fatal(err)
	}
	in := fixture(t)
	if err := in.discoverSystem(root); err != nil {
		t.Fatalf("non-directory candidate aborted discovery: %v", err)
	}
	for _, s := range in.System() {
		if s.Path == notDirectory || s.Target == "/etc/resolv.conf" {
			t.Fatalf("non-directory candidate was mounted: %+v", s)
		}
	}
}

func TestDiscoverSystemSkipsCyclicCandidate(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"usr", "etc"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cyclic := filepath.Join(root, "etc", "localtime")
	if err := os.Symlink("localtime", cyclic); err != nil {
		t.Fatal(err)
	}
	in := fixture(t)
	if err := in.discoverSystem(root); err != nil {
		t.Fatalf("cyclic candidate aborted discovery: %v", err)
	}
	for _, s := range in.System() {
		if s.Path == cyclic || s.Target == "/etc/localtime" {
			t.Fatalf("cyclic candidate was mounted: %+v", s)
		}
	}
}

// The login shell's visibility list is static while the mounted roots come
// from hostSystemLayout. A new mountable root without a matching entry here
// would refuse a valid shell with "outside read-only system mounts".
func TestVisibleRootsCoverDiscoverableLayout(t *testing.T) {
	roots := append([]string{hostSystemLayout.usr}, hostSystemLayout.compat...)
	for _, root := range roots {
		if !visibleInSandbox(root) {
			t.Errorf("mountable system root %q is not visible to login shells", root)
		}
	}
	// These optional /etc directories may be absent on the test host. Their
	// entries in the static allowlist must be checked even when the real
	// directory is missing, so /etc/pki on a minimal CI image is still pinned.
	for _, name := range []string{"ssl", "ca-certificates", "pki", "ld.so.conf.d"} {
		if !visibleInSandbox("/etc/" + name) {
			t.Errorf("optional /etc root %q is not visible to login shells", name)
		}
	}
	for _, name := range hostSystemLayout.etc {
		info, err := os.Stat("/etc/" + name)
		if err != nil || !info.IsDir() {
			continue
		}
		if !visibleInSandbox("/etc/" + name) {
			t.Errorf("mountable /etc directory %q is not visible to login shells", name)
		}
	}
}

func TestSkillsRejectIntermediateSymlinks(t *testing.T) {
	for _, level := range []string{"shared", "agents"} {
		t.Run(level, func(t *testing.T) {
			in := fixture(t)
			path := in.paths.Shared
			if level == "agents" {
				path = filepath.Dir(in.paths.SharedSkills)
			}
			if err := os.Rename(path, path+"-saved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+"-saved", path); err != nil {
				t.Fatal(err)
			}
			if err := in.observeSkills(); err == nil {
				t.Fatal("accepted intermediate link")
			}
		})
	}
}

func TestAlternativesRetainedAndProtectedTargetsRejected(t *testing.T) {
	for _, protected := range []bool{false, true} {
		t.Run(fmt.Sprint(protected), func(t *testing.T) {
			root := t.TempDir()
			for _, p := range []string{"usr", "etc"} {
				if err := os.Mkdir(filepath.Join(root, p), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			in := fixture(t)
			path := filepath.Join(root, "etc/alternatives")
			if protected {
				if err := os.Symlink(in.account.Home, path); err != nil {
					t.Fatal(err)
				}
				// Pin the refusal text: removing the overlap condition makes
				// discoverSystem accept the link outright, and a reworded
				// message must not slip through silently either.
				if err := in.discoverSystem(root); err == nil ||
					!strings.Contains(err.Error(), "protected data overlaps system source") {
					t.Fatalf("exposed protected home: %v", err)
				}
				return
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := in.discoverSystem(root); err != nil {
				t.Fatal(err)
			}
			for _, source := range in.System() {
				if source.Target == "/etc/alternatives" {
					f, err := in.SourceFile(source.Path)
					if err != nil || f == nil {
						t.Fatal("source not retained", err)
					}
					return
				}
			}
			t.Fatal("alternatives omitted")
		})
	}
}

// A compatibility symlink resolving into protected data gets its own refusal
// text. Without this case the condition could be neutralized silently: the
// next check refuses the same link as outside the mounted sources.
func TestCompatLinkIntoProtectedHomeRefused(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"usr", "etc"} {
		if err := os.Mkdir(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	in := fixture(t)
	rel, err := filepath.Rel(filepath.Join(root, "usr"), in.account.Home)
	if err != nil {
		t.Fatal(err)
	}
	// The link text stays inside /usr; the escape happens through an
	// intermediate symlink, so this case still exercises the protected-data
	// refusal rather than the non-usrmerge rule.
	if err := os.Symlink(rel, filepath.Join(root, "usr", "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/escape", filepath.Join(root, "lib64")); err != nil {
		t.Fatal(err)
	}
	if err := in.discoverSystem(root); err == nil ||
		!strings.Contains(err.Error(), "protected data overlaps system link") {
		t.Fatalf("compat link into the home: %v", err)
	}
}
