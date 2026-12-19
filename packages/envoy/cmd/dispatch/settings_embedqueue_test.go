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
		// Its reader: the embedder newEmbedder builds, which calls nothing and names itself.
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
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageFillTimeout != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT unset: CoverageFillTimeout = %v, want 0 (embedqueue's own)", boot.CoverageFillTimeout)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"})
		if boot.CoverageFillTimeout != time.Second {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT: CoverageFillTimeout = %v, want 1s", boot.CoverageFillTimeout)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_COVERAGE_FILL_BACKOFF": func(t *testing.T) {
		const name = "DISPATCH_TEST_COVERAGE_FILL_BACKOFF"
		t.Run("unset", func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.CoverageFillBackoff != 0 {
				t.Errorf("%s unset: CoverageFillBackoff = %v, want 0 (embedqueue's own)", name, boot.CoverageFillBackoff)
			}
		})
		for _, want := range []time.Duration{100 * time.Millisecond, 10 * time.Second} {
			t.Run(want.String(), func(t *testing.T) {
				boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
				if boot.CoverageFillBackoff != want {
					t.Errorf("%s: CoverageFillBackoff = %v, want %v", name, boot.CoverageFillBackoff, want)
				}
			})
		}
		t.Run("without_hooks", func(t *testing.T) {
			refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		})
		t.Run("above_maximum", func(t *testing.T) {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "11s"},
				name+`="11s" (expected at most 10s`)
		})
		t.Run("nonpositive", func(t *testing.T) {
			for _, invalid := range []string{"0s", "-1s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
					fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
			}
		})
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
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageFillFailures != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES unset: CoverageFillFailures = %d, want 0", boot.CoverageFillFailures)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_FAILURES": "2"})
		if boot.CoverageFillFailures != 2 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES: CoverageFillFailures = %d, want 2", boot.CoverageFillFailures)
		}
		for _, invalid := range []string{"two", "-1", "0", "1.5"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_FAILURES": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_FAILURES=%q (expected a positive integer)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_FAILURES": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_EMBEDDER_OFF": func(t *testing.T) {
		// Azure's own environment, the one shape that builds an embedder with no AWS SDK and
		// no model service reachable, so the switch is what decides and not the credentials.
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
