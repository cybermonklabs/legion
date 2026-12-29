package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestARetiredTimerKeyLoadsWithOneWarningAndConfiguresNothing(t *testing.T) {
	plain, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("Load without the key: %v", err)
	}
	for _, tc := range []struct{ key, value string }{
		{key: "worker_stall_backstop_hours", value: "{implementer: 6, tester: 8}"},
		{key: "worker_stall_backstop_hours", value: "{implementer: 0.1, controller: 0}"},
		{key: "worker_stall_backstop_hours", value: "soon"},
		{key: "controller_turn_bound_minutes", value: "90"},
		{key: "controller_turn_bound_minutes", value: "0"},
		{key: "worker_silence_minutes", value: "45"},
		{key: "worker_silence_minutes", value: "2"},
		{key: "worker_background_hours", value: "6"},
		{key: "worker_background_hours", value: "[1, 2]"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+tc.key+": "+tc.value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("Load: %v, want the key accepted with a warning", err)
			}
			head := "setting " + tc.key + " changes nothing: "
			if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], head) {
				t.Fatalf("Warnings = %q, want one that begins %q", cfg.Warnings, head)
			}
			cfg.Warnings, cfg.ConfigFile, cfg.SourceDigest = plain.Warnings, plain.ConfigFile, plain.SourceDigest
			if !reflect.DeepEqual(cfg, plain) {
				t.Errorf("the file that sets %s loads as\n%+v\nwant what it loads as without the key\n%+v", tc.key, cfg, plain)
			}
		})
	}
}

func TestQuietTreeNoticeHoursConfiguresTheControllerWake(t *testing.T) {
	for _, tc := range []struct {
		name    string
		line    string
		want    time.Duration
		wantErr string
	}{
		{name: "default", want: 6 * time.Hour},
		{name: "fractional override", line: "stalled_tree_notice_hours: 5.5\n", want: 5*time.Hour + 30*time.Minute},
		{name: "negative", line: "stalled_tree_notice_hours: -1\n", wantErr: "stalled_tree_notice_hours must be a positive number"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+tc.line), noEnv)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("Load error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.StalledTreeNotice != tc.want || len(cfg.Warnings) != 0 {
				t.Fatalf("quiet-tree notice bound = %s, warnings = %q, want %s without warnings",
					cfg.StalledTreeNotice, cfg.Warnings, tc.want)
			}
		})
	}
}
