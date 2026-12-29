package main

import (
	"fmt"
	"testing"
	"time"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": func(t *testing.T) {
		for _, value := range []int64{1, 10000, 9223372036854775807} {
			raw := fmt.Sprint(value)
			if got := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": raw}).HNSWFreezeThreshold; got != value {
				t.Errorf("threshold = %d, want %d", got, value)
			}
		}
		for _, raw := range []string{"0", "-1", "+1", "1.5", "9223372036854775808"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": raw}, "expected a positive int64 age")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": "10000"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_HNSW_FREEZE_INTERVAL": func(t *testing.T) {
		for _, every := range []time.Duration{time.Millisecond, time.Second, time.Hour} {
			if got := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL": every.String()}).HNSWFreezeInterval; got != every {
				t.Errorf("interval = %s, want %s", got, every)
			}
		}
		for _, raw := range []string{"0s", "-1s", "invalid"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL": raw}, "expected a positive Go duration")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL": "1h1ns"}, "expected at most 1h")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HNSW_FREEZE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
})
