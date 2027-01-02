package config

import (
	"strings"
	"testing"
)

func TestConsumerNamesFixedOrAbsentAreAccepted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block string
		env   map[string]string
	}{
		{name: "absent, the default"},
		{name: "no value, which reads as absent", block: "consumer_names:\n"},
		{name: "fixed", block: "consumer_names: fixed\n"},
		{name: "the environment's variable, which the daemon does not read", env: map[string]string{"ENVOY_CONSUMER_NAMES": "fresh"}},
		{name: "the file's fixed over the environment's fresh", block: "consumer_names: fixed\n", env: map[string]string{"ENVOY_CONSUMER_NAMES": "fresh"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+tc.block), envMap(tc.env))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
		})
	}
}

func TestFreshConsumerNamesAreRefusedWhenTheConfigurationIsRead(t *testing.T) {
	for _, load := range []struct {
		name string
		run  func(string, func(string) string) (Config, error)
	}{{"Load", Load}, {"LoadForValidation", LoadForValidation}, {"LoadForLookup", LoadForLookup}} {
		t.Run(load.name, func(t *testing.T) {
			_, err := load.run(writeConfigFile(t, minimalFile+"consumer_names: fresh\n"), envMap(nil))
			if err == nil || !strings.Contains(err.Error(), "consumer_names: fresh") {
				t.Fatalf("%s with consumer_names: fresh = %v, want a refusal naming the setting", load.name, err)
			}
		})
	}
}

func TestAnUnknownConsumerNamingModeIsRefused(t *testing.T) {
	for _, value := range []string{"Fresh", `"fresh "`, "on", `""`} {
		t.Run(value, func(t *testing.T) {
			for _, load := range []struct {
				name string
				run  func(string, func(string) string) (Config, error)
			}{{"Load", Load}, {"LoadForValidation", LoadForValidation}, {"LoadForLookup", LoadForLookup}} {
				_, err := load.run(writeConfigFile(t, minimalFile+"consumer_names: "+value+"\n"), envMap(nil))
				if err == nil || !strings.HasPrefix(err.Error(), "consumer_names must be 'fixed' (got ") {
					t.Fatalf("%s with consumer_names: %s = %v, want the refusal naming the key and the value", load.name, value, err)
				}
			}
		})
	}
}

func TestTheDaemonAlwaysUsesTheRoleService(t *testing.T) {
	const settings = "dispatch_url: http://127.0.0.1:8080\nscoped_nats_intake: true\n"
	base := strings.NewReplacer("dispatch_url: http://127.0.0.1:8080\n", "", "scoped_nats_intake: true\n", "").Replace(minimalFile)
	for _, load := range []struct {
		name string
		run  func(string, func(string) string) (Config, error)
	}{{"Load", Load}, {"LoadForValidation", LoadForValidation}, {"LoadForConfigCheck", LoadForConfigCheck}} {
		t.Run(load.name, func(t *testing.T) {
			for _, key := range []string{"", "role_service: true\n", "role_service: null\n"} {
				if cfg, err := load.run(writeConfigFile(t, base+settings+key), envMap(nil)); err != nil || !cfg.ScopedNATSIntake {
					t.Errorf("with %q = scoped intake %t, %v; want the file accepted", key, cfg.ScopedNATSIntake, err)
				}
			}
			for name, row := range map[string]struct{ yaml, want string }{
				"the switch turned off":       {settings + "role_service: false\n", "role_service: false"},
				"no Dispatch":                 {"scoped_nats_intake: true\n", "dispatch_url is required"},
				"no Dispatch, the key on":     {"scoped_nats_intake: true\nrole_service: true\n", "dispatch_url is required"},
				"no word of the scoped calls": {"dispatch_url: http://127.0.0.1:8080\n", "scoped_nats_intake: true is required"},
				"the scoped calls turned off": {"dispatch_url: http://127.0.0.1:8080\nscoped_nats_intake: false\n", "scoped_nats_intake: true is required"},
			} {
				_, err := load.run(writeConfigFile(t, base+row.yaml), envMap(nil))
				if err == nil || !strings.HasPrefix(err.Error(), row.want) || !strings.Contains(err.Error(), "role service") {
					t.Errorf("%s = %v, want a refusal that starts with %q and gives the role service as the cause", name, err, row.want)
				}
			}
		})
	}
}
