package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
)

func TestTheConsumerNamingModeIsTheFilesConsumerNames(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block string
		env   map[string]string
		want  consumernames.Mode
	}{
		{name: "absent, the default", want: consumernames.ModeFixed},
		{name: "no value, which reads as absent", block: "consumer_names:\n", want: consumernames.ModeFixed},
		{name: "fixed", block: "consumer_names: fixed\n", want: consumernames.ModeFixed},
		{name: "fresh", block: "consumer_names: fresh\n", want: consumernames.ModeFresh},
		{name: "the environment's variable, which the daemon does not read", env: map[string]string{"ENVOY_CONSUMER_NAMES": "fresh"}, want: consumernames.ModeFixed},
		{name: "the file's fixed over the environment's fresh", block: "consumer_names: fixed\n", env: map[string]string{"ENVOY_CONSUMER_NAMES": "fresh"}, want: consumernames.ModeFixed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+tc.block), envMap(tc.env))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if cfg.ConsumerNames != tc.want {
				t.Fatalf("ConsumerNames = %q, want %q", cfg.ConsumerNames, tc.want)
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
			}{{"Load", Load}, {"LoadForValidation", LoadForValidation}} {
				_, err := load.run(writeConfigFile(t, minimalFile+"consumer_names: "+value+"\n"), envMap(nil))
				if err == nil || !strings.HasPrefix(err.Error(), "consumer_names must be 'fixed' or 'fresh' (got ") {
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
	t.Parallel()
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
