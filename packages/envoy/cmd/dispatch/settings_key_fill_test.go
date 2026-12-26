package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_KEY_FILL_DUTY": func(t *testing.T) {
		for value, want := range map[string]float64{"": api.DefaultKeyFillPacing.Duty, " ": api.DefaultKeyFillPacing.Duty,
			"0.5": 0.5, " 1 ": 1, "0.001": 0.001} {
			boot := resolveWith(t, map[string]string{"DISPATCH_KEY_FILL_DUTY": value})
			if boot.KeyFillPacing.Duty != want || boot.MeaningVectorsFillPacing != api.DefaultMeaningVectorsPacing {
				t.Errorf("DISPATCH_KEY_FILL_DUTY=%q: got the key fill's duty %v and the meaning vector fill's pacing %+v, want %v and its default",
					value, boot.KeyFillPacing.Duty, boot.MeaningVectorsFillPacing, want)
			}
		}
		for _, value := range []string{"0", "-0.1", "1.5", "NaN", "a quarter", "0.0009"} {
			refusedWith(t, map[string]string{"DISPATCH_KEY_FILL_DUTY": value},
				`DISPATCH_KEY_FILL_DUTY="`+value+`" (expected a number from 0.001 to 1`)
		}
	},
	"DISPATCH_KEY_FILL_WAL_BYTES_PER_SECOND": func(t *testing.T) {
		for value, want := range map[string]int64{"": api.DefaultKeyFillPacing.WALBytesPerSecond,
			" ": api.DefaultKeyFillPacing.WALBytesPerSecond, "1048576": 1048576, " 1 ": 1} {
			boot := resolveWith(t, map[string]string{"DISPATCH_KEY_FILL_WAL_BYTES_PER_SECOND": value})
			if boot.KeyFillPacing.WALBytesPerSecond != want || boot.MeaningVectorsFillPacing != api.DefaultMeaningVectorsPacing {
				t.Errorf("DISPATCH_KEY_FILL_WAL_BYTES_PER_SECOND=%q: got the key fill's rate %v and the meaning vector fill's pacing %+v, want %v and its default",
					value, boot.KeyFillPacing.WALBytesPerSecond, boot.MeaningVectorsFillPacing, want)
			}
		}
		for _, value := range []string{"0", "-1", "2MiB", "1.5", "9223372036854775808"} {
			refusedWith(t, map[string]string{"DISPATCH_KEY_FILL_WAL_BYTES_PER_SECOND": value},
				`DISPATCH_KEY_FILL_WAL_BYTES_PER_SECOND="`+value+`" (expected a positive whole number of bytes`)
		}
	},
})

func TestTheTwoFillsKeepTheirOwnPace(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{
		"DISPATCH_KEY_FILL_DUTY":                     "0.125",
		"DISPATCH_KEY_FILL_WAL_BYTES_PER_SECOND":     "524288",
		"DISPATCH_MEANING_FILL_DUTY":                 "0.5",
		"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": "4194304",
	})
	if boot.KeyFillPacing != (api.FillPacing{Duty: 0.125, WALBytesPerSecond: 524288}) ||
		boot.MeaningVectorsFillPacing != (api.FillPacing{Duty: 0.5, WALBytesPerSecond: 4194304}) {
		t.Errorf("the two fills share a pace: key=%+v meaning=%+v", boot.KeyFillPacing, boot.MeaningVectorsFillPacing)
	}
}
