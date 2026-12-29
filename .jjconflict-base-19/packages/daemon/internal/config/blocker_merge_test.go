package config

import "testing"

func TestBlockerMergeWaitConfigurationDefaultsOff(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{name: "unset"},
		{name: "false", text: "blocker_merge_ends_wait: false\n"},
		{name: "true", text: "blocker_merge_ends_wait: true\n", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+tc.text), noEnv)
			if err != nil || cfg.BlockerMergeEndsWait != tc.want {
				t.Fatalf("blocker_merge_ends_wait = %t, %v; want %t", cfg.BlockerMergeEndsWait, err, tc.want)
			}
		})
	}
}
