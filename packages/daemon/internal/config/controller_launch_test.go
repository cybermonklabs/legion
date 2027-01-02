package config

import (
	"strings"
	"testing"
)

func TestTheOperatorLaunchesTheControllerUnlessTheFileSaysTheDaemonDoes(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, actorsBase), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.ControllerLaunch != ControllerLaunchOperator {
		t.Fatalf("ControllerLaunch = %q with no controller key, want %q", cfg.ControllerLaunch, ControllerLaunchOperator)
	}
	for _, value := range []ControllerLaunch{ControllerLaunchOperator, ControllerLaunchDaemon} {
		for runtime, file := range map[string]string{"actors": actorsBase, "tmux": minimalFile} {
			cfg, err := LoadForValidation(writeConfigFile(t, "controller: "+string(value)+"\n"+file), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation with controller: %s under %s: %v", value, runtime, err)
			}
			if cfg.ControllerLaunch != value {
				t.Errorf("ControllerLaunch under %s = %q, want %q", runtime, cfg.ControllerLaunch, value)
			}
		}
	}
}

func TestTheControllerKeyIsRefusedWhereTheDaemonCannotLaunchOne(t *testing.T) {
	const noDispatch = "project: DEMO\nstate_dir: /var/lib/legion\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"neither launcher", "controller: pod\n" + actorsBase, `controller must be 'operator' or 'daemon' (got "pod")`},
		{"blank", "controller: \"\"\n" + actorsBase, "controller has no key's shape (" + keyShapeWords + "): it must be 'operator' or 'daemon'"},
		{"under tmux with no Dispatch", "controller: daemon\n" + noDispatch, "controller: daemon needs dispatch_url: the controller the daemon launches works the project's Dispatch issues"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}
