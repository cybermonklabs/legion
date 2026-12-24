package config

import "testing"

func TestStartPausedIsATopLevelBoolean(t *testing.T) {
	for _, value := range []string{"true", "false"} {
		t.Run(value, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"start_paused: "+value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if len(cfg.Warnings) != 0 {
				t.Fatalf("start_paused: %s warned %q, want no warning", value, cfg.Warnings)
			}
		})
	}
}

func TestStartPausedRefusesANonBoolean(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"start_paused: soon\n"), noEnv)
	if err == nil || err.Error() != "start_paused must be true or false" {
		t.Fatalf("LoadForValidation error = %v, want %q", err, "start_paused must be true or false")
	}
}
