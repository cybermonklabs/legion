package config

import (
	"strings"
	"testing"
)

func TestRetiredLingerHoursDoesNotBlockConfig(t *testing.T) {
	for _, value := range []string{"72", "soon"} {
		t.Run(value, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"linger_hours: "+value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("the retired setting blocked configuration: %v", err)
			}
			for _, warning := range cfg.Warnings {
				if strings.Contains(warning, "linger_hours") {
					return
				}
			}
			t.Fatalf("the retired setting was not reported in warnings: %v", cfg.Warnings)
		})
	}
}
