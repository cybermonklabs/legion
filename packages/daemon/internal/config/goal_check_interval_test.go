package config

import (
	"testing"
	"time"
)

func TestGoalCheckIntervalMinutes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		line    string
		want    time.Duration
		wantErr string
	}{
		{name: "default", want: time.Hour},
		{name: "blank", line: "goal_check_interval_minutes:\n", want: time.Hour},
		{name: "decimal", line: "goal_check_interval_minutes: 0.05\n", want: 3 * time.Second},
		{name: "largest", line: "goal_check_interval_minutes: 35791\n", want: 35791 * time.Minute},
		{name: "zero", line: "goal_check_interval_minutes: 0\n", wantErr: "goal_check_interval_minutes must be a positive number"},
		{name: "too large", line: "goal_check_interval_minutes: 35791.5\n", wantErr: "goal_check_interval_minutes must be at most 35791"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+tc.line), noEnv)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("LoadForValidation error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.GoalCheckInterval != tc.want {
				t.Errorf("GoalCheckInterval = %s, want %s", cfg.GoalCheckInterval, tc.want)
			}
		})
	}
}
