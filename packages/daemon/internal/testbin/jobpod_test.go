package testbin

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// stoppedTB records the first Fatal of RequireJobPod and stops it there, as testing.T does.
type stoppedTB struct {
	testing.TB
	fatal string
}

type stopped struct{}

func (s *stoppedTB) Helper() {}

func (s *stoppedTB) Fatal(args ...any) {
	s.fatal = fmt.Sprint(args...)
	panic(stopped{})
}

func (s *stoppedTB) Fatalf(format string, args ...any) {
	s.fatal = fmt.Sprintf(format, args...)
	panic(stopped{})
}

func requireJobPodIn(t *testing.T) (env []string, fatal string) {
	t.Helper()
	tb := &stoppedTB{TB: t}
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				if _, ok := recovered.(stopped); !ok {
					panic(recovered)
				}
			}
		}()
		env = RequireJobPod(tb)
	}()
	return env, tb.fatal
}

func unsetenv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // it sets the process environment, which RequireJobPod reads (t.Setenv).
func TestRequireJobPod(t *testing.T) {
	for _, row := range []struct {
		name, kubernetes, session string
		unsetKubernetes           bool
		unsetSession              bool
		refusal                   string
	}{
		{name: "no Kubernetes", unsetKubernetes: true, unsetSession: true, refusal: "KUBERNETES_SERVICE_HOST is unset"},
		{name: "empty Kubernetes", kubernetes: "", unsetSession: true, refusal: "KUBERNETES_SERVICE_HOST is unset"},
		{name: "agent session", kubernetes: "10.0.0.1", session: "a-session", refusal: "OMP_SESSION_ID is set"},
		{name: "empty agent session", kubernetes: "10.0.0.1", session: "", refusal: "OMP_SESSION_ID is set"},
		{name: "build Job", kubernetes: "10.0.0.1", unsetSession: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.unsetKubernetes {
				unsetenv(t, "KUBERNETES_SERVICE_HOST")
			} else {
				t.Setenv("KUBERNETES_SERVICE_HOST", row.kubernetes)
			}
			if row.unsetSession {
				unsetenv(t, "OMP_SESSION_ID")
			} else {
				t.Setenv("OMP_SESSION_ID", row.session)
			}
			parent := map[string]string{"HOME": t.TempDir(), "TMPDIR": t.TempDir()}
			t.Setenv("HOME", parent["HOME"])
			t.Setenv("TMPDIR", parent["TMPDIR"])
			env, fatal := requireJobPodIn(t)
			if row.refusal != "" {
				if !strings.Contains(fatal, row.refusal) || env != nil {
					t.Fatalf("RequireJobPod gave %q and fatal %q, want a refusal naming %q", env, fatal, row.refusal)
				}
				return
			}
			if fatal != "" {
				t.Fatalf("RequireJobPod refused a build Job's environment: %s", fatal)
			}
			names := make([]string, 0, len(env))
			for _, entry := range env {
				name, value, _ := strings.Cut(entry, "=")
				names = append(names, name)
				switch name {
				case "PATH":
					if value != "/usr/bin:/bin" {
						t.Errorf("PATH is %q, want /usr/bin:/bin", value)
					}
				case "HOME", "TMPDIR":
					if !filepath.IsAbs(value) || value == parent[name] {
						t.Errorf("%s is %q, want a fresh directory", name, value)
					}
					entries, err := os.ReadDir(value)
					if err != nil || len(entries) != 0 {
						t.Errorf("%s %s is not a fresh empty directory: %v %v", name, value, entries, err)
					}
				}
			}
			slices.Sort(names)
			if !slices.Equal(names, []string{"HOME", "PATH", "TMPDIR"}) {
				t.Fatalf("the child's environment names %q, want HOME, PATH and TMPDIR alone", names)
			}
		})
	}
}
