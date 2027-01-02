//go:build twobuild && testhooks

package main

import (
	"net/http"
	"slices"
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

// ztRestore is what the documented data-only restore runs as the tables' owner, then the migrate step of the build that starts.
func ztRestore(t *testing.T, b *twoBuilds, step twoBuildExecutable, more string) {
	t.Helper()
	ztExec(t, b, `update search_text_versions set subject_project = subject_project where kind = 'message'`)
	ztExec(t, b, `update key_fills set next_block = 0, stale = 0, done_at = null`+more)
	ztExec(t, b, `update key_fill_control set paused = false, stopped_because = null, rest_until = null, duty = 1, wal_bytes_per_second = 1099511627776`)
	if !ztOne[bool](t, b, ztUpkeepStands) {
		ztExec(t, b, `update key_fills set started_at = now(), done_at = now() where table_name in ('embedding_issue_sources', 'search_coverage_issues')`)
		t.Log("WAY OUT embedding_issue_sources is gone as in production, so its row and that of search_coverage_issues were ended after the reset")
	}
	t.Logf("RESTORED %d rows are open; embedding_issue_sources stands: %t; the marks: %s", len(ztOpenRows(t, b)), ztOne[bool](t, b, ztUpkeepStands), ztRow(t, b))
	finishLaneMigrate(t, startLaneMigrate(t, step, b.databaseURL(t), lanePage(t), nil), 0)
}

func ztFillCounts(t *testing.T, b *twoBuilds, limit time.Duration) (done bool, open []string, stopped string, took time.Duration) {
	t.Helper()
	began := time.Now()
	for !done && stopped == "" && time.Since(began) < limit {
		time.Sleep(500 * time.Millisecond)
		var err error
		if done, err = b.database.KeyFillsDone(t.Context()); err != nil {
			t.Fatal(err)
		}
		stopped = ztOne[string](t, b, `select coalesce(stopped_because, '') from key_fill_control`)
	}
	return done, ztOpenRows(t, b), stopped, time.Since(began).Round(time.Millisecond)
}

const ztUpkeepStands = `select to_regclass('public.embedding_issue_sources') is not null`

// TestZZTesterARestoreOpensEveryRowOfTheKeyFill: on a database that an earlier build made and this tree migrated, the
// documented restore opens each row of key_fills, after the tables went. This tree's server then runs the key fill, and an
// earlier build comes back beside it.
func TestZZTesterARestoreOpensEveryRowOfTheKeyFill(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		lease := map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
		upgraded := func(t *testing.T, step func(*twoBuilds) twoBuildExecutable) (*twoBuilds, twoBuildExecutable) {
			t.Helper()
			b := ztPair(t, earlier)
			writer := b.startPrevious(t, nil)
			project := uniqueProjectKey(t, "RS")
			writer.createProject(t, project, "Restored")
			_, document := createDocument(t, writer, project, "Restored", "# Restored\n\nEdit 0.\n")
			ztSeed(t, b, project, document)
			stop(t, writer)
			build := step(b)
			finishLaneMigrate(t, startLaneMigrate(t, build, b.databaseURL(t), lanePage(t), nil), 0)
			if stand := ztStanding(t, b); stand != 0 {
				t.Fatalf("%d tables stand after the change", stand)
			}
			return b, build
		}
		tested := func(b *twoBuilds) twoBuildExecutable { return b.executable }
		for _, state := range []struct {
			name, more string
			shipped    bool
		}{
			{"every row open, its start kept", "", false},
			{"every row open, none begun", ", started_at = null", false},
			{"the server as it ships", "", true},
		} {
			t.Run(state.name, func(t *testing.T) {
				step := tested
				if state.shipped {
					step = func(*twoBuilds) twoBuildExecutable { return ztShipped(t) }
				}
				b, build := upgraded(t, step)
				start := func() *dispatchProcess {
					if state.shipped {
						return ztStartShipped(t, b)
					}
					return b.startCurrent(t, lease)
				}
				ztRestore(t, b, build, state.more)
				ztBegun(t, b)
				head := start()
				done, open, stopped, took := ztFillCounts(t, b, 90*time.Second)
				t.Logf("HEAD after %s: the fill counts as done: %t; open: %q; stop: %q; the marks: %s; the head walked %d steps", took, done, open, stopped, ztRow(t, b), len(ztStepsWalked(head)))
				if !done || len(open) != 0 || stopped != "" {
					t.Errorf("after a restore the head leaves %q open, done %t, stop %q; its lines: %q", open, done, stopped, ztFillLines(head, true))
				}
				older := b.startPrevious(t, lease)
				time.Sleep(15 * time.Second)
				older.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
				stop(t, head)
				time.Sleep(15 * time.Second)
				older.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
				done, open, stopped, _ = ztFillCounts(t, b, 5*time.Second)
				t.Logf("BACK with the earlier build beside the head and then alone: done %t, open %q, stop %q, the marks: %s", done, open, stopped, ztRow(t, b))
				if stopped != "" || slices.Contains(open, ztMarks) {
					t.Errorf("the earlier build's fill: stop %q; lines %q", stopped, ztFillLines(older, true))
				}
				stop(t, older)
				ztCleanLog(t, "current build", head)
				if state.shipped || state.more != "" {
					return
				}

				head = start()
				for began := time.Now(); ztOne[bool](t, b, ztUpkeepStands) && time.Since(began) < time.Minute; {
					time.Sleep(500 * time.Millisecond)
				}
				stop(t, head)
				if ztOne[bool](t, b, ztUpkeepStands) {
					t.Error("embedding_issue_sources still stands after a minute, so this is not production's state")
				}
				ztRestore(t, b, build, state.more)
				ztBegun(t, b)
				head = start()
				done, open, stopped, took = ztFillCounts(t, b, 45*time.Second)
				t.Logf("SECOND RESTORE without embedding_issue_sources, two rows ended by hand, after %s: done %t, open %q, stop %q, the marks: %s", took, done, open, stopped, ztRow(t, b))
				if !done || len(open) != 0 || stopped != "" {
					t.Errorf("a restore without embedding_issue_sources leaves %q open, done %t, stop %q; its lines: %q", open, done, stopped, ztFillLines(head, true))
				}
				stop(t, head)
			})
		}
		t.Run("observed: the earlier build comes first after the restore", func(t *testing.T) {
			b, build := upgraded(t, tested)
			ztRestore(t, b, build, "")
			older := ztStartFilling(t, b)
			_, _, stopped, _ := ztFillCounts(t, b, 30*time.Second)
			t.Logf("OBSERVED the earlier build alone: stop %q, the marks: %s", stopped, ztRow(t, b))
			stop(t, older)
			ztExec(t, b, `update key_fill_control set paused = false, stopped_because = null`)
			head := b.startCurrent(t, lease)
			done, open, stopped, took := ztFillCounts(t, b, 60*time.Second)
			t.Logf("OBSERVED the head once the stop is cleared, after %s: done %t, open %q, stop %q, the marks: %s", took, done, open, stopped, ztRow(t, b))
			stop(t, head)
		})
	})
	t.Run("fails on purpose so that Bazel prints the log", func(t *testing.T) { t.Error("not a finding") })
}
