package main

import (
	"strconv"
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_OUTBOX_LANE_WINDOW": func(t *testing.T) {
		const name = "DISPATCH_OUTBOX_LANE_WINDOW"
		if boot := resolveWith(t, nil); boot.OutboxLaneWindow != 0 {
			t.Errorf("unset: OutboxLaneWindow = %d, want 0, which the outbox reads as its default", boot.OutboxLaneWindow)
		}
		for _, want := range []int{1, 1000} {
			t.Run(strconv.Itoa(want), func(t *testing.T) {
				if boot := resolveWith(t, map[string]string{name: strconv.Itoa(want)}); boot.OutboxLaneWindow != want {
					t.Errorf("OutboxLaneWindow = %d, want %d", boot.OutboxLaneWindow, want)
				}
			})
		}
		for _, raw := range []string{"0", "1001", "x", "+1", "-1"} {
			t.Run("refused "+raw, func(t *testing.T) {
				refusedWith(t, map[string]string{name: raw}, name)
			})
		}
	},
})
