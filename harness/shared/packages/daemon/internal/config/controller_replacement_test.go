package config

import (
	"testing"
	"time"
)

func TestAnOldControllerSessionIsReplacedAtADaemonDrivenRelaunch(t *testing.T) {
	t.Run("f: a file that sets no key reads 72", func(t *testing.T) {
		for _, file := range []string{minimalFile, minimalFile + "controller_session_max_age_hours:\n"} {
			cfg, err := Load(writeConfigFile(t, file), noEnv)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.ControllerSessionMaxAge != 72*time.Hour {
				t.Errorf("ControllerSessionMaxAge = %s, want 72h0m0s", cfg.ControllerSessionMaxAge)
			}
		}
	})
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{{"0", 0}, {"48", 48 * time.Hour}, {"0.5", 30 * time.Minute}} {
		t.Run("the file sets "+tc.value, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+"controller_session_max_age_hours: "+tc.value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.ControllerSessionMaxAge != tc.want {
				t.Errorf("ControllerSessionMaxAge = %s, want %s", cfg.ControllerSessionMaxAge, tc.want)
			}
		})
	}
	for _, tc := range []struct{ value, want string }{
		{"-72", "controller_session_max_age_hours must be a positive number, or 0 to turn the rule off"},
		{"\"72\"", "controller_session_max_age_hours must be a number, or 0 to turn the rule off"},
		{"597", "controller_session_max_age_hours must be at most 596, or 0 to turn the rule off"},
	} {
		t.Run("the file sets "+tc.value, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+"controller_session_max_age_hours: "+tc.value+"\n"), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Errorf("Load error = %v, want %q", err, tc.want)
			}
		})
	}
}
