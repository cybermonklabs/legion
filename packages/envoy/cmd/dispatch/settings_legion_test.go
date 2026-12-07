package main

import (
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_LEGION_STATUS_SCOPE": func(t *testing.T) {
		// on turns the refusal on and is handed to the router, which passes it to the API's
		// dependencies (routes.BuildAppContext). The router shows no dependencies, so the case
		// checks the hand-off to it, as the DISPATCH_NATS_DISABLED case does. Unset and off
		// leave it off. Any other value refuses the boot and names the value, so a misspelt on
		// never leaves the refusal off in silence.
		boot := resolveWith(t, map[string]string{"DISPATCH_LEGION_STATUS_SCOPE": "on"})
		if !boot.LegionStatusScope {
			t.Error("DISPATCH_LEGION_STATUS_SCOPE=on: LegionStatusScope false")
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); !options.LegionStatusScope {
			t.Error("DISPATCH_LEGION_STATUS_SCOPE=on: the router is handed LegionStatusScope = false, want true")
		}
		for name, overrides := range map[string]map[string]string{
			"unset": {},
			"off":   {"DISPATCH_LEGION_STATUS_SCOPE": "off"},
		} {
			boot := resolveWith(t, overrides)
			if boot.LegionStatusScope {
				t.Errorf("DISPATCH_LEGION_STATUS_SCOPE %s: LegionStatusScope true", name)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.LegionStatusScope {
				t.Errorf("DISPATCH_LEGION_STATUS_SCOPE %s: the router is handed LegionStatusScope = true, want false", name)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_LEGION_STATUS_SCOPE": "yes"}, `DISPATCH_LEGION_STATUS_SCOPE="yes"`)
	},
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
