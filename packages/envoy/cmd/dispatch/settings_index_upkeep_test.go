package main

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// hooks is overrides with DISPATCH_TEST_HOOKS=1 beside them.
func hooks(overrides map[string]string) map[string]string {
	with := map[string]string{"DISPATCH_TEST_HOOKS": "1"}
	for name, value := range overrides {
		with[name] = value
	}
	return with
}

// durationCases holds a duration setting of the index upkeep to its reader: unset is want, each
// of taken is read into the field read answers, and each of refused refuses the boot naming the
// setting. needsHooks is a test hook's, refused without DISPATCH_TEST_HOOKS=1.
func durationCases(t *testing.T, name string, needsHooks bool, unset time.Duration, read func(bootConfig) time.Duration, taken []string, refused []string) {
	t.Helper()
	with := func(value string) map[string]string {
		overrides := map[string]string{name: value}
		if needsHooks {
			return hooks(overrides)
		}
		return overrides
	}
	if got := read(resolveWith(t, with(""))); got != unset {
		t.Errorf("%s unset: %s, want %s", name, got, unset)
	}
	for _, value := range taken {
		want, err := time.ParseDuration(value)
		if err != nil {
			t.Fatal(err)
		}
		if got := read(resolveWith(t, with(" "+value+" "))); got != want {
			t.Errorf("%s=%s: %s, want %s", name, value, got, want)
		}
	}
	for _, value := range refused {
		refusedWith(t, with(value), name)
	}
	if needsHooks && len(taken) > 0 {
		refusedWith(t, map[string]string{name: taken[0]}, "DISPATCH_TEST_HOOKS=1 required")
	}
}

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	// The tables reach indexupkeep.Config.Tables as namedtables.Parse reads them; unset names none,
	// and an entry Parse refuses refuses the boot naming the setting.
	"DISPATCH_INDEX_UPKEEP_TABLES": func(t *testing.T) {
		want, err := namedtables.Parse("public.meaning_vectors_p_*,public.embeddings")
		if err != nil {
			t.Fatal(err)
		}
		got := resolveWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_TABLES": " public.meaning_vectors_p_*, public.embeddings "}).IndexUpkeep.Tables
		if !slices.Equal(got, want) {
			t.Errorf("tables = %+v, want %+v", got, want)
		}
		if got := resolveWith(t, nil).IndexUpkeep.Tables; got != nil {
			t.Errorf("unset: tables = %+v, want none", got)
		}
		for _, value := range []string{"embeddings", "public.*", "public.a*b", "public.t,,public.u"} {
			refusedWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_TABLES": value}, "DISPATCH_INDEX_UPKEEP_TABLES")
		}
	},
	// Each unset default below is written out as a literal, not read from its indexupkeep constant,
	// so a change to a constant fails here.
	"DISPATCH_INDEX_UPKEEP_CPU_BAR": func(t *testing.T) {
		if got := resolveWith(t, nil).IndexUpkeep.CPUBar; got != 0.6 {
			t.Errorf("unset: bar = %v, want 0.6", got)
		}
		for raw, want := range map[string]float64{"0.25": 0.25, " 1 ": 1, "0.001": 0.001} {
			if got := resolveWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_CPU_BAR": raw}).IndexUpkeep.CPUBar; got != want {
				t.Errorf("DISPATCH_INDEX_UPKEEP_CPU_BAR=%q: bar = %v, want %v", raw, got, want)
			}
		}
		for _, raw := range []string{"0", "-0.1", "1.01", "60%", "NaN", "Inf", "high"} {
			refusedWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_CPU_BAR": raw}, "DISPATCH_INDEX_UPKEEP_CPU_BAR")
		}
	},
	"DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": func(t *testing.T) {
		if got := resolveWith(t, nil).IndexUpkeep.BuildWorkers; got != 4 {
			t.Errorf("unset: workers = %d, want 4", got)
		}
		for raw, want := range map[string]int{"0": 0, "2": 2, " 3 ": 3, "4": 4} {
			if got := resolveWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": raw}).IndexUpkeep.BuildWorkers; got != want {
				t.Errorf("DISPATCH_INDEX_UPKEEP_BUILD_WORKERS=%q: workers = %d, want %d", raw, got, want)
			}
		}
		for _, raw := range []string{"1", "5", "-1", "2.5", "four"} {
			refusedWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": raw}, "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS")
		}
	},
	// 44 GiB, written 44GB or 46137344kB, is taken at the default 4 workers; 46137345kB, one kB,
	// the setting's smallest step, past it, is refused naming the setting while builds have workers;
	// with 0 workers 60GB is taken, since such a build takes no shared-memory segment.
	"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": func(t *testing.T) {
		unset := resolveWith(t, nil).IndexUpkeep
		if unset.BuildMemory != "44GB" || unset.BuildMemoryBytes != 44<<30 {
			t.Errorf("unset: memory = %q (%d bytes), want 44GB (44 GiB)", unset.BuildMemory, unset.BuildMemoryBytes)
		}
		for _, raw := range []string{"44GB", "46137344kB"} {
			got := resolveWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": " " + raw + " "}).IndexUpkeep
			if got.BuildMemory != raw || got.BuildMemoryBytes != 44<<30 {
				t.Errorf("DISPATCH_INDEX_UPKEEP_BUILD_MEMORY=%s: memory = %q (%d bytes), want %s (44 GiB)", raw, got.BuildMemory, got.BuildMemoryBytes, raw)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "46137345kB"}, "DISPATCH_INDEX_UPKEEP_BUILD_MEMORY")
		refusedWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "46137345kB", "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "2"}, "47.25 GiB")
		serial := resolveWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "60GB", "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "0"}).IndexUpkeep
		if serial.BuildMemory != "60GB" || serial.BuildMemoryBytes != 60<<30 || serial.BuildWorkers != 0 {
			t.Errorf("60GB with 0 workers: %+v, want 60GB taken with no workers", serial)
		}
		for _, raw := range []string{"44", "44 GB", "44GiB", "1.5GB", "0kB", "3TB"} {
			refusedWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": raw, "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "0"}, "DISPATCH_INDEX_UPKEEP_BUILD_MEMORY")
		}
	},
	"DISPATCH_INDEX_UPKEEP_DISK_FACTOR": func(t *testing.T) {
		if got := resolveWith(t, nil).IndexUpkeep.DiskFactor; got != 2.0 {
			t.Errorf("unset: disk factor = %v, want 2.0", got)
		}
		for raw, want := range map[string]float64{"1.5": 1.5, " 3 ": 3, "1.01": 1.01} {
			if got := resolveWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_DISK_FACTOR": raw}).IndexUpkeep.DiskFactor; got != want {
				t.Errorf("DISPATCH_INDEX_UPKEEP_DISK_FACTOR=%q: disk factor = %v, want %v", raw, got, want)
			}
		}
		for _, raw := range []string{"1", "0.9", "0", "-2", "Inf", "NaN", "twice"} {
			refusedWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_DISK_FACTOR": raw}, "DISPATCH_INDEX_UPKEEP_DISK_FACTOR")
		}
	},
	"DISPATCH_INDEX_UPKEEP_RESTART_WINDOW": func(t *testing.T) {
		durationCases(t, "DISPATCH_INDEX_UPKEEP_RESTART_WINDOW", false, 3*time.Hour,
			func(boot bootConfig) time.Duration { return boot.IndexUpkeep.RestartWindow },
			[]string{"90m", "1s", "48h"}, []string{"0s", "-1h", "3", "soon"})
	},
	"DISPATCH_INDEX_UPKEEP_CYCLE_DEADLINE": func(t *testing.T) {
		durationCases(t, "DISPATCH_INDEX_UPKEEP_CYCLE_DEADLINE", false, 20*time.Hour,
			func(boot bootConfig) time.Duration { return boot.IndexUpkeep.CycleDeadline },
			[]string{"1s", "13h20m", "72h"}, []string{"0s", "-20h", "20", "a day"})
	},
	"DISPATCH_DATABASE_GAUGE_FAILING_AGE": func(t *testing.T) {
		durationCases(t, "DISPATCH_DATABASE_GAUGE_FAILING_AGE", false, time.Hour,
			func(boot bootConfig) time.Duration { return boot.IndexUpkeep.FailingAge },
			[]string{"1s", "30m", "6h"}, []string{"0s", "-1h", "60", "never"})
	},
	// The fixed gauge reads its file at each pass, under the test hooks alone; DatabaseGaugeConfig
	// names it as the upkeep's record keeps it. A deployment's gauge beside it is
	// TestADeploymentGaugeBesideTheFixedGaugeIsRefused's.
	"DISPATCH_TEST_DATABASE_GAUGE_FILE": func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "gauge.json")
		boot := resolveWith(t, hooks(map[string]string{"DISPATCH_TEST_DATABASE_GAUGE_FILE": " " + path + " "}))
		if fixed, ok := boot.DatabaseGauge.(dbgauge.Fixed); !ok || fixed.Path != path || boot.DatabaseGaugeConfig != "fixed:"+path {
			t.Errorf("gauge = %#v (%q), want dbgauge.Fixed{%s} named fixed:%s", boot.DatabaseGauge, boot.DatabaseGaugeConfig, path, path)
		}
		if boot := resolveWith(t, hooks(nil)); boot.DatabaseGauge != nil || boot.DatabaseGaugeConfig != "" {
			t.Errorf("unset: gauge = %#v (%q), want none", boot.DatabaseGauge, boot.DatabaseGaugeConfig)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DATABASE_GAUGE_FILE": path}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_INDEX_UPKEEP_INTERVAL": func(t *testing.T) {
		durationCases(t, "DISPATCH_TEST_INDEX_UPKEEP_INTERVAL", true, 0,
			func(boot bootConfig) time.Duration { return boot.IndexUpkeep.Interval },
			[]string{"100ms", "1s", "1m"}, []string{"0s", "-1s", "1m1ns", "fast"})
	},
	"DISPATCH_TEST_INDEX_UPKEEP_REBUILD_WAIT": func(t *testing.T) {
		durationCases(t, "DISPATCH_TEST_INDEX_UPKEEP_REBUILD_WAIT", true, 0,
			func(boot bootConfig) time.Duration { return boot.IndexUpkeep.RebuildWait },
			[]string{"1ms", "1s", "1h"}, []string{"0s", "999us", "1h1ns", "-1s"})
	},
	"DISPATCH_TEST_INDEX_UPKEEP_OPTION_WAIT": func(t *testing.T) {
		durationCases(t, "DISPATCH_TEST_INDEX_UPKEEP_OPTION_WAIT", true, 0,
			func(boot bootConfig) time.Duration { return boot.IndexUpkeep.OptionWait },
			[]string{"1ms", "200ms", "30s"}, []string{"0s", "999us", "30s1ns", "-1s"})
	},
	"DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT": func(t *testing.T) {
		if got := resolveWith(t, hooks(nil)).IndexUpkeep.NearLimit; got != 0 {
			t.Errorf("unset: near limit = %d, want 0, the server's own", got)
		}
		for raw, want := range map[string]int64{"1": 1, " 12000 ": 12000, "9223372036854775807": 9223372036854775807} {
			if got := resolveWith(t, hooks(map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT": raw})).IndexUpkeep.NearLimit; got != want {
				t.Errorf("DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT=%q: %d, want %d", raw, got, want)
			}
		}
		for _, raw := range []string{"0", "-1", "+1", "1.5", "9223372036854775808"} {
			refusedWith(t, hooks(map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT": raw}), "DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT": "12000"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_INDEX_UPKEEP_RETIRED": func(t *testing.T) {
		got := resolveWith(t, hooks(map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_RETIRED": " public.a_all, public.b_cosine "})).IndexUpkeep.ExtraRetired
		if !slices.Equal(got, []string{"public.a_all", "public.b_cosine"}) {
			t.Errorf("retired = %q, want public.a_all and public.b_cosine", got)
		}
		if got := resolveWith(t, hooks(nil)).IndexUpkeep.ExtraRetired; got != nil {
			t.Errorf("unset: retired = %q, want none", got)
		}
		for _, raw := range []string{"a_all", "public.", ".a_all", "public.a,,public.b", "public.a*"} {
			refusedWith(t, hooks(map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_RETIRED": raw}), "DISPATCH_TEST_INDEX_UPKEEP_RETIRED")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_RETIRED": "public.a_all"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES": func(t *testing.T) {
		if resolveWith(t, hooks(nil)).IndexUpkeep.NoPasses {
			t.Error("unset: no passes = true, want false")
		}
		if !resolveWith(t, hooks(map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES": " 1 "})).IndexUpkeep.NoPasses {
			t.Error("DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES=1: no passes = false, want true")
		}
		for _, raw := range []string{"0", "true", "yes"} {
			refusedWith(t, hooks(map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES": raw}), "DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
})

// TestADeploymentGaugeBesideTheFixedGaugeIsRefused: a test process's fixed gauge stands in for
// Cloud SQL's, so a boot given both refuses, naming both settings, rather than read one and
// silently drop the other; the deployment's gauge alone is the Cloud SQL gauge of that instance,
// named as the record keeps it.
func TestADeploymentGaugeBesideTheFixedGaugeIsRefused(t *testing.T) {
	t.Parallel()
	const name = "example-project:us-central1:example-instance"
	path := filepath.Join(t.TempDir(), "gauge.json")
	both := hooks(map[string]string{"DISPATCH_DATABASE_GAUGE": name, "DISPATCH_TEST_DATABASE_GAUGE_FILE": path})
	refusedWith(t, both, "DISPATCH_DATABASE_GAUGE")
	refusedWith(t, both, "DISPATCH_TEST_DATABASE_GAUGE_FILE")
	boot := resolveWith(t, hooks(map[string]string{"DISPATCH_DATABASE_GAUGE": name}))
	gauge, ok := boot.DatabaseGauge.(dbgauge.CloudSQL)
	if !ok || gauge.Project != "example-project" || gauge.Region != "us-central1" || gauge.Instance != "example-instance" || boot.DatabaseGaugeConfig != "cloudsql:"+name {
		t.Errorf("DISPATCH_DATABASE_GAUGE alone: gauge = %#v (%q), want the Cloud SQL gauge of %s named cloudsql:%s", boot.DatabaseGauge, boot.DatabaseGaugeConfig, name, name)
	}
}

// TestTheIndexUpkeepJudgesFreezingAtTheFreezesThreshold: the freezing guard's age is the freeze's
// own, so DISPATCH_TEST_HNSW_FREEZE_THRESHOLD moves both; unset, both are the server's
// autovacuum_freeze_max_age less the freeze's margin (zero here).
func TestTheIndexUpkeepJudgesFreezingAtTheFreezesThreshold(t *testing.T) {
	t.Parallel()
	if got := resolveWith(t, hooks(map[string]string{"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": "10000"})).IndexUpkeep.FreezeThreshold; got != 10000 {
		t.Errorf("freezing guard's threshold = %d, want the freeze's 10000", got)
	}
	if got := resolveWith(t, hooks(nil)).IndexUpkeep.FreezeThreshold; got != 0 {
		t.Errorf("unset: freezing guard's threshold = %d, want 0, the server's own", got)
	}
}

// TestTheIndexUpkeepTakesEveryConfigurationTheBootTakes: startIndexUpkeep ends the process where
// indexupkeep.New refuses the configuration resolveBootConfig took, after the boot has migrated and
// started its other loops, so New must take every configuration the boot takes. Each row is one
// the settings take, at the edges of what each takes: tables named by prefix, with a dot or a space
// in the name, the build memory at the 44 GiB ceiling in both spellings and at every worker count,
// past it with no workers, at a kB and at PostgreSQL's largest, and the bar and disk factor at
// their bounds. The control is the one value past the ceiling: the boot refuses 46137345kB at 4
// workers, and New refuses the configuration that value would make too, so the two refuse at the
// same edge.
func TestTheIndexUpkeepTakesEveryConfigurationTheBootTakes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, overrides := range []map[string]string{
		nil,
		{"DISPATCH_INDEX_UPKEEP_TABLES": " public.meaning_vectors_p_*, public.embeddings "},
		{"DISPATCH_INDEX_UPKEEP_TABLES": "public.a.b,public. spaced,other.c*"},
		{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "44GB"},
		{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "46137344kB", "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "2"},
		{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "46137344kB", "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "3"},
		{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "60GB", "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "0"},
		{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "2147483647kB", "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "0"},
		{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "1kB"},
		{"DISPATCH_INDEX_UPKEEP_CPU_BAR": "1", "DISPATCH_INDEX_UPKEEP_DISK_FACTOR": "1.0001"},
		{"DISPATCH_INDEX_UPKEEP_CPU_BAR": "0.001", "DISPATCH_INDEX_UPKEEP_DISK_FACTOR": "1e6"},
		hooks(map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_RETIRED": "public.a_all", "DISPATCH_TEST_INDEX_UPKEEP_INTERVAL": "1ms",
			"DISPATCH_TEST_INDEX_UPKEEP_REBUILD_WAIT": "1ms", "DISPATCH_TEST_INDEX_UPKEEP_OPTION_WAIT": "30s",
			"DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT": "1", "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": "1"}),
	} {
		boot := resolveWith(t, overrides)
		if _, err := indexupkeep.New(indexupkeep.Options{Store: database, Gauge: boot.DatabaseGauge,
			GaugeConfig: boot.DatabaseGaugeConfig, Config: boot.IndexUpkeep}); err != nil {
			t.Errorf("the boot took %v as %+v, and indexupkeep.New refuses it: %v", overrides, boot.IndexUpkeep, err)
		}
	}
	const past = "46137345kB"
	refusedWith(t, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": past}, "DISPATCH_INDEX_UPKEEP_BUILD_MEMORY")
	config := resolveWith(t, nil).IndexUpkeep
	config.BuildMemory, config.BuildMemoryBytes = past, 0
	if _, err := indexupkeep.New(indexupkeep.Options{Store: database, Config: config}); err == nil {
		t.Errorf("indexupkeep.New takes the build memory %s at %d workers, which the boot refuses", past, config.BuildWorkers)
	}
}
