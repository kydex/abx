package app

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/kydex/abx/internal/bwrap"
	"github.com/kydex/abx/internal/sandbox"
)

func TestEscape(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"printable", `quoted "value"`, `quoted "value"`},
		{"named controls", "\a\b\f\n\r\t\v", `\a\b\f\n\r\t\v`},
		{"ASCII control", "a\x1bb", `a\u001bb`},
		{"Unicode controls", "a\u202eb\u2028c\U000e0001d", `a\u202eb\u2028c\U000e0001d`},
		{"invalid byte", "/tmp/caf\xe9", `/tmp/caf\xe9`},
		{"invalid bytes mixed", "/tmp/a\x80\xffb", `/tmp/a\x80\xffb`},
		{"replacement character", "caf\uFFFD", "caf\uFFFD"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Escape(test.input); got != test.want {
				t.Fatalf("Escape(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}

func diagnosticPlan(t *testing.T, mode sandbox.Mode) sandbox.Plan {
	t.Helper()
	project := "/project"
	command := []string{"/home/agent/.local/bin/demo"}
	if mode == sandbox.Shell {
		project = ""
	}
	if mode != sandbox.Run {
		command = []string{"/bin/sh", "-l"}
	}
	pwd := "/workspace"
	if mode == sandbox.Shell {
		pwd = "/home/agent"
	}
	plan, err := sandbox.Build(sandbox.Input{
		Home:        "/profile",
		Project:     project,
		Mode:        mode,
		System:      []sandbox.Mount{{Kind: sandbox.ReadOnly, Source: "/usr", Target: "/usr"}},
		Environment: []sandbox.Entry{{Name: "PWD", Value: pwd}},
		Command:     command,
	})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestFormatPlanAppendsIsolationSummary(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.Run, sandbox.Shell, sandbox.Work} {
		plan := diagnosticPlan(t, mode)
		got := formatPlan(plan)
		detailEnd := strings.Index(got, "\nisolation:\n")
		if detailEnd < 0 {
			t.Fatalf("missing isolation summary: %q", got)
		}
		detail := got[:detailEnd+1]
		if !strings.HasPrefix(detail, "cwd: ") || !strings.Contains(detail, "\ncommand: ") || !strings.Contains(detail, "\nmount: ") {
			t.Fatalf("detailed plan prefix changed: %q", detail)
		}
		if !strings.Contains(got, "env: PWD=\"") {
			t.Fatalf("environment line is not Go-quoted: %q", got)
		}
		wantWritable := "writable:\n  /home/agent\n"
		if mode != sandbox.Shell {
			wantWritable += "  /workspace\n"
		}
		if !strings.Contains(got, wantWritable+
			"writable scratch:\n  /etc\n  /home\n  /opt\n  /var\n  /run/user\n"+
			"private:\n  /tmp (size=4294967296)\n  /var/tmp (size=4294967296)\n  /run (size=4294967296)\n  /proc\n  /dev\n") {
			t.Fatalf("unexpected mount summary: %q", got)
		}
		if mode == sandbox.Shell && strings.Contains(got[strings.Index(got, "\nisolation:\n"):], "  /workspace\n") {
			t.Fatalf("shell summary contains workspace: %q", got)
		}
	}
}

func TestIsolationSummaryMatchesBubblewrapNamespacePolicy(t *testing.T) {
	plan := diagnosticPlan(t, sandbox.Shell)
	f, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	args, _, err := bwrap.Translate(plan, func(string) (*os.File, error) { return f, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--unshare-user", "--disable-userns", "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--die-with-parent", "--clearenv"} {
		if !slices.Contains(args, flag) {
			t.Fatalf("summary claims private namespace without %s: %v", flag, args)
		}
	}
	if i := slices.Index(args, "--hostname"); i < 0 || i+1 >= len(args) || args[i+1] != "abx" {
		t.Fatalf("summary hostname without --hostname abx: %v", args)
	}
	if slices.Contains(args, "--unshare-net") {
		t.Fatalf("summary claims shared network but translation unshares it: %v", args)
	}
	for _, flag := range []string{"--unshare-cgroup", "--unshare-cgroup-try"} {
		if slices.Contains(args, flag) {
			t.Fatalf("summary claims shared cgroup but translation passes %s: %v", flag, args)
		}
	}
	for _, want := range []string{
		"user namespace: private",
		"pid namespace: private",
		"ipc namespace: private",
		"uts namespace: private",
		"mount namespace: private",
		"network: shared with host",
		"cgroup namespace: shared with host",
		"nested user namespaces: disabled",
		"lifetime: killed with the launcher after sandbox setup",
	} {
		if !strings.Contains(isolationSummary, want) {
			t.Fatalf("missing isolation summary line %q", want)
		}
	}
}

func TestInspectOmitsUnspecifiedMountFields(t *testing.T) {
	got := formatPlan(diagnosticPlan(t, sandbox.Run))
	for _, unwanted := range []string{"mode=0000", `directory ""`, `private-tmpfs ""`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("misleading mount field %q in output", unwanted)
		}
	}
	if !strings.Contains(got, "mount: directory \"/run/user\" mode=0700\n") {
		t.Fatal("explicit runtime directory permissions omitted")
	}
	if !strings.Contains(got, "private-tmpfs \"/tmp\" size=4294967296\n") {
		t.Fatal("explicit tmpfs size omitted")
	}
	if !strings.Contains(got, "writable scratch:\n") || !strings.Contains(got, "  /etc\n") {
		t.Fatal("base directories left writable omitted from the summary")
	}
	if strings.Contains(got, "size=0") {
		t.Fatal("unspecified tmpfs size printed")
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.TrimRight(line, " \t") != line {
			t.Fatalf("trailing whitespace: %q", line)
		}
	}
}
