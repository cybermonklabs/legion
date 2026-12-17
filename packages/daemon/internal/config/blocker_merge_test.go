package config

import "testing"

func TestBlockerMergeEndsWaitIsOffUnlessEnabled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, setting string
		on            bool
	}{
		{name: "absent"},
		{name: "off", setting: "blocker_merge_ends_wait: false\n"},
		{name: "on", setting: "blocker_merge_ends_wait: true\n", on: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+tc.setting), noEnv)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.BlockerMergeEndsWait != tc.on {
				t.Fatalf("BlockerMergeEndsWait = %t, want %t", cfg.BlockerMergeEndsWait, tc.on)
			}
		})
	}
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"blocker_merge_ends_wait: neither\n"), noEnv)
	if err == nil || err.Error() != "blocker_merge_ends_wait must be true or false" {
		t.Fatalf("invalid merge-wait setting = %v", err)
	}
}
