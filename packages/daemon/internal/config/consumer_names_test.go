package config

import (
	"strings"
	"testing"
)

func TestTheConsumerNamingModeIsTheFilesConsumerNames(t *testing.T) {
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
			if err == nil {
				t.Fatal("consumer_names: fresh was accepted")
			}
			for _, words := range []string{"consumer_names: fresh is not supported", "the daemon's database pool refuses the statements outside a transaction that fresh names need", "Write consumer_names: fixed, or remove the key"} {
				if !strings.Contains(err.Error(), words) {
					t.Errorf("the refusal %q does not explain %q", err, words)
				}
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
