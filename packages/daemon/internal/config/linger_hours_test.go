package config

import (
	"strings"
	"testing"
)

func TestRetiredLingerHoursAcceptsItsPreviousValues(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		cfg, err := LoadForValidation(writeConfigFile(t, minimalFile), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation: %v", err)
		}
		if len(cfg.Warnings) != 0 {
			t.Fatalf("warnings = %v, want none when linger_hours is absent", cfg.Warnings)
		}
	})
	for _, value := range []string{"0.3", "1.5", "72", "596", "0", "-0.5", ".nan", "596.5", ".inf", "soon", `"0.3"`} {
		t.Run(value, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"linger_hours: "+value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "linger_hours") {
				t.Fatalf("warnings = %v, want one warning naming linger_hours", cfg.Warnings)
			}
		})
	}
}
