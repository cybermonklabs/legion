package config

import (
	"strings"
	"testing"
)

func TestRetiredP0BoundWarnsAndDoesNotSetAdmission(t *testing.T) {
	for _, row := range []struct {
		cap, bound string
		wantCap    int
	}{
		{"12", "70", 12}, {"51", "23", 51}, {"10", "1", 10}, {"24", "2", 24},
		{"3", "{unparsed: value}", 3},
	} {
		t.Run(row.bound, func(t *testing.T) {
			body := minimalFile + "admission_cap: " + row.cap + "\nadmission_p0_bound: " + row.bound + "\n"
			cfg, err := LoadForValidation(writeConfigFile(t, body), noEnv)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], "setting admission_p0_bound changes nothing:") {
				t.Errorf("Warnings = %q, want one warning that admission_p0_bound is ignored", cfg.Warnings)
			}
			if cfg.AdmissionCap != row.wantCap || cfg.AdmissionP0Bound != nil {
				t.Errorf("admission cap = %d, P0 bound = %v; want cap %d and no configured P0 bound", cfg.AdmissionCap, cfg.AdmissionP0Bound, row.wantCap)
			}
		})
	}
}
