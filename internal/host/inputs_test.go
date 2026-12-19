package host

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func fixture(t *testing.T) *Inputs {
	t.Helper()
	base := t.TempDir()
	paths := Paths{Root: filepath.Join(base, "abx"), Profiles: filepath.Join(base, "abx/profiles"), Shared: filepath.Join(base, "abx/shared"), SharedSkills: filepath.Join(base, "abx/shared/agents/skills")}
	in := &Inputs{account: Account{UID: os.Getuid(), Username: "tester", Home: filepath.Join(base, "realhome")}, paths: paths, home: filepath.Join(paths.Profiles, "demo"), objects: map[string]object{}, links: map[string]string{}}
	for _, p := range []string{in.account.Home, in.home, paths.SharedSkills} {
		if e := os.MkdirAll(p, 0o700); e != nil {
			t.Fatal(e)
		}
	}
	for _, p := range []string{paths.Root, paths.Profiles, in.home} {
		if e := in.private(p); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		if e := in.Close(); e != nil {
			t.Error(e)
		}
	})
	return in
}

func TestSourcesRemainBoundToOpenedObject(t *testing.T) {
	in := fixture(t)
	f, e := in.SourceFile(in.home)
	if e != nil {
		t.Fatal(e)
	}
	before, e := f.Stat()
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(in.home, in.home+"-original"); e != nil {
		t.Fatal(e)
	}
	if e = os.Mkdir(in.home, 0o700); e != nil {
		t.Fatal(e)
	}
	after, e := f.Stat()
	if e != nil || !os.SameFile(before, after) {
		t.Fatal("retained descriptor changed")
	}
	if e = in.Revalidate(); e == nil {
		t.Fatal("path replacement accepted")
	}
	if e = in.Close(); e != nil {
		t.Fatal(e)
	}
	if _, e = f.Stat(); e == nil {
		t.Fatal("leaked descriptor")
	}
	if e = in.Close(); e != nil {
		t.Fatal(e)
	}
}

func TestRevalidateNamesMissingSourceRole(t *testing.T) {
	in := fixture(t)
	if err := os.Remove(in.home); err != nil {
		t.Fatal(err)
	}
	err := in.Revalidate()
	if err == nil || !strings.Contains(err.Error(), "profile home") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing profile home = %v, want its role and the original error", err)
	}
}

