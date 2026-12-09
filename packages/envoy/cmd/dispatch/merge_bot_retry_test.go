package main

import (
	"strings"
	"testing"
)

func TestMergeBotRetryRecordSetting(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "off", "on", "ON", "true", " on "} {
		t.Run(value, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_MERGE_BOT_RETRY_RECORD": value}))
			valid := value == "" || value == "off" || value == "on"
			if valid && err != nil {
				t.Fatal(err)
			}
			if valid {
				want := "off"
				if value == "on" {
					want = "on"
				}
				if boot.MergeBotRetryRecord != want {
					t.Fatalf("setting %q resolves to %q; want %q", value, boot.MergeBotRetryRecord, want)
				}
			}
			if !valid && (err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_RETRY_RECORD")) {
				t.Fatalf("setting %q: error = %v; want refusal naming setting", value, err)
			}
		})
	}
}
