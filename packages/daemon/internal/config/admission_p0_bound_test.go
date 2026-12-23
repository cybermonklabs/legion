package config

import (
	"strings"
	"testing"
)

func TestAdmissionP0BoundReadsAPositiveIntegerAndRefusesLess(t *testing.T) {
	t.Run("2", func(t *testing.T) {
		cfg, err := Load(writeConfigFile(t, minimalFile+"admission_p0_bound: 2\n"), noEnv)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.AdmissionP0Bound == nil || *cfg.AdmissionP0Bound != 2 {
			t.Fatalf("AdmissionP0Bound = %v, want 2", cfg.AdmissionP0Bound)
		}
	})
	for _, value := range []string{"0", "-1", "two", "2147483648"} {
		t.Run(value, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+"admission_p0_bound: "+value+"\n"), noEnv)
			if err == nil {
				t.Fatalf("Load took admission_p0_bound: %s, want a refusal naming the key", value)
			}
			if !strings.Contains(err.Error(), "admission_p0_bound") {
				t.Fatalf("Load error = %q, want it to name admission_p0_bound", err.Error())
			}
		})
	}
}
