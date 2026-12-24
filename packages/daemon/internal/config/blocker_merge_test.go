package config

import (
	"strings"
	"testing"
)

func TestRetiredBlockerMergeWaitWarnsAndDoesNotEnableMergeReads(t *testing.T) {
	for _, value := range []string{"true", "false", "{unparsed: value}"} {
		t.Run(value, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"blocker_merge_ends_wait: "+value+"\n"), noEnv)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], "setting blocker_merge_ends_wait changes nothing:") {
				t.Errorf("Warnings = %q, want one warning that blocker_merge_ends_wait is ignored", cfg.Warnings)
			}
			if cfg.BlockerMergeEndsWait {
				t.Error("the retired key enabled blocker merge reads")
			}
		})
	}
}
