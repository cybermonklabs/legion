package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MEANING_FILL_DUTY": func(t *testing.T) {
		for value, want := range map[string]float64{"": api.DefaultMeaningVectorsPacing.Duty, " ": api.DefaultMeaningVectorsPacing.Duty,
			"0.5": 0.5, " 1 ": 1, "0.01": 0.01, "0.001": 0.001} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_FILL_DUTY": value}); boot.MeaningVectorsFillPacing.Duty != want {
				t.Errorf("DISPATCH_MEANING_FILL_DUTY=%q: got %v, want %v", value, boot.MeaningVectorsFillPacing.Duty, want)
			}
		}
		for _, value := range []string{"0", "-0.1", "1.5", "NaN", "a quarter", "25%", "0.0009", "1e-12"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_FILL_DUTY": value},
				`DISPATCH_MEANING_FILL_DUTY="`+value+`" (expected a number from 0.001 to 1`)
		}
	},
	"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": func(t *testing.T) {
		for value, want := range map[string]int64{"": api.DefaultMeaningVectorsPacing.WALBytesPerSecond,
			" ": api.DefaultMeaningVectorsPacing.WALBytesPerSecond, "1048576": 1048576, " 1 ": 1} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": value}); boot.MeaningVectorsFillPacing.WALBytesPerSecond != want {
				t.Errorf("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND=%q: got %v, want %v", value, boot.MeaningVectorsFillPacing.WALBytesPerSecond, want)
			}
		}
		for _, value := range []string{"0", "-1", "2MiB", "1.5", "9223372036854775808"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": value},
				`DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND="`+value+`" (expected a positive whole number of bytes`)
		}
	},
	"DISPATCH_MEANING_FILL_BATCH": func(t *testing.T) {
		for value, want := range map[string]int{"": api.DefaultMeaningVectorsPacing.Batch,
			" ": api.DefaultMeaningVectorsPacing.Batch, "50": 50, " 1 ": 1} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_FILL_BATCH": value}); boot.MeaningVectorsFillPacing.Batch != want {
				t.Errorf("DISPATCH_MEANING_FILL_BATCH=%q: got %v, want %v", value, boot.MeaningVectorsFillPacing.Batch, want)
			}
		}
		for _, value := range []string{"0", "-1", "1.5", "two hundred"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_FILL_BATCH": value},
				`DISPATCH_MEANING_FILL_BATCH="`+value+`" (expected a positive whole number of sources`)
		}
	},
	"DISPATCH_MEANING_REPAIR_BATCH": func(t *testing.T) {
		for value, want := range map[string]int{"": store.DefaultMeaningVectorOwnerRepairCopies,
			" ": store.DefaultMeaningVectorOwnerRepairCopies, "1": 1, " 1 ": 1} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_REPAIR_BATCH": value}); boot.MeaningVectorOwnerRepairCopies != want {
				t.Errorf("DISPATCH_MEANING_REPAIR_BATCH=%q: got %v, want %v", value, boot.MeaningVectorOwnerRepairCopies, want)
			}
		}
		for _, value := range []string{"0", "-1", "1.5", "one"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_REPAIR_BATCH": value},
				`DISPATCH_MEANING_REPAIR_BATCH="`+value+`" (expected a positive whole number of copies`)
		}
		for _, value := range []string{"2", " 8 "} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_REPAIR_BATCH": value},
				`DISPATCH_MEANING_REPAIR_BATCH="`+strings.TrimSpace(value)+`" (at most 1: each copy a batch writes is a graph insert, up to 1.9 s cold, and a batch is one transaction, which must end within the 5 s every transaction of the server keeps)`)
		}
	},
})
