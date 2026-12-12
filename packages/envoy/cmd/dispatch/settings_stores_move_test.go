package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/storesmove"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_STORES_MOVE_BATCH": storesMoveCountCase("DISPATCH_TEST_STORES_MOVE_BATCH",
		func(options storesmove.Options) int { return options.Batch }),
	"DISPATCH_TEST_STORES_MOVE_STOP_AFTER": storesMoveCountCase("DISPATCH_TEST_STORES_MOVE_STOP_AFTER",
		func(options storesmove.Options) int { return options.StopAfter }),
	"DISPATCH_TEST_STORES_MOVE_SWAP_ATTEMPTS": storesMoveCountCase("DISPATCH_TEST_STORES_MOVE_SWAP_ATTEMPTS",
		func(options storesmove.Options) int { return options.SwapAttempts }),
	"DISPATCH_TEST_STORES_MOVE_HOLD_FILE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.StoresMove.HoldFile != "" {
			t.Errorf("DISPATCH_TEST_STORES_MOVE_HOLD_FILE unset: HoldFile = %q, want none", boot.StoresMove.HoldFile)
		}
		const path = "/scratch/hold-the-move"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_STORES_MOVE_HOLD_FILE": " " + path + " "}); boot.StoresMove.HoldFile != path {
			t.Errorf("DISPATCH_TEST_STORES_MOVE_HOLD_FILE: HoldFile = %q, want %q", boot.StoresMove.HoldFile, path)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_STORES_MOVE_HOLD_FILE": path}, "DISPATCH_TEST_HOOKS=1 required")
	},
})

// storesMoveCountCase holds each count to the move's own default when unset, a positive count
// under the test hooks, and a refusal without the hooks or for anything but decimal digits.
func storesMoveCountCase(name string, read func(storesmove.Options) int) func(t *testing.T) {
	return func(t *testing.T) {
		if got := read(resolveWith(t, map[string]string{}).StoresMove); got != 0 {
			t.Errorf("%s unset: %d, want 0, the move's own default", name, got)
		}
		if got := read(resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: " 3 "}).StoresMove); got != 3 {
			t.Errorf("%s=3: %d, want 3", name, got)
		}
		for _, invalid := range []string{"none", "-1", "+1", "0", "1.5", "999999999999999999999999999999"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive integer)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "3"}, "DISPATCH_TEST_HOOKS=1 required")
	}
}
