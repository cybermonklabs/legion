package config

import (
	"testing"
)

func TestStalledTreeNoticeHoursRefuses(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  string
	}{
		{"0", "stalled_tree_notice_hours must be a positive number"},
		{"-6", "stalled_tree_notice_hours must be a positive number"},
		{".nan", "stalled_tree_notice_hours must be a positive number"},
		{"596.5", "stalled_tree_notice_hours must be at most 596"},
		{".inf", "stalled_tree_notice_hours must be at most 596"},
		{"soon", "stalled_tree_notice_hours must be a number"},
		{"\"6\"", "stalled_tree_notice_hours must be a number"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+"stalled_tree_notice_hours: "+tc.value+"\n"), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Errorf("LoadForValidation error = %v, want %q", err, tc.want)
			}
		})
	}
}
