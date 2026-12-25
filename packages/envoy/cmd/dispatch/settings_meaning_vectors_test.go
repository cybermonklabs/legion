package main

import (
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
	// The budget's memory is a PostgreSQL size of at least 64MB, 1GB unset; above 44 GiB it is
	// refused only beside workers, whose parallel build asks for a shared-memory segment of it.
	"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": func(t *testing.T) {
		for value, want := range map[string]int64{"": 1 << 30, " ": 1 << 30, "64MB": 64 << 20, " 52GB ": 52 << 30, "65536kB": 64 << 20, "1TB": 1 << 40} {
			if got := resolveWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": value}).MeaningGraphBuild.MemoryBytes; got != want {
				t.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY=%q: %d bytes, want %d", value, got, want)
			}
		}
		withWorkers := resolveWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": "44GB", "DISPATCH_MEANING_GRAPH_BUILD_CPUS": "4", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS": "3"}).MeaningGraphBuild
		if withWorkers != (store.GraphBuildBudget{MemoryBytes: 44 << 30, CPUs: 4, Workers: 3}) {
			t.Errorf("44GB with 3 workers: %+v, want it taken", withWorkers)
		}
		refusedWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": "45GB", "DISPATCH_MEANING_GRAPH_BUILD_CPUS": "2", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS": "1"}, "DISPATCH_MEANING_GRAPH_BUILD_MEMORY")
		for _, value := range []string{"63MB", "65535kB", "0kB", "1GiB", "1.5GB", "1 GB", "52", "3TB"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": value}, "DISPATCH_MEANING_GRAPH_BUILD_MEMORY")
		}
	},
	// The budget's CPUs are a whole number of at least 1 and of 1 + the workers, 1 unset.
	"DISPATCH_MEANING_GRAPH_BUILD_CPUS": func(t *testing.T) {
		for value, want := range map[string]int{"": 1, " ": 1, "1": 1, " 4 ": 4, "32": 32} {
			if got := resolveWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_CPUS": value}).MeaningGraphBuild.CPUs; got != want {
				t.Errorf("DISPATCH_MEANING_GRAPH_BUILD_CPUS=%q: %d, want %d", value, got, want)
			}
		}
		for _, value := range []string{"0", "-1", "1.5", "four"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_CPUS": value}, `DISPATCH_MEANING_GRAPH_BUILD_CPUS="`+value+`" (expected a whole number of at least 1)`)
		}
		refusedWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_CPUS": "3", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS": "3"},
			"DISPATCH_MEANING_GRAPH_BUILD_CPUS=3 is under 1 + DISPATCH_MEANING_GRAPH_BUILD_WORKERS=3")
		refusedWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_WORKERS": "1"},
			"DISPATCH_MEANING_GRAPH_BUILD_CPUS=1 is under 1 + DISPATCH_MEANING_GRAPH_BUILD_WORKERS=1")
	},
	// Each build's workers are a whole number from 0 to 8, 0 unset.
	"DISPATCH_MEANING_GRAPH_BUILD_WORKERS": func(t *testing.T) {
		for value, want := range map[string]int{"": 0, " ": 0, "0": 0, " 3 ": 3, "8": 8} {
			if got := resolveWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_WORKERS": value, "DISPATCH_MEANING_GRAPH_BUILD_CPUS": "9"}).MeaningGraphBuild.Workers; got != want {
				t.Errorf("DISPATCH_MEANING_GRAPH_BUILD_WORKERS=%q: %d, want %d", value, got, want)
			}
		}
		for _, value := range []string{"-1", "9", "2.5", "two"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_WORKERS": value, "DISPATCH_MEANING_GRAPH_BUILD_CPUS": "10"},
				`DISPATCH_MEANING_GRAPH_BUILD_WORKERS="`+value+`" (expected a whole number from 0 to 8)`)
		}
	},
})
