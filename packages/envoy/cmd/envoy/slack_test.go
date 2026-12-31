package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func TestSlackScripts(t *testing.T) {
	for _, tags := range [][]string{nil, {"testhooks"}} {
		t.Run("tags="+strings.Join(tags, ","), func(t *testing.T) {
			clitest.Scripts(t, cmdtest.Build(t, "envoy", tags...), testscript.Params{
				Dir:  filepath.Join("testdata", "slack"),
				Cmds: map[string]func(*testscript.TestScript, bool, []string){"exits": exitsCommand},
				Setup: func(env *testscript.Env) error {
					bin := filepath.Join(env.WorkDir, "broker")
					if err := os.Mkdir(bin, 0o755); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(slackposttest.BrokerScript), 0o755); err != nil {
						return err
					}
					env.Setenv("PATH", bin+":/usr/bin:/bin")
					env.Setenv("FAKE_ARGS", filepath.Join(env.WorkDir, "args"))
					return nil
				},
			})
		})
	}
}
