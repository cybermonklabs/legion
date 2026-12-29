package main

import (
	"maps"
	"path/filepath"
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_LEGION_STATE_TOKEN_DIR": func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "legion-state-tokens")
		if boot := resolveWith(t, map[string]string{"DISPATCH_LEGION_STATE_TOKEN_DIR": " " + missing + " "}); boot.LegionStateTokenDir != missing {
			t.Errorf("LegionStateTokenDir = %q, want %q", boot.LegionStateTokenDir, missing)
		}
		if boot := resolveWith(t, map[string]string{}); boot.LegionStateTokenDir != "" {
			t.Errorf("unset: LegionStateTokenDir = %q, want none", boot.LegionStateTokenDir)
		}
	},
	"DISPATCH_LEGION_STATE_TOKEN_URLS": func(t *testing.T) {
		want := map[string]string{"LEGION": "http://legion.legion.svc:13370"}
		if boot := resolveWith(t, map[string]string{"DISPATCH_LEGION_STATE_TOKEN_URLS": " LEGION=http://legion.legion.svc:13370/ "}); !maps.Equal(boot.LegionStateTokenURLs, want) {
			t.Errorf("LegionStateTokenURLs = %v, want %v", boot.LegionStateTokenURLs, want)
		}
		if boot := resolveWith(t, map[string]string{}); boot.LegionStateTokenURLs != nil {
			t.Errorf("unset: LegionStateTokenURLs = %v, want none", boot.LegionStateTokenURLs)
		}
		refusedWith(t, map[string]string{"DISPATCH_LEGION_STATE_TOKEN_URLS": "LEGION=http://legion.legion.svc:13370/v1"}, "DISPATCH_LEGION_STATE_TOKEN_URLS entry 1 of 1 binds LEGION")
	},
})
