package main

import (
	"strings"
	"testing"
)

func TestMergeBotGateAbsentSettingRejectsUnknownValues(t *testing.T) {
	_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_MERGE_BOT_GATE_ABSENT": "ignore"}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_GATE_ABSENT") {
		t.Fatalf("unknown gate-absence policy was not refused: %v", err)
	}
	for _, tc := range []struct {
		value string
		allow bool
	}{{"", false}, {"block", false}, {"allow", true}} {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_MERGE_BOT_GATE_ABSENT": tc.value}))
		if err != nil || boot.MergeBotGateAbsentAllow != tc.allow {
			t.Fatalf("setting %q: allow=%t err=%v, want %t", tc.value, boot.MergeBotGateAbsentAllow, err, tc.allow)
		}
	}
}