func TestRevalidateNamesSortedFirstChangeWithRole(t *testing.T) {
	in := fixture(t)
	// Replace every object; the report must always name the same one -- the
	// sorted first -- with its role, whatever order the map yields.
	for _, p := range []string{in.home, in.paths.Profiles, in.paths.Root} {
		if err := os.Rename(p, p+".replaced"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	want := fmt.Sprintf("selected source changed: %q (data root)", in.paths.Root)
	for i := 0; i < 25; i++ {
		if err := in.Revalidate(); err == nil || err.Error() != want {
			t.Fatalf("revalidation %d = %v, want %q", i, err, want)
		}
	}
}

// role() labels the changed object in the refusal text; every kind a source
// can have must name itself, and the fallback must stay honest.
func TestRoleNamesEverySourceKind(t *testing.T) {
	in := &Inputs{
		paths:   Paths{Root: "/data", Profiles: "/data/profiles", Shared: "/data/shared", SharedSkills: "/data/shared/agents/skills"},
		home:    "/data/profiles/demo",
		project: "/host/project",
		skills:  "/data/shared/skills-source",
		system:  []Source{{Path: "/usr", Target: "/usr"}},
	}
	for _, test := range []struct {
		path string
		want string
	}{
		{in.home, "profile home"},
		{in.paths.Root, "data root"},
		{in.paths.Profiles, "profiles directory"},
		{in.paths.Shared, "shared directory"},
		{in.project, "project"},
		{in.skills, "shared skills"},
		{filepath.Dir(in.paths.SharedSkills), "shared skills directory"},
		{"/usr", "system source"},
		{"/other", "source"},
	} {
		if got := in.role(test.path); got != test.want {
			t.Errorf("role(%q) = %q, want %q", test.path, got, test.want)
		}
	}
}

// Prepare's first step is a revalidation the application relies on: an input
// replaced between Resolve and Prepare must be refused before preparation
// touches anything. This pins that step on its own; the app tests pin the
// protection as a whole, so only removing both copies can hide a regression.
func TestPrepareRevalidatesBeforePreparing(t *testing.T) {
	in := fixture(t)
	if err := os.Rename(in.home, in.home+"-replaced"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(in.home, 0o700); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("selected source changed: %q (profile home)", in.home)
	if err := in.Prepare(); err == nil || err.Error() != want {
		t.Fatalf("Prepare = %v, want %q", err, want)
	}
}

// Source encodes bind and link in two plain fields, and consumers read
// Link == "" to tell them apart: a Source that names both or neither must be
// refused before it can be reinterpreted.
func TestRevalidateRefusesMalformedSystemSource(t *testing.T) {
	for _, test := range []struct {
		source Source
		want   string
	}{
		{Source{Path: "/usr", Target: "/usr", Link: "usr"}, `system source "/usr" names both a path and a link`},
		{Source{Target: "/usr"}, `system source "/usr" has neither a path nor a link`},
	} {
		in := fixture(t)
		in.system = []Source{test.source}
		if err := in.Revalidate(); err == nil || err.Error() != test.want {
			t.Fatalf("Revalidate with %+v = %v, want %q", test.source, err, test.want)
		}
	}
}

// ResolveProject judges the project path before it is opened; a path swapped
// for a regular file in between must not be retained and mounted.
func TestRetainProjectRequiresADirectory(t *testing.T) {
	in := fixture(t)
	file := filepath.Join(t.TempDir(), "project")
	if err := os.WriteFile(file, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	in.project = file
	if err := in.retainProject(); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("regular file accepted as project: %v", err)
	}
}

func countOpenFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd: %v", err)
	}
	return len(entries)
}

func TestCreateProfileDoesNotLeakFDs(t *testing.T) {
	before := countOpenFDs(t)
	base := t.TempDir()
	home := filepath.Join(base, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	account := Account{UID: os.Getuid(), Username: "tester", Home: home}
	paths, err := ResolvePaths(account, filepath.Join(base, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateProfile(account, paths, "demo"); err != nil {
		t.Fatal(err)
	}
	if got := countOpenFDs(t); got != before {
		t.Fatalf("CreateProfile leaked %d descriptors", got-before)
	}
}

func TestDiscoverSystemRejectsUnsafeCompatLinks(t *testing.T) {
	t.Run("link into home rejected", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "usr"), 0o755); err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(root, in.account.Home)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(rel, filepath.Join(root, "bin")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "protected data overlaps system link") {
			t.Fatalf("accepted compat link into home: %v", err)
		}
	})
	t.Run("link to non-usr system directory rejected", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		for _, p := range []string{"usr", "bin"} {
			if err := os.Mkdir(filepath.Join(root, p), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink("bin", filepath.Join(root, "lib64")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "non-usrmerge") {
			t.Fatalf("accepted compat link to a non-usr system directory: %v", err)
		}
	})
	t.Run("prefix without component boundary rejected", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		for _, p := range []string{"usr", "usr2/bin"} {
			if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink("usr2/bin", filepath.Join(root, "bin")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "non-usrmerge") {
			t.Fatalf("accepted compat link under /usr2: %v", err)
		}
	})
	t.Run("option-like link text rejected", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		for _, p := range []string{"usr/bin", "-"} {
			if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// The ".." makes the cleaned text look like /usr/bin even though the
		// text starts with '-'; the sandbox refuses option-like text, so
		// discovery must too.
		if err := os.Symlink("-/../usr/bin", filepath.Join(root, "bin")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "must not start with '-'") {
			t.Fatalf("accepted option-like compat link: %v", err)
		}
	})
	t.Run("link to usr itself rejected", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "usr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("usr", filepath.Join(root, "bin")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "not inside it") {
			t.Fatalf("accepted compat link to /usr itself: %v", err)
		}
	})
	t.Run("dangling relative link names the link", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "usr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("missing", filepath.Join(root, "bin")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "resolve compat system link") {
			t.Fatalf("dangling compat link misdiagnosed: %v", err)
		}
	})
	t.Run("link into system accepted", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("usr/bin", filepath.Join(root, "bin")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err != nil {
			t.Fatalf("rejected safe compat link: %v", err)
		}
	})
	t.Run("absolute link rejected", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "usr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "usr"), filepath.Join(root, "bin")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err == nil || !strings.Contains(err.Error(), "must be relative") {
			t.Fatalf("accepted absolute compat link: %v", err)
		}
	})
	t.Run("dangling link rejected", func(t *testing.T) {
		in := fixture(t)
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "usr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "bin")); err != nil {
			t.Fatal(err)
		}
		if err := in.discoverSystem(root); err == nil {
			t.Fatal("accepted dangling compat link")
		}
	})
}

