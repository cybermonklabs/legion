package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_VERDICT_APP_ID": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.VerdictAppID != "" {
			t.Errorf("unset: VerdictAppID = %q, want empty, which trusts no tester or architect run", boot.VerdictAppID)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": "  "}); boot.VerdictAppID != "" {
			t.Errorf("blank: VerdictAppID = %q, want empty", boot.VerdictAppID)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": " 05341240 "}); boot.VerdictAppID != "5341240" {
			t.Errorf("VerdictAppID = %q, want %q", boot.VerdictAppID, "5341240")
		}
		for _, value := range []string{"x", "0", "-1", "5341240x", "5 341 240"} {
			refusedWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": value}, "DISPATCH_VERDICT_APP_ID")
		}
		refusedWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": "x", "DISPATCH_REVIEWER_APP_ID": "5341243"}, "DISPATCH_VERDICT_APP_ID")
	},
	"DISPATCH_REVIEWER_APP_ID": func(t *testing.T) {
		for _, value := range []string{"5341243", "+5"} {
			logged := &logtest.Recorder{}
			logtest.SetDefault(t, logged)
			if boot := resolveWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": value}); boot.VerdictAppID != "" {
				t.Errorf("DISPATCH_REVIEWER_APP_ID=%s alone: VerdictAppID = %q, want empty", value, boot.VerdictAppID)
			}
			warned := 0
			for _, record := range logged.Records() {
				if record.Level == slog.LevelWarn && strings.Contains(record.Message, "DISPATCH_REVIEWER_APP_ID is no longer read") {
					warned++
				}
			}
			if warned != 1 {
				t.Errorf("DISPATCH_REVIEWER_APP_ID=%s: %d warnings that it is no longer read in %v, want one", value, warned, logged.Records())
			}
		}
	},
	"DISPATCH_FORWARD_MERGE_MANUAL_RESULTS": func(t *testing.T) {
		for name, env := range map[string]map[string]string{"unset": nil, "empty": {"DISPATCH_FORWARD_MERGE_MANUAL_RESULTS": ""},
			"off": {"DISPATCH_FORWARD_MERGE_MANUAL_RESULTS": "off"}} {
			if boot := resolveWith(t, env); boot.ForwardMergeManualResults {
				t.Errorf("DISPATCH_FORWARD_MERGE_MANUAL_RESULTS %s: ForwardMergeManualResults true, want the gate's reuse kept", name)
			}
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_FORWARD_MERGE_MANUAL_RESULTS": "on"})
		if !boot.ForwardMergeManualResults {
			t.Error("DISPATCH_FORWARD_MERGE_MANUAL_RESULTS=on: ForwardMergeManualResults false")
		}
		if !appContextOptions(boot, routes.AppContextOptions{}).ForwardMergeManualResults {
			t.Error("DISPATCH_FORWARD_MERGE_MANUAL_RESULTS=on: the app context's checks deps leave the gate's reuse on")
		}
		for _, value := range []string{"yes", "true", "1", "ON"} {
			refusedWith(t, map[string]string{"DISPATCH_FORWARD_MERGE_MANUAL_RESULTS": value}, `DISPATCH_FORWARD_MERGE_MANUAL_RESULTS="`+value+`"`)
		}
	},
})
