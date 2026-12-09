package config

import (
	"strings"
	"testing"
)

// admission_p0_bound is gone: no priority level starts a run outside admission_cap or under a limit
// of its own. A file that still sets it loads, with every other key of it, and keeps one warning
// naming the key, whatever value it gives: projects whose files still carry it keep booting after
// the release, and the warning tells the operator to remove it. No field of the configuration takes
// its value, so the loaded configuration is the one the same file without it gives, its cap
// included.
func TestAConfigurationThatSetsTheRetiredP0BoundLoadsWithAWarning(t *testing.T) {
	without, err := Load(writeConfigFile(t, minimalFile+"admission_cap: 3\n"), noEnv)
	if err != nil {
		t.Fatalf("Load of a file without admission_p0_bound: %v", err)
	}
	if len(without.Warnings) != 0 {
		t.Fatalf("Load of a file without admission_p0_bound warned %+v, want none", without.Warnings)
	}
	for _, value := range []string{"1", "2", "0", "two", "null"} {
		t.Run(value, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+"admission_cap: 3\nadmission_p0_bound: "+value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("Load of admission_p0_bound: %s = %v, want the key accepted with a warning", value, err)
			}
			if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "admission_p0_bound") ||
				!strings.Contains(cfg.Warnings[0], "changes nothing") {
				t.Fatalf("Load warned %+v, want the one warning that names admission_p0_bound and says it changes nothing", cfg.Warnings)
			}
			if cfg.AdmissionCap != without.AdmissionCap {
				t.Errorf("admission_cap reads %d beside admission_p0_bound and %d without it: the retired key moves no capacity",
					cfg.AdmissionCap, without.AdmissionCap)
			}
		})
	}
}