func TestDiscoverSystemMatchesPinnedPolicy(t *testing.T) {
	// Independent literals: changing discovery or allowedSystemTarget
	// (internal/sandbox/plan.go) requires updating this list too.
	allowed := map[string]bool{
		"/usr": true, "/bin": true, "/sbin": true, "/lib": true, "/lib64": true,
		"/etc/hosts": true, "/etc/resolv.conf": true, "/etc/nsswitch.conf": true,
		"/etc/gai.conf": true, "/etc/passwd": true, "/etc/group": true,
		"/etc/ssl": true, "/etc/ca-certificates": true, "/etc/pki": true,
		"/etc/ld.so.cache": true, "/etc/ld.so.conf": true, "/etc/ld.so.conf.d": true,
		"/etc/localtime": true, "/etc/timezone": true, "/etc/os-release": true,
		"/etc/shells": true, "/etc/alternatives": true,
	}
	in := fixture(t)
	if err := in.discoverSystem("/"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range in.system {
		if !allowed[s.Target] {
			t.Errorf("discovered target %q outside pinned policy", s.Target)
		}
		seen[s.Target] = true
	}
	if !seen["/usr"] {
		t.Error("/usr not discovered")
	}
	for _, p := range []string{"/bin", "/sbin", "/lib", "/lib64"} {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if !seen[p] {
			t.Errorf("present %s not discovered", p)
		}
	}
	for _, name := range []string{"hosts", "resolv.conf", "nsswitch.conf", "gai.conf", "passwd", "group", "ssl", "ca-certificates", "pki", "ld.so.cache", "ld.so.conf", "ld.so.conf.d", "localtime", "timezone", "os-release", "shells", "alternatives"} {
		if _, err := os.Lstat("/etc/" + name); err != nil {
			continue
		}
		if !seen["/etc/"+name] {
			t.Errorf("present /etc/%s not discovered", name)
		}
	}
}

func TestVisibleInSandboxRootsPinned(t *testing.T) {
	for path, want := range map[string]bool{
		"/usr/bin/sh": true, "/usr": true, "/bin/sh": true,
		"/etc/alternatives": true, "/etc/alternatives/mplayer": true,
		"/etc/passwd": false, "/etc/shadow": false, "/etc/group": false,
		"/opt/tool": false, "/home/u/sh": false, "/sbin/init": true,
	} {
		if got := visibleInSandbox(path); got != want {
			t.Errorf("visibleInSandbox(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestSkillsTargetsRejectSymlinksBeforeMutation(t *testing.T) {
	for _, target := range []string{".agents", ".agents/skills"} {
		t.Run(target, func(t *testing.T) {
			in := fixture(t)
			if target != ".agents" {
				if e := os.Mkdir(filepath.Join(in.home, ".agents"), 0o700); e != nil {
					t.Fatal(e)
				}
			}
			outside := t.TempDir()
			if e := os.Symlink(outside, filepath.Join(in.home, target)); e != nil {
				t.Fatal(e)
			}
			if e := in.observeSkills(); e == nil {
				t.Fatal("accepted symlink target")
			}
			entries, e := os.ReadDir(outside)
			if e != nil || len(entries) != 0 {
				t.Fatal("modified external target")
			}
		})
	}
	// The flag under test is RESOLVE_NO_SYMLINKS: a target inside the home must
	// fail too, not just one outside it. The target has to be RELATIVE for that
	// to hold — RESOLVE_BENEATH alone already rejects an absolute target with
	// EXDEV, so an absolute symlink here would keep the test green with the
	// flag removed. A relative target passes RESOLVE_BENEATH and is rejected
	// only by RESOLVE_NO_SYMLINKS, so this subtest is what actually pins the
	// flag.
	for _, target := range []string{".agents", ".agents/skills"} {
		t.Run("inside-home-"+target, func(t *testing.T) {
			in := fixture(t)
			if target != ".agents" {
				if e := os.Mkdir(filepath.Join(in.home, ".agents"), 0o700); e != nil {
					t.Fatal(e)
				}
			}
			inside := filepath.Join(in.home, "other")
			if e := os.Mkdir(inside, 0o700); e != nil {
				t.Fatal(e)
			}
			link := filepath.Join(in.home, target)
			relative, e := filepath.Rel(filepath.Dir(link), inside)
			if e != nil {
				t.Fatal(e)
			}
			if e := os.Symlink(relative, link); e != nil {
				t.Fatal(e)
			}
			if e := in.observeSkills(); e == nil {
				t.Fatal("accepted inside-home symlink target")
			}
		})
	}
}

func TestPrepareSkillsExactModeAndClosedOwner(t *testing.T) {
	in := fixture(t)
	if e := in.observeSkills(); e != nil {
		t.Fatal(e)
	}
	old := unix.Umask(0o777)
	e := in.Prepare()
	unix.Umask(old)
	if e != nil {
		t.Fatal(e)
	}
	info, e := os.Stat(filepath.Join(in.home, ".agents"))
	if e != nil || info.Mode().Perm() != 0o700 {
		t.Fatal("incorrect preparation mode")
	}
	if e = in.Close(); e != nil {
		t.Fatal(e)
	}
	if e = in.Prepare(); e == nil {
		t.Fatal("closed owner prepared files")
	}
}

func TestSkillsSourceSymlinksRejected(t *testing.T) {
	in := fixture(t)
	if e := os.Remove(in.paths.SharedSkills); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(t.TempDir(), in.paths.SharedSkills); e != nil {
		t.Fatal(e)
	}
	if e := in.observeSkills(); e == nil {
		t.Fatal("accepted linked source")
	}
}

func TestPermissionAndAgentLookup(t *testing.T) {
	in := fixture(t)
	if e := os.Chmod(in.home, 0o755); e != nil {
		t.Fatal(e)
	}
	if e := in.Revalidate(); e == nil {
		t.Fatal("accepted changed profile permissions")
	}
	for _, dir := range []string{".local/bin", ".bun/bin"} {
		p := filepath.Join(in.home, dir, "demo")
		if e := os.MkdirAll(filepath.Dir(p), 0o700); e != nil {
			t.Fatal(e)
		}
		mode := os.FileMode(0o600)
		if dir == ".bun/bin" {
			mode = 0o700
		}
		if e := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); e != nil {
			t.Fatal(e)
		}
	}
	got, e := resolveAgent(in.home, "demo")
	if e != nil || got != "/home/agent/.bun/bin/demo" {
		t.Fatalf("lookup=%q %v", got, e)
	}
}

func TestAgentLookupFallsBackToMiseShims(t *testing.T) {
	in := fixture(t)
	shim := filepath.Join(in.home, ".local/share/mise/shims/demo")
	if e := os.MkdirAll(filepath.Dir(shim), 0o700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(shim, []byte("#!/bin/sh\n"), 0o700); e != nil {
		t.Fatal(e)
	}
	got, e := resolveAgent(in.home, "demo")
	if e != nil || got != "/home/agent/.local/share/mise/shims/demo" {
		t.Fatalf("lookup=%q %v", got, e)
	}
	managed := filepath.Join(in.home, ".bun/bin/demo")
	if e := os.MkdirAll(filepath.Dir(managed), 0o700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(managed, []byte("#!/bin/sh\n"), 0o700); e != nil {
		t.Fatal(e)
	}
	got, e = resolveAgent(in.home, "demo")
	if e != nil || got != "/home/agent/.local/share/mise/shims/demo" {
		t.Fatalf("shims lost to .bun/bin: %q %v", got, e)
	}
	explicit := filepath.Join(in.home, ".local/bin/demo")
	if e := os.MkdirAll(filepath.Dir(explicit), 0o700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(explicit, []byte("#!/bin/sh\n"), 0o700); e != nil {
		t.Fatal(e)
	}
	got, e = resolveAgent(in.home, "demo")
	if e != nil || got != "/home/agent/.local/bin/demo" {
		t.Fatalf("explicit install lost to shims: %q %v", got, e)
	}
}

func TestDataRootLinkDoesNotModifyTarget(t *testing.T) {
	base := t.TempDir()
	target := t.TempDir()
	if e := os.Symlink(target, filepath.Join(base, "abx")); e != nil {
		t.Fatal(e)
	}
	p, e := ResolvePaths(Account{UID: os.Getuid(), Home: base}, base)
	if e != nil {
		t.Fatal(e)
	}
	in := &Inputs{objects: map[string]object{}}
	if e = in.retain(p.Root); e == nil {
		t.Fatal("accepted data-root symlink")
	}
	if e = in.Close(); e != nil {
		t.Fatal(e)
	}
	entries, e := os.ReadDir(target)
	if e != nil || len(entries) != 0 {
		t.Fatal("changed target")
	}
}

func TestResolveFailureDoesNotReturnOwner(t *testing.T) {
	in := fixture(t)
	before := countOpenFDs(t)
	result, e := Resolve(in.account, in.paths, "missing", "", Shell, nil)
	if e == nil || result != nil {
		t.Fatalf("failed resolve=%v %v", result, e)
	}
	if got := countOpenFDs(t); got != before {
		t.Fatalf("failed resolve leaked %d descriptors", got-before)
	}
	if _, e = os.Stat(filepath.Join(in.paths.Profiles, "missing")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("created missing profile")
	}
}

func TestShellResolutionDoesNotRequireProjectOrAgent(t *testing.T) {
	in := fixture(t)
	got, e := Resolve(in.account, in.paths, "demo", "/definitely/missing/project", Shell, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer got.Close()
	if got.Project() != "" || len(got.Command()) != 2 || got.Command()[1] != "-l" {
		t.Fatal("shell resolved an agent or project")
	}
}

func TestPrivateOwnerAndSpecialModes(t *testing.T) {
	in := fixture(t)
	info, e := os.Stat(in.home)
	if e != nil {
		t.Fatal(e)
	}
	if e = privateInfo(in.home, info, os.Getuid()+1); e == nil {
		t.Fatal("wrong expected owner accepted")
	}
	for _, mode := range []os.FileMode{0o700 | os.ModeSetgid, 0o700 | os.ModeSticky, 0o700 | os.ModeSetuid} {
		t.Run(mode.String(), func(t *testing.T) {
			if err := os.Chmod(in.home, mode); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(in.home)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode()&(os.ModeSetgid|os.ModeSticky|os.ModeSetuid) == 0 {
				t.Skipf("filesystem did not preserve special mode %v", mode)
			}
			if err = privateInfo(in.home, info, os.Getuid()); err == nil {
				t.Fatal("special mode accepted")
			}
		})
	}
}

func TestAgentXOKAsInvokingUser(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("requires non-root permission semantics")
	}
	in := fixture(t)
	p := filepath.Join(in.home, "bin/demo")
	if e := os.MkdirAll(filepath.Dir(p), 0o700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, nil, 0o001); e != nil {
		t.Fatal(e)
	}
	if _, e := resolveAgent(in.home, "demo"); e == nil {
		t.Fatal("other-only execute accepted")
	}
}

func TestVerificationResolvesRunProjectWithoutAgent(t *testing.T) {
	in := fixture(t)
	project := t.TempDir()
	got, err := ResolveVerification(in.account, in.paths, "demo", project)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if got.Project() != project || len(got.Command()) != 0 {
		t.Fatal("verify selected an agent or wrong project")
	}
	if _, err = ResolveVerification(in.account, in.paths, "demo", in.account.Home); err == nil {
		t.Fatal("verify bypassed protected project checks")
	}
}

func TestCloseReportsDescriptorFailureAndReleasesOwnership(t *testing.T) {
	in := fixture(t)
	var retained *os.File
	for _, o := range in.objects {
		retained = o.file
		break
	}
	if retained == nil {
		t.Fatal("fixture retained no source descriptors")
	}
	if err := retained.Close(); err != nil {
		t.Fatal(err)
	}
	if err := in.Close(); err == nil {
		t.Fatal("descriptor close failure was lost")
	}
	if len(in.objects) != 0 {
		t.Fatal("Close retained ownership after failure")
	}
	if err := in.Close(); err != nil {
		t.Fatal("second Close should be harmless", err)
	}
	if _, err := in.SourceFile(in.home); err == nil {
		t.Fatal("closed Inputs still lent a source descriptor")
	}
}

func TestCloseReportsDescriptorFailuresInPathOrder(t *testing.T) {
	in := fixture(t)
	paths := make([]string, 0, len(in.objects))
	for path := range in.objects {
		paths = append(paths, path)
	}
	if len(paths) < 2 {
		t.Fatalf("fixture retained %d descriptors, want at least 2", len(paths))
	}
	slices.Sort(paths)
	first, second := paths[0], paths[1]
	for _, path := range []string{first, second} {
		if err := in.objects[path].file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	err := in.Close()
	if err == nil {
		t.Fatal("descriptor close failures were lost")
	}
	text := err.Error()
	if !strings.Contains(text, first) || !strings.Contains(text, second) {
		t.Fatalf("joined error does not name both paths: %v", err)
	}
	if strings.Index(text, first) > strings.Index(text, second) {
		t.Fatalf("joined error is not in path order: %v", err)
	}
}

func TestWorkResolvesProjectWithoutAgentAndRetainsSource(t *testing.T) {
	in := fixture(t)
	project := filepath.Join(in.account.Home, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(in.account, in.paths, "demo", project, Work, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	selection := ResolveShell(in.account.UID)
	if got.Mode() != Work || got.Project() != project || got.executable != "" || !slices.Equal(got.Command(), selection.Argv) {
		t.Fatalf("work: mode=%v project=%q command=%q", got.Mode(), got.Project(), got.Command())
	}
	f, err := got.SourceFile(project)
	if err != nil {
		t.Fatal(err)
	}
	before, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(project, project+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("retained source changed: %v", err)
	}
	if err := got.Revalidate(); err == nil {
		t.Fatal("accepted replaced work project")
	}
}

func TestResolveExposesInputsThroughGetters(t *testing.T) {
	// The thin getters are the cross-package face of resolve: mode, home,
	// project, skills, shell, username, command and system must all report
	// what resolution stored, not a zero value from a missed assignment.
	in := fixture(t)
	project := filepath.Join(in.account.Home, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(in.account, in.paths, "demo", project, Work, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	selection := ResolveShell(in.account.UID)
	if selection.Path == "" {
		t.Fatal(selection.Reason)
	}
	if got.Mode() != Work || got.Project() != project || got.Username() != "tester" ||
		got.Home() != filepath.Join(in.paths.Profiles, "demo") ||
		got.Shell() != selection.Path || got.Skills() != in.paths.SharedSkills ||
		len(got.System()) == 0 {
		t.Fatalf("getters: mode=%v home=%q project=%q skills=%q shell=%q username=%q system=%d",
			got.Mode(), got.Home(), got.Project(), got.Skills(), got.Shell(), got.Username(), len(got.System()))
	}
}

func TestWorkRejectsUnsafeProjectAndArguments(t *testing.T) {
	in := fixture(t)
	for _, project := range []string{"/", in.account.Home, in.paths.Root, filepath.Join(in.account.Home, "missing")} {
		got, err := Resolve(in.account, in.paths, "demo", project, Work, nil)
		if got != nil {
			got.Close()
		}
		if err == nil {
			t.Fatalf("accepted project %q", project)
		}
	}
	for _, mode := range []Mode{0, Shell, Work} {
		got, err := Resolve(in.account, in.paths, "demo", "", mode, []string{"-c", "echo bad"})
		if got != nil {
			got.Close()
		}
		if err == nil {
			t.Fatalf("accepted mode/arguments: %v", mode)
		}
	}
}

func TestDiagnosticReasonsForInvalidProfileObjects(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "bin", "demo")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := privateInfo(path, info, os.Getuid()); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("file misdiagnosed as a permissions error: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveAgent(home, "demo"); err == nil || !strings.Contains(err.Error(), "no execute permission bits") {
		t.Fatalf("missing execute permissions: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveAgent(home, "demo"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory executable: %v", err)
	}
}

// A symlink where a profile or data directory is expected is a common layout
// (the real directory moved to another disk). The refusal must name the
// symlink instead of the generic unsupported-source text. Subtests keep one
// unavailable kind (a fifo or socket may be forbidden) from cancelling the
// checks of the others.
func TestRetainNamesUnsupportedSourceKind(t *testing.T) {
	in := fixture(t)
	t.Run("symlink", func(t *testing.T) {
		real := filepath.Join(t.TempDir(), "real")
		if err := os.Mkdir(real, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		if err := in.retain(link); err == nil || !strings.Contains(err.Error(), "is a symlink") {
			t.Fatalf("retain(symlink) = %v", err)
		}
	})
	t.Run("fifo", func(t *testing.T) {
		fifo := filepath.Join(t.TempDir(), "fifo")
		if err := unix.Mkfifo(fifo, 0o600); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		if err := in.retain(fifo); err == nil || !strings.Contains(err.Error(), "is a named pipe") {
			t.Fatalf("retain(fifo) = %v", err)
		}
	})
	t.Run("socket", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "socket")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Skipf("unix socket: %v", err)
		}
		defer listener.Close()
		if err := in.retain(socket); err == nil || !strings.Contains(err.Error(), "is a socket") {
			t.Fatalf("retain(socket) = %v", err)
		}
	})
	t.Run("device", func(t *testing.T) {
		// /dev/null is a character device on every Linux host: no privileges
		// or test seam needed.
		if err := in.retain("/dev/null"); err == nil || !strings.Contains(err.Error(), "is a device") {
			t.Fatalf("retain(/dev/null) = %v", err)
		}
	})
}

// The agent is executed in the same trust position as the login shell, so the
// shell's remaining two checks apply to it too: an agent the user's group can
// rewrite, or one carrying setuid, is refused the way an equivalent shell is.
// Mode 0o4755 does not express setuid in an os.FileMode -- the bit needs
// os.ModeSetuid -- so the test sets it through Chmod and reads it back.
func TestProfileExecutableCheckedLikeLoginShell(t *testing.T) {
	in := fixture(t)
	home := in.home
	dir := filepath.Join(home, ".local/bin")
	if e := os.MkdirAll(dir, 0o700); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(dir, "demo")
	if e := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); e != nil {
		t.Fatal(e)
	}
	if _, err := resolveAgent(home, "demo"); err != nil {
		t.Fatalf("plain 0755 agent refused: %v", err)
	}
	for _, tc := range []struct {
		name string
		mode os.FileMode
		want string
	}{
		{"group-writable", 0o775, "writable by group or other"},
		{"world-writable", 0o757, "writable by group or other"},
		{"setuid", os.ModeSetuid | 0o755, "setuid"},
		{"setgid", os.ModeSetgid | 0o755, "setgid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if e := os.Chmod(p, tc.mode); e != nil {
				t.Skipf("filesystem refuses the mode: %v", e)
			}
			info, e := os.Stat(p)
			if e != nil {
				t.Fatal(e)
			}
			if info.Mode() != tc.mode {
				t.Skipf("filesystem dropped the mode bits, got %v", info.Mode())
			}
			if _, err := resolveAgent(home, "demo"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("accepted %s agent: %v", tc.name, err)
			}
			// Restoring the ordinary mode makes the same lookup succeed
			// again, so the refusal above came from the mode and not from
			// some earlier one left behind.
			if e := os.Chmod(p, 0o755); e != nil {
				t.Fatal(e)
			}
			if _, err := resolveAgent(home, "demo"); err != nil {
				t.Fatalf("agent refused after restoring 0755: %v", err)
			}
		})
	}
}

func TestCheckAgentPlacementRefusesOutsideMount(t *testing.T) {
	// resolveAgent only builds paths inside the mount, so the outside-mount
	// refusal has no production path to it; pin it directly.
	in := fixture(t)
	in.executable = "/elsewhere/demo"
	if err := in.checkAgentPlacement(); err == nil || !strings.Contains(err.Error(), "not inside the agent mount") {
		t.Fatalf("outside-mount agent = %v", err)
	}
}

func TestCreateProfileRefusesNonAbsoluteRoot(t *testing.T) {
	in := fixture(t)
	paths := in.paths
	paths.Root = "relative"
	paths.Profiles = "relative/profiles"
	if _, err := CreateProfile(in.account, paths, "demo"); err == nil || !strings.Contains(err.Error(), "invalid profile storage paths") {
		t.Fatalf("create with relative root = %v", err)
	}
}

// A profile without an executable lists every candidate that was checked;
// Stat follows links, so a dangling link used to disappear from the
// diagnostics entirely.
func TestResolveAgentNamesCheckedCandidates(t *testing.T) {
	home := t.TempDir()
	_, err := resolveAgent(home, "demo")
	if err == nil || !strings.Contains(err.Error(), "has no executable") {
		t.Fatalf("missing executable = %v", err)
	}
	for _, want := range []string{
		filepath.Join(home, ".local", "bin", "demo"),
		filepath.Join(home, ".local", "share", "mise", "shims", "demo"),
		filepath.Join(home, ".bun", "bin", "demo"),
		filepath.Join(home, "bin", "demo"),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}
	link := filepath.Join(home, ".local", "bin", "demo")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "missing"), link); err != nil {
		t.Fatal(err)
	}
	_, err = resolveAgent(home, "demo")
	if err == nil || !strings.Contains(err.Error(), "dangling link") {
		t.Fatalf("dangling candidate = %v, want a dangling-link note", err)
	}
}

// The first unusable candidate stays the reason, but a mixed case must still
// name the earlier candidates that were absent: the operator may have put the
// tool in .local/bin, where the dangling link is.
func TestResolveAgentMixedCaseNamesEarlierCandidates(t *testing.T) {
	home := t.TempDir()
	link := filepath.Join(home, ".local", "bin", "demo")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "missing"), link); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "bin", "demo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := resolveAgent(home, "demo")
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("mixed candidates = %v", err)
	}
	for _, want := range []string{link, "(dangling link)", dir} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}
}

// The agent's arguments after -- must reach the command: the parse and the
// rejection outside run were tested, the positive path only by the live suite.
func TestRunCommandCarriesAgentArguments(t *testing.T) {
	in := fixture(t)
	bin := filepath.Join(in.home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "demo"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(in.account, in.paths, "demo", t.TempDir(), Run, []string{"-c", "echo hi"})
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	want := []string{"/home/agent/.local/bin/demo", "-c", "echo hi"}
	if !slices.Equal(got.Command(), want) {
		t.Fatalf("command = %q, want %q", got.Command(), want)
	}
}
