package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_DEFINE_BOUND": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.DefineBound != 0 {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND unset: DefineBound = %v, want 0 (the server's own 150 seconds)", boot.DefineBound)
		}
		const shortBound = 10 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":        "1",
			"DISPATCH_TEST_DEFINE_BOUND": shortBound.String(),
		})
		if boot.DefineBound != shortBound {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND: DefineBound = %v, want %v", boot.DefineBound, shortBound)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.DefineBound != shortBound {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND: the router is handed DefineBound = %v, want %v", options.DefineBound, shortBound)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DEFINE_BOUND": "150s"}); boot.DefineBound != 150*time.Second {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND=150s: DefineBound = %v, want 2m30s", boot.DefineBound)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DEFINE_BOUND": "150.001s"},
			`DISPATCH_TEST_DEFINE_BOUND="150.001s" (expected at most 2m30s`)
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DEFINE_BOUND": invalid},
				fmt.Sprintf("DISPATCH_TEST_DEFINE_BOUND=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DEFINE_BOUND": "10s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
})
