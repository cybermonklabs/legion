package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_DEV_EMBEDDER": func(t *testing.T) {
		boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}))
		if err != nil {
			t.Fatalf("DISPATCH_DEV_EMBEDDER=1 under dev sign-in: %v", err)
		}
		embedder, err := newEmbedder(context.Background(), boot.Embedder)
		if err != nil || embedder == nil || embedder.Identity() != embed.NewDev().Identity() {
			t.Fatalf("newEmbedder = %v, %v, want the dev embedder", embedder, err)
		}
		refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}, "DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1")
	},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageStatementTimeout != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT unset: CoverageStatementTimeout = %v, want 0 (embedqueue's 10 s)", boot.CoverageStatementTimeout)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"})
		if boot.CoverageStatementTimeout != 200*time.Millisecond {
			t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT: CoverageStatementTimeout = %v, want 200ms", boot.CoverageStatementTimeout)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_EMBEDDER_OFF": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{
			"DISPATCH_TEST_HOOKS":        "1",
			"DISPATCH_TEST_EMBEDDER_OFF": "1",
		})); !boot.EmbedderOff {
			t.Error("DISPATCH_TEST_EMBEDDER_OFF=1: EmbedderOff false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EMBEDDER_OFF": "true"}); boot.EmbedderOff {
			t.Error("DISPATCH_TEST_EMBEDDER_OFF=true: EmbedderOff true, want only 1 to set it")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.EmbedderOff {
			t.Error("unset: EmbedderOff true")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
})
