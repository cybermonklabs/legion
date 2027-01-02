//go:build twobuild && testhooks

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// ztShipped is this tree's server as it ships, built without the tag testhooks.
func ztShipped(t *testing.T) twoBuildExecutable {
	t.Helper()
	shipped := unstampedTwoBuildExecutable(t, "as it ships")
	shipped.path = cmdtest.Build(t, "envoy-dispatch")
	return shipped
}

func ztStartShipped(t *testing.T, b *twoBuilds) *dispatchProcess {
	t.Helper()
	options := b.options(map[string]string{"DISPATCH_MIGRATE_STEP": "on"})
	options.WebDist, options.ListedSettingsOnly = lanePage(t), true
	shipped := ztShipped(t)
	p := shipped.start(t, b.databaseURL(t), options)
	p.waitHealthy(t)
	hooks, read := listsSetting(t, shipped.path, "DISPATCH_TEST_LEASE_INTERVAL")
	t.Logf("SHIPPED the server of %s runs; its settings could be read: %t; it takes the settings of a test build: %t", shipped.path, read, hooks)
	if hooks || !read {
		t.Error("this server is not shown to be built without the tag testhooks")
	}
	return p
}

func ztOpenRows(t *testing.T, b *twoBuilds) []string {
	t.Helper()
	return ztOne[[]string](t, b, `select coalesce(array_agg(table_name order by table_name), '{}') from key_fills where done_at is null`)
}

// TestZZTesterARestoreOpensEveryRowOfTheKeyFill: a restore brings each row of key_fills back as open, after the tables
// went. This tree's server then runs the key fill, and an earlier build comes back beside it.
func TestZZTesterARestoreOpensEveryRowOfTheKeyFill(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := ztPair(t, earlier)
		writer := b.startPrevious(t, nil)
		project := uniqueProjectKey(t, "RS")
		writer.createProject(t, project, "Restored")
		_, document := createDocument(t, writer, project, "Restored", "# Restored\n\nEdit 0.\n")
		ztSeed(t, b, project, document)
		stop(t, writer)
		step := b.executable
		if strings.Contains(t.Name(), "/previous-release") {
			step = ztShipped(t)
			t.Logf("the migrate step is the one of the server as it ships: %s", step.path)
		}
		finishLaneMigrate(t, startLaneMigrate(t, step, b.databaseURL(t), lanePage(t), nil), 0)
		if stand := ztStanding(t, b); stand != 0 {
			t.Fatalf("%d tables stand after the change", stand)
		}
		lease := map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
		for _, state := range []struct {
			name, reset string
			shipped     bool
		}{
			{"every row open, its start kept", `update key_fills set next_block = 0, stale = 0, done_at = null`, false},
			{"every row open, none begun", `update key_fills set next_block = 0, stale = 0, done_at = null, started_at = null`, false},
			{"every row open, its start kept, the server as it ships", `update key_fills set next_block = 0, stale = 0, done_at = null`, true},
		} {
			t.Run(state.name, func(t *testing.T) {
				ztExec(t, b, state.reset)
				ztExec(t, b, `update key_fill_control set paused = false, stopped_because = null, rest_until = null, duty = 1, wal_bytes_per_second = 1099511627776`)
				ztBegun(t, b)
				t.Logf("RESTORED %d rows are open; the marks: %s", len(ztOpenRows(t, b)), ztRow(t, b))
				var head *dispatchProcess
				limit := 2 * time.Minute
				if state.shipped {
					head, limit = ztStartShipped(t, b), 6*time.Minute
				} else {
					head = b.startCurrent(t, lease)
				}
				var done bool
				var err error
				began := time.Now()
				for !done && err == nil && time.Since(began) < limit {
					time.Sleep(500 * time.Millisecond)
					done, err = b.database.KeyFillsDone(t.Context())
				}
				open, stopped := ztOpenRows(t, b), ztOne[string](t, b, `select coalesce(stopped_because, '') from key_fill_control`)
				t.Logf("HEAD after %s: the fill counts as done: %t (%v); open: %q; stop: %q; the marks: %s; the head walked %d steps", time.Since(began).Round(time.Millisecond), done, err, open, stopped, ztRow(t, b), len(ztStepsWalked(head)))
				if !done || slices.Contains(open, ztMarks) || stopped != "" {
					t.Errorf("after a restore the head leaves %q open, done %t, stop %q; its lines: %q", open, done, stopped, ztFillLines(head, true))
				}
				older := b.startPrevious(t, lease)
				time.Sleep(15 * time.Second)
				older.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
				stop(t, head)
				time.Sleep(15 * time.Second)
				older.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
				stopped = ztOne[string](t, b, `select coalesce(stopped_because, '') from key_fill_control`)
				t.Logf("BACK with the earlier build beside the head and then alone: open %q, stop %q, the marks: %s", ztOpenRows(t, b), stopped, ztRow(t, b))
				if stopped != "" || slices.Contains(ztOpenRows(t, b), ztMarks) {
					t.Errorf("the earlier build's fill: stop %q; lines %q", stopped, ztFillLines(older, true))
				}
				stop(t, older)
				ztCleanLog(t, "current build", head)
			})
		}
		t.Run("observed: the earlier build comes first after the restore", func(t *testing.T) {
			ztExec(t, b, `update key_fills set next_block = 0, stale = 0, done_at = null where table_name = $1`, ztMarks)
			ztExec(t, b, `update key_fill_control set paused = false, stopped_because = null, rest_until = null`)
			older := ztStartFilling(t, b)
			time.Sleep(15 * time.Second)
			t.Logf("OBSERVED the earlier build alone: stop %q, the marks: %s", ztOne[string](t, b, `select coalesce(stopped_because, '') from key_fill_control`), ztRow(t, b))
			stop(t, older)
			head := b.startCurrent(t, lease)
			time.Sleep(15 * time.Second)
			t.Logf("OBSERVED the head after it: stop %q, paused %t, the marks: %s", ztOne[string](t, b, `select coalesce(stopped_because, '') from key_fill_control`), ztOne[bool](t, b, `select paused from key_fill_control`), ztRow(t, b))
			ztExec(t, b, `update key_fill_control set paused = false, stopped_because = null`)
			stop(t, head)
			head = b.startCurrent(t, lease)
			time.Sleep(10 * time.Second)
			done, err := b.database.KeyFillsDone(t.Context())
			t.Logf("OBSERVED the head once the stop is cleared: done %t (%v), open %q, the marks: %s", done, err, ztOpenRows(t, b), ztRow(t, b))
			stop(t, head)
		})
	})
	t.Run("fails on purpose so that Bazel prints the log", func(t *testing.T) { t.Error("not a finding") })
}
