package main

import (
	"path/filepath"
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_LEGION_STATE_TOKEN_DIR": func(t *testing.T) {
		// The directory of the read-only bearers the Legion state intake's whole reads present,
		// a file per project key (legion.stateToken, daemon API contract entry 20261130025255),
		// taken trimmed and never read at boot: each read reads its project's file, so a
		// directory that does not exist yet boots.
		missing := filepath.Join(t.TempDir(), "legion-state-tokens")
		if boot := resolveWith(t, map[string]string{"DISPATCH_LEGION_STATE_TOKEN_DIR": " " + missing + " "}); boot.LegionStateTokenDir != missing {
			t.Errorf("LegionStateTokenDir = %q, want %q", boot.LegionStateTokenDir, missing)
		}
		if boot := resolveWith(t, map[string]string{}); boot.LegionStateTokenDir != "" {
			t.Errorf("unset: LegionStateTokenDir = %q, want none", boot.LegionStateTokenDir)
		}
	},
})
