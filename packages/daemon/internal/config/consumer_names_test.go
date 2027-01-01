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
	const refusal = "consumer_names: fresh is not supported: the daemon names each durable consumer by its fixed name alone, and has no fresh names. Write consumer_names: fixed, or remove the key"
	for _, load := range []struct {
		name string
		run  func(string, func(string) string) (Config, error)
	}{{"Load", Load}, {"LoadForValidation", LoadForValidation}, {"LoadForLookup", LoadForLookup}} {
		t.Run(load.name, func(t *testing.T) {
			_, err := load.run(writeConfigFile(t, minimalFile+"consumer_names: fresh\n"), envMap(nil))
			if err == nil || !strings.Contains(err.Error(), refusal) {
				t.Fatalf("%s with consumer_names: fresh = %v, want the refusal %q", load.name, err, refusal)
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

func TestScopedNATSIntakeIsOptIn(t *testing.T) {
	for _, row := range []struct {
		yaml string
		want bool
	}{{"", false}, {"scoped_nats_intake: false\n", false}, {"scoped_nats_intake: true\n", true}} {
		cfg, err := Load(writeConfigFile(t, minimalFile+row.yaml), envMap(nil))
		if err != nil || cfg.ScopedNATSIntake != row.want {
			t.Fatalf("scoped NATS intake with %q = %v, %v; want %v", row.yaml, cfg.ScopedNATSIntake, err, row.want)
		}
	}
}

func TestTheRoleServiceIsOptInAndNeedsDispatch(t *testing.T) {
	const scoped = "scoped_nats_intake: true\n"
	for _, row := range []struct {
		yaml string
		want bool
	}{{"", false}, {"role_service: false\n", false}, {"role_service: true\n" + scoped, true}} {
		cfg, err := Load(writeConfigFile(t, minimalFile+row.yaml), envMap(nil))
		if err != nil || cfg.RoleService != row.want {
			t.Fatalf("the role service with %q = %v, %v; want %v", row.yaml, cfg.RoleService, err, row.want)
		}
	}
	if _, err := Load(writeConfigFile(t, minimalFile+"role_service: true\n"), envMap(nil)); err == nil || !strings.Contains(err.Error(), "role_service: true needs scoped_nats_intake: true") {
		t.Fatalf("role_service: true without scoped_nats_intake = %v, want a refusal that names the key", err)
	}
	const noDispatch = "project: DEMO\nstate_dir: /var/lib/legion\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"
	if _, err := Load(writeConfigFile(t, noDispatch), envMap(nil)); err != nil {
		t.Fatalf("a file with no dispatch_url: %v", err)
	}
	if _, err := Load(writeConfigFile(t, noDispatch+"role_service: true\n"+scoped), envMap(nil)); err == nil || !strings.Contains(err.Error(), "role_service: true needs dispatch_url") {
		t.Fatalf("role_service: true with no dispatch_url = %v, want a refusal that names both keys", err)
	}
}
