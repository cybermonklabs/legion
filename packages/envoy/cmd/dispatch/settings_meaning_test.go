package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MEANING_FILL_DUTY": func(t *testing.T) {
		// A number from 0.001 to 1, whitespace at either end ignored; unset or empty, the default.
		// Any other value refuses the boot, naming the variable and the value: below 0.001, a
		// duty asks for sleeps past what a time.Duration holds (1e-12 after a batch of 1 s did),
		// which the review of c49b480eedf7 saw wrap to no sleep at all.
		for value, want := range map[string]float64{"": api.DefaultMeaningCodesPacing.Duty, " ": api.DefaultMeaningCodesPacing.Duty,
			"0.5": 0.5, " 1 ": 1, "0.01": 0.01, "0.001": 0.001} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_FILL_DUTY": value}); boot.MeaningCodesFillPacing.Duty != want {
				t.Errorf("DISPATCH_MEANING_FILL_DUTY=%q: Duty = %v, want %v", value, boot.MeaningCodesFillPacing.Duty, want)
			}
		}
		for _, value := range []string{"0", "-0.1", "1.5", "NaN", "a quarter", "25%", "0.0009", "1e-12"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_FILL_DUTY": value},
				`DISPATCH_MEANING_FILL_DUTY="`+value+`" (expected a number from 0.001 to 1`)
		}
	},
	"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": func(t *testing.T) {
		// A positive whole number of bytes, whitespace at either end ignored; unset or empty, the
		// default. Any other value refuses the boot, naming the variable and the value.
		for value, want := range map[string]int64{"": api.DefaultMeaningCodesPacing.WALBytesPerSecond,
			" ": api.DefaultMeaningCodesPacing.WALBytesPerSecond, "1048576": 1048576, " 1 ": 1} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": value}); boot.MeaningCodesFillPacing.WALBytesPerSecond != want {
				t.Errorf("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND=%q: WALBytesPerSecond = %v, want %v", value, boot.MeaningCodesFillPacing.WALBytesPerSecond, want)
			}
		}
		for _, value := range []string{"0", "-1", "2MiB", "1.5", "9223372036854775808"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": value},
				`DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND="`+value+`" (expected a positive whole number of bytes`)
		}
	},
})
