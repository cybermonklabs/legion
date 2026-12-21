package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_GOING_FROZEN_SEARCH": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.GoingFrozenSearch != nil {
			t.Error("DISPATCH_TEST_GOING_FROZEN_SEARCH unset: GoingFrozenSearch is set, want nil (the local search)")
		}
		frozenFile := func(answer string) string {
			path := filepath.Join(t.TempDir(), "frozen-search.jsonl")
			line := `{"project":"INFRA","words":"What is the status of INFRA-1588?","reads":[{"read_at":"2026-12-20T01:26:06Z","answer":` + answer + `}]}`
			if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
				t.Fatalf("write the frozen search: %v", err)
			}
			return path
		}
		held := frozenFile(`{"results":[],"total":0,"limit":20,"offset":0,"took_ms":1500}`)
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_GOING_FROZEN_SEARCH": held})
		if boot.GoingFrozenSearch == nil {
			t.Fatal("DISPATCH_TEST_GOING_FROZEN_SEARCH set: GoingFrozenSearch is nil")
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.GoingFrozenSearch != boot.GoingFrozenSearch {
			t.Error("DISPATCH_TEST_GOING_FROZEN_SEARCH: the router is not handed the frozen search")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1",
			"DISPATCH_TEST_GOING_FROZEN_SEARCH": frozenFile(`{"results":[],"took_ms":900,"degraded":"meaning_timeout"}`)},
			"read 1 is degraded (meaning_timeout)")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1",
			"DISPATCH_TEST_GOING_FROZEN_SEARCH": filepath.Join(t.TempDir(), "absent.jsonl")}, "no such file")
		refusedWith(t, map[string]string{"DISPATCH_TEST_GOING_FROZEN_SEARCH": held}, "DISPATCH_TEST_HOOKS=1 required")
	},
})
