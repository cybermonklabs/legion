package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_ISSUE_STREAM_BOUND": func(t *testing.T) {
		for value, want := range map[string]time.Duration{"": 0, " ": 0, "130s": 130 * time.Second, " 2m ": 2 * time.Minute, "250ms": 250 * time.Millisecond} {
			boot := resolveWith(t, map[string]string{"DISPATCH_ISSUE_STREAM_BOUND": value})
			if boot.IssueStreamBound != want {
				t.Errorf("DISPATCH_ISSUE_STREAM_BOUND=%q: IssueStreamBound = %s, want %s", value, boot.IssueStreamBound, want)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.IssueStreamBound != want {
				t.Errorf("DISPATCH_ISSUE_STREAM_BOUND=%q: the router is handed IssueStreamBound = %s, want %s", value, options.IssueStreamBound, want)
			}
		}
		for _, value := range []string{"0", "0s", "-5s", "130", "two minutes"} {
			refusedWith(t, map[string]string{"DISPATCH_ISSUE_STREAM_BOUND": value},
				`DISPATCH_ISSUE_STREAM_BOUND="`+value+`" (expected a positive Go duration`)
		}
	},
})
