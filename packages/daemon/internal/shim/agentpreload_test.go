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

const testPreloadModule = "/opt/legion/pi-legion/preload/not-dumpable.ts"

func TestTheShimPreloadsTheAgentAloneWhereItsLauncherNamesThePreload(t *testing.T) {
	t.Parallel()
	shimPID := strconv.Itoa(os.Getpid())
	for _, tc := range []struct {
		name           string
		env, provider  []string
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
			t.Parallel()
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
