package launcher

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const (
	leakCheckGroupRefusal = "EPERM starting a child"
	leakCheckFreshRetry   = "; starting a fresh child"
)

func TestOnlyTheRolesDirLauncherOutsideAMicroVMStartsTheLeakCheckInstallsRunsAgainAfterAGroupRefusal(t *testing.T) {
	t.Parallel()
	pinLeakCheck(t, leakCheckPin)
	for _, tc := range []struct {
		name  string
		cfg   func(t *testing.T) Config
		fresh bool
	}{
		{name: "the roles-dir form", cfg: func(t *testing.T) Config {
			return Config{RolesDir: testerRolesDir(t), Roles: []string{"tester"}}
		}, fresh: true},
		{name: "the roles-dir form in a microVM", cfg: func(t *testing.T) Config {
			return Config{RolesDir: testerRolesDir(t), Roles: []string{"tester"}, MicroVM: true}
		}},
		{name: "the single-role form", cfg: func(t *testing.T) Config {
			return Config{Token: "launcher-token", Role: "tester", PrivateDir: t.TempDir()}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := tc.cfg(t)
			cfg.Stdout, cfg.Stderr, cfg.LeakCheckDir = io.Discard, io.Discard, filepath.Join(t.TempDir(), "leak-check")
			managers, err := newManagers(launcherFor(t, cfg), &pidGuard{})
			if err != nil {
				t.Fatal(err)
			}
			start, starts := leakguardtest.RefusingStarts(t, managers[0].check.start, 1, syscall.EPERM)
			managers[0].check.start = start
			var retries []string
			var last shimwire.LauncherLeakCheckResult
			for _, frame := range slicedLeakCheck(t, leakCheckPin, packedLeakCheck(t, buildsBytecode)) {
				last = managers[0].check.receive(context.Background(), frame, func(format string, args ...any) {
					if line := fmt.Sprintf(format, args...); strings.Contains(line, leakCheckGroupRefusal) && strings.Contains(line, leakCheckFreshRetry) {
						retries = append(retries, line)
					}
				})
			}
			if !tc.fresh {
				if cause := requireRefused(t, last); !strings.Contains(cause, syscall.EPERM.Error()) || strings.Contains(cause, leakCheckGroupRefusal) {
					t.Fatalf("the install refused with %q, want the first --help start's refusal itself", cause)
				}
				if got := starts.Attempts(); got != 1 || len(retries) != 0 {
					t.Fatalf("the install made %d starts and logged the retries %q, want the one refused start and no retry", got, retries)
				}
				return
			}
			if !last.OK || !last.Installed || !strings.HasPrefix(managers[0].check.bytecodeChecker(), "standin-1:") {
				t.Fatalf("the install answered %#v and recorded the pair %q, want Installed with a standin-1 pair", last, managers[0].check.bytecodeChecker())
			}
			if got := starts.Attempts(); got != 4 || len(retries) != 2 {
				t.Fatalf("the install made %d starts and logged the retries %q, want 4 starts: --help and --build-bytecode each refused once, then started, after one retry line each", got, retries)
			}
		})
	}
}
