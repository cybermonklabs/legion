package shim_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// testPreloadModule stands for pi-legion's preload module, which a microVM pod's launcher names.
const testPreloadModule = "/opt/legion/pi-legion/preload/not-dumpable.ts"

// Where its launcher names the agent's preload, as a microVM pod's does, the shim starts the agent
// with `--preload=<module>` after the BUN_OPTIONS the pod's environment sets, or alone, and with
// its own pid, by which the preload knows the agent, the shim's direct child; where it names none,
// as a gVisor pod's launcher does, the agent gets the pod's BUN_OPTIONS as they are and no parent.
// A provider env file that names a module and a parent where the launcher names neither gives the
// agent neither: only the launcher names the module, and only the shim the parent. The secrets
// renewer, which the shim starts after the agent, gets the pod's own in each: the preload is the
// agent's exec's alone.
func TestTheShimPreloadsTheAgentAloneWhereItsLauncherNamesThePreload(t *testing.T) {
	shimPID := strconv.Itoa(os.Getpid())
	for _, tc := range []struct {
		name          string
		env, provider []string
		// agent is what the agent was started with, `<BUN_OPTIONS>|<parent>|<module>`, and renewer
		// what the renewer was, `<BUN_OPTIONS>|<parent>`.
		agent, renewer string
	}{
		{"a microVM pod's role whose pod sets options of its own",
			[]string{shimwire.AgentPreloadVariable + "=" + testPreloadModule, shimwire.BunOptionsVariable + "=--smol"}, nil,
			"--smol --preload=" + testPreloadModule + "|" + shimPID + "|" + testPreloadModule, "--smol|unset"},
		{"a microVM pod's role whose pod sets no options",
			[]string{shimwire.AgentPreloadVariable + "=" + testPreloadModule}, nil,
			"--preload=" + testPreloadModule + "|" + shimPID + "|" + testPreloadModule, "unset|unset"},
		{"a gVisor pod's role",
			[]string{shimwire.BunOptionsVariable + "=--smol"}, nil,
			"--smol|unset|unset", "--smol|unset"},
		{"a gVisor pod's role whose provider env names a module and a parent",
			nil, []string{shimwire.AgentPreloadVariable + "=" + testPreloadModule, shimwire.NotDumpableParentVariable + "=1"},
			"unset|unset|unset", "unset|unset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := socketPath(t)
			stub := listen(t, path)
			child := newOMP(t)
			child.env = append(slices.DeleteFunc(child.env, func(entry string) bool {
				return strings.HasPrefix(entry, shimwire.BunOptionsVariable+"=") || strings.HasPrefix(entry, shimwire.AgentPreloadVariable+"=") ||
					strings.HasPrefix(entry, shimwire.NotDumpableParentVariable+"=")
			}), tc.env...)
			cfg, keyDir, _ := agentSecretsConfig(t, path, child)
			cfg.Env = append(cfg.Env, fakeRenewRecordsEnv+"=1")
			cfg.ProviderEnv = tc.provider
			sh := run(t, cfg, newClock())
			peer := stub.accept(t)
			peer.open(t)

			env := child.environment(t)
			told := make([]string, 0, 3)
			for _, name := range []string{shimwire.BunOptionsVariable, shimwire.NotDumpableParentVariable, shimwire.AgentPreloadVariable} {
				value, set := env[name]
				if !set {
					value = "unset"
				}
				told = append(told, value)
			}
			if got := strings.Join(told, "|"); got != tc.agent {
				t.Errorf("the agent was started with %s|%s|%s = %q, want %q; log:\n%s",
					shimwire.BunOptionsVariable, shimwire.NotDumpableParentVariable, shimwire.AgentPreloadVariable, got, tc.agent, sh.log)
			}

			peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
			peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
			var renewer []byte
			testwait.Eventually(t, "the secrets renewer to record what it was started with", func() bool {
				var err error
				renewer, err = os.ReadFile(filepath.Join(keyDir, "renew.env"))
				return err == nil
			})
			if string(renewer) != tc.renewer {
				t.Errorf("the secrets renewer was started with %s|%s = %q, want %q",
					shimwire.BunOptionsVariable, shimwire.NotDumpableParentVariable, renewer, tc.renewer)
			}
			sh.stop(t)
		})
	}
}
