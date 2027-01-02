//go:build twobuild && testhooks

package main

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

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
		finishLaneMigrate(t, startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil), 0)
		if stand := ztStanding(t, b); stand != 0 {
			t.Fatalf("%d tables stand after the change", stand)
		}
		lease := map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
		for _, state := range []struct{ name, reset string }{
			{"every row open, its start kept", `update key_fills set next_block = 0, stale = 0, done_at = null`},
			{"every row open, none begun", `update key_fills set next_block = 0, stale = 0, done_at = null, started_at = null`},
		} {
			t.Run(state.name, func(t *testing.T) {
				ztExec(t, b, state.reset)
				ztExec(t, b, `update key_fill_control set paused = false, stopped_because = null, rest_until = null, duty = 1, wal_bytes_per_second = 1099511627776`)
				ztBegun(t, b)
				t.Logf("RESTORED %d rows are open; the marks: %s", len(ztOpenRows(t, b)), ztRow(t, b))
				head := b.startCurrent(t, lease)
				var done bool
				var err error
				began := time.Now()
				for !done && err == nil && time.Since(began) < 2*time.Minute {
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
