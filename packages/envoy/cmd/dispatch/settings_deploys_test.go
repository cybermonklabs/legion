package main

import (
	"fmt"
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_DEPLOY_RECORDER_ORIGIN": func(t *testing.T) {
		const name = "DISPATCH_DEPLOY_RECORDER_ORIGIN"
		for value, want := range map[string]int64{"": 0, "  ": 0, "1": 1, "917360522": 917360522} {
			if got := resolveWith(t, map[string]string{name: value}).DeployRecorderOrigin; got != want {
				t.Errorf("%s=%q: DeployRecorderOrigin = %d, want %d", name, value, got, want)
			}
		}
		for _, value := range []string{"0", "-1", "012", "+12", "1e3", "cybermonklabs/legion", "9223372036854775808"} {
			refusedWith(t, map[string]string{name: value}, fmt.Sprintf("%s (%q) is no GitHub repository id", name, value))
		}
	},
})
