package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MEANING_FILL_DUTY": func(t *testing.T) {
		for value, want := range map[string]float64{"": search.DefaultMeaningVectorsPacing.Duty, " ": search.DefaultMeaningVectorsPacing.Duty,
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
		for value, want := range map[string]int64{"": search.DefaultMeaningVectorsPacing.WALBytesPerSecond,
			" ": search.DefaultMeaningVectorsPacing.WALBytesPerSecond, "1048576": 1048576, " 1 ": 1} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": value}); boot.MeaningVectorsFillPacing.WALBytesPerSecond != want {
				t.Errorf("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND=%q: got %v, want %v", value, boot.MeaningVectorsFillPacing.WALBytesPerSecond, want)
			}
		}
		for _, value := range []string{"0", "-1", "2MiB", "1.5", "9223372036854775808"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": value},
				`DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND="`+value+`" (expected a positive whole number of bytes`)
		}
	},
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

// TestParseGraphBuildMemoryReadsPostgresUnits: a graph build's memory is written as PostgreSQL
// writes maintenance_work_mem, a whole number and one of kB, MB, GB and TB, each 1024 of the one
// below; PostgreSQL's own largest value, 2147483647kB, is taken, and anything larger, a number with
// no unit, a unit PostgreSQL does not spell so, a fraction and a negative are refused, each naming
// what it was given.
func TestParseGraphBuildMemoryReadsPostgresUnits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw  string
		want int64
	}{
		{"44GB", 47244640256},
		{"2GB", 2147483648},
		{"512MB", 536870912},
		{"1024kB", 1048576},
		{"1TB", 1 << 40},
		{"2147483647kB", 2147483647 * 1024},
	} {
		if got, err := parseGraphBuildMemory(row.raw); err != nil || got != row.want {
			t.Errorf("parseGraphBuildMemory(%q) = %d, %v, want %d", row.raw, got, err, row.want)
		}
	}
	for _, raw := range []string{"2147483648kB", "9223372036854775808kB", "2097152MB", "2049GB", "3TB", "44", "44gb", "44 GB", "1.5GB", "-1GB", "", "GB", "44GiB"} {
		if got, err := parseGraphBuildMemory(raw); err == nil || !strings.Contains(err.Error(), "\""+raw+"\"") {
			t.Errorf("parseGraphBuildMemory(%q) = %d, %v, want a refusal naming %q", raw, got, err, raw)
		}
	}
}

// TestGraphBuildMemoryAboveFortyFourGiBIsRefusedWhileBuildsHaveWorkers: with 2 or 4 build workers,
// a build memory up to 44 GiB is taken and one byte more is refused, naming what a probe measured
// on the production tier: 47 GiB allocated at 2 and 4 workers and 47.25 GiB refused. With no workers
// a build takes no shared-memory segment, so 44 GiB and one byte, and PostgreSQL's own largest
// maintenance_work_mem, are taken, and one kB more than that is refused. A memory that is not
// positive is refused at any worker count.
func TestGraphBuildMemoryAboveFortyFourGiBIsRefusedWhileBuildsHaveWorkers(t *testing.T) {
	t.Parallel()
	for _, workers := range []int{2, 4} {
		for _, bytes := range []int64{47244640256, 1 << 30} {
			if err := validateGraphBuildMemory(bytes, workers); err != nil {
				t.Errorf("validateGraphBuildMemory(%d, %d workers) = %v, want nil", bytes, workers, err)
			}
		}
		err := validateGraphBuildMemory(47244640257, workers)
		if err == nil {
			t.Fatalf("validateGraphBuildMemory(44 GiB + 1 byte, %d workers) = nil, want a refusal", workers)
		}
		for _, phrase := range []string{"47 GiB", "47.25 GiB", "44 GiB"} {
			if !strings.Contains(err.Error(), phrase) {
				t.Errorf("the refusal %q does not name %s", err, phrase)
			}
		}
	}
	for _, bytes := range []int64{47244640257, 2147483647 << 10} {
		if err := validateGraphBuildMemory(bytes, 0); err != nil {
			t.Errorf("validateGraphBuildMemory(%d, no workers) = %v, want nil: a build with no workers takes no shared-memory segment", bytes, err)
		}
	}
	if err := validateGraphBuildMemory(2147483648<<10, 0); err == nil || !strings.Contains(err.Error(), "2147483647kB") {
		t.Errorf("validateGraphBuildMemory(2147483648kB, no workers) = %v, want a refusal naming PostgreSQL's largest, 2147483647kB", err)
	}
	for _, workers := range []int{0, 2} {
		if err := validateGraphBuildMemory(0, workers); err == nil {
			t.Errorf("validateGraphBuildMemory(0, %d workers) = nil, want a refusal", workers)
		}
	}
}
