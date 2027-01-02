package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_DEPLOY_RECORDER_ORIGIN": func(t *testing.T) {
		const name = "DISPATCH_DEPLOY_RECORDER_ORIGIN"
		for value, want := range map[string]int64{"": 0, "  ": 0, "1": 1, "917360522": 917360522, " 12": 12, "012": 12} {
			boot := resolveWith(t, map[string]string{name: value})
			if boot.DeployRecorderOrigin != want {
				t.Errorf("%s=%q: DeployRecorderOrigin = %d, want %d", name, value, boot.DeployRecorderOrigin, want)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.DeployRecorderOrigin != want {
				t.Errorf("%s=%q: the router is handed DeployRecorderOrigin = %d, want %d", name, value, options.DeployRecorderOrigin, want)
			}
		}
		for _, value := range []string{"0", "-1", "+12", "1e3", "cybermonklabs/legion", "9223372036854775808"} {
			refusedWith(t, map[string]string{name: value}, fmt.Sprintf("%s=%q (expected a GitHub repository id, a positive decimal number)", name, value))
		}
	},
	"DISPATCH_DEPLOY_RECORDER_ROWS": func(t *testing.T) {
		const name = "DISPATCH_DEPLOY_RECORDER_ROWS"
		boot := resolveWith(t, map[string]string{name: "workflow=session=acme/widgets=delivery"})
		if owner, found := boot.DeployRecorderRows[core.DeployRecorderRow{Repo: "acme/widgets", Program: "delivery"}]; !found || len(boot.DeployRecorderRows) != 1 || owner != (core.DeployRecorderOwner{Service: "workflow", Session: "session"}) {
			t.Errorf("%s names one row of the program delivery: DeployRecorderRows = %v, want that row alone", name, boot.DeployRecorderRows)
		}
		refusedWith(t, map[string]string{name: "workflow=session=acme/widgets=delivery workflow=session=Acme/Widgets=delivery"}, "entry 2 repeats a deploy row")
	},
})
