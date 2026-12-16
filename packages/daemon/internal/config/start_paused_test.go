package config

import "testing"

// start_paused is a top-level boolean: the loader takes true and false with no warning, and the
// daemon reads it at its boot.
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

// A start_paused that is not a boolean is refused, naming the key.
func TestStartPausedRefusesANonBoolean(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"start_paused: soon\n"), noEnv)
	if err == nil || err.Error() != "start_paused must be true or false" {
		t.Fatalf("LoadForValidation error = %v, want %q", err, "start_paused must be true or false")
	}
}
