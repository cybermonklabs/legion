//go:build twobuild && testhooks

package main

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ztMarks = "project_role_holder_marks"

var ztWalked = regexp.MustCompile(`"message":"dispatch: key fill".*"step":"([a-z_0-9]+)".*"done":true`)

func ztStepsWalked(p *dispatchProcess) []string {
	var steps []string
	for _, match := range ztWalked.FindAllStringSubmatch(p.Output.String(), -1) {
		steps = append(steps, match[1])
	}
	slices.Sort(steps)
	return slices.Compact(steps)
}

func ztExec(t *testing.T, b *twoBuilds, sql string, args ...any) {
	t.Helper()
	if _, err := b.database.Pool.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// ztRetired names the steps whose tables the servers of both builds delete in the background, which also ends their rows.
// To open such a row again would stop any fill, with this change and without it.
const ztRetired = `(table_name in ('embedding_issue_sources', 'search_coverage_issues') and to_regclass('public.' || table_name) is null)`

// ztOpenSteps puts steps of the key fill back to the state in which none of them has begun.
func ztOpenSteps(t *testing.T, b *twoBuilds, steps []string) {
	t.Helper()
	ztExec(t, b, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0 where table_name = any($1) and not `+ztRetired, steps)
}

// ztBegun gives the fill a step that began: the harness pauses the fill of an earlier build where none has.
func ztBegun(t *testing.T, b *twoBuilds) {
	t.Helper()
	ztExec(t, b, `update key_fills set started_at = now() - interval '1 hour' where table_name = 'agent_sessions'`)
}

func ztStartFilling(t *testing.T, b *twoBuilds) *dispatchProcess {
	t.Helper()
	ztBegun(t, b)
	return b.startPrevious(t, nil)
}

func ztFillLines(p *dispatchProcess, all bool) []string {
	var lines []string
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if ztNamesMissing(line) || all && strings.Contains(line, "key fill") && !ztWalked.MatchString(line) {
			lines = append(lines, line[:min(len(line), 500)])
		}
	}
	return lines
}

// ztFillEnds has an earlier build run the key fill, and waits until each of the steps has ended, the fill has stopped, or
// its server has named a missing relation.
func ztFillEnds(t *testing.T, b *twoBuilds, what string, steps []string, p *dispatchProcess) (left []string, stopped string, missing []string) {
	t.Helper()
	began := time.Now()
	for {
		left = ztOne[[]string](t, b, `select array(select table_name from key_fills where done_at is null and table_name = any($1) order by table_name)`, steps)
		stopped = ztOne[string](t, b, `select coalesce(stopped_because, '') from key_fill_control`)
		missing = ztFillLines(p, false)
		if len(left) == 0 || stopped != "" || len(missing) != 0 || time.Since(began) > 3*time.Minute {
			t.Logf("%s: after %s the steps left are %q, the stop is %q, and %d lines name a missing relation", what, time.Since(began).Round(time.Millisecond), left, stopped, len(missing))
			return left, stopped, missing
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func ztFillPasses(t *testing.T, b *twoBuilds, what string, steps []string, p *dispatchProcess) {
	t.Helper()
	left, stopped, missing := ztFillEnds(t, b, what, steps, p)
	if len(left) != 0 || stopped != "" || len(missing) != 0 {
		t.Errorf("%s: the key fill of the earlier build left %q, stopped with %q and logged %q; all its lines: %q", what, left, stopped, missing, ztFillLines(p, true))
	}
}

func ztRow(t *testing.T, b *twoBuilds) string {
	t.Helper()
	return ztOne[string](t, b, `select format('started %s, done %s, next block %s', started_at is not null, done_at is not null, next_block) from key_fills where table_name = $1`, ztMarks)
}

// TestZZTesterKeyFillOfAnEarlierBuildAfterTheDrop: an earlier build runs its own key fill, whose steps hold a table that
// went. Each state that its row can have before the change is tried. The last run is the control: the step is open, as it is where
// the change writes no row.
func TestZZTesterKeyFillOfAnEarlierBuildAfterTheDrop(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := ztPair(t, earlier)
		stop(t, b.startPrevious(t, nil))
		ztOthers(t, b)
		set, err := store.EmbeddedMigrations()
		if err != nil {
			t.Fatal(err)
		}
		var marksRow string
		for _, migration := range set {
			if migration.Version == ztChange[0] {
				marksRow = migration.SQL
			}
		}
		if !strings.Contains(marksRow, "insert into public.key_fills") {
			t.Fatalf("migration %d does not write key_fills", ztChange[0])
		}

		ztExec(t, b, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0 where table_name not in ('answer_agreements', 'agreements', 'decision_keeps') and not `+ztRetired)
		ztExec(t, b, `update key_fill_control set paused = false, duty = 1, wal_bytes_per_second = 1099511627776`)
		first := ztStartFilling(t, b)
		project := uniqueProjectKey(t, "KF")
		first.createProject(t, project, "Filled")
		_, document := createDocument(t, first, project, "Filled", "# Filled\n\nEdit 0.\n")
		ztSeed(t, b, project, document)
		var steps []string
		for quiet := time.Now(); time.Since(quiet) < 25*time.Second; time.Sleep(200 * time.Millisecond) {
			if now := ztStepsWalked(first); len(now) != len(steps) {
				steps, quiet = now, time.Now()
			}
		}
		if !slices.Contains(steps, ztMarks) && strings.Contains(first.Output.String(), "zz_row_security_stamp_direct of comments") {
			t.Skipf("before the change, the fill of commit %s stops itself after %q on a trigger of main's direct posts: %q", earlier.commit, steps, ztFillLines(first, true))
		}
		if !slices.Contains(steps, ztMarks) {
			t.Fatalf("the earlier build's own fill walked %q and not %s; its lines: %q", steps, ztMarks, ztFillLines(first, true))
		}
		t.Logf("commit %s walks %d steps before the change, %s among them", earlier.commit, len(steps), ztMarks)
		stop(t, first)
		ztExec(t, b, `update key_fills set started_at = now(), done_at = now() where done_at is null`)
		alone := []string{ztMarks}

		t.Run("the fill runs while the tables go", func(t *testing.T) {
			ztOpenSteps(t, b, alone)
			older, err := pgx.Connect(testwait.Context(t), b.databaseURL(t))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = older.Close(testwait.Context(t)) }()
			if _, err := older.Exec(testwait.Context(t), `begin; select pg_current_xact_id()`); err != nil {
				t.Fatal(err)
			}
			running := ztStartFilling(t, b)
			testwait.Eventually(t, "the fill to begin the step", func() bool {
				return ztOne[bool](t, b, `select started_at is not null and done_at is null from key_fills where table_name = $1`, ztMarks)
			})
			finishLaneMigrate(t, startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil), 0)
			if stand := ztStanding(t, b); stand != 0 {
				t.Fatalf("%d tables stand after the change", stand)
			}
			t.Logf("the tables went while the step had begun; its row: %s", ztRow(t, b))
			if _, err := older.Exec(testwait.Context(t), `rollback`); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Second)
			running.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
			t.Logf("20 s later its row: %s; the lines of the fill: %q", ztRow(t, b), ztFillLines(running, true))
			if stopped := ztOne[string](t, b, `select coalesce(stopped_because, '') from key_fill_control`); stopped != "" {
				t.Errorf("the key fill stopped for good: %s", stopped)
			}
			stop(t, running)
			again := ztStartFilling(t, b)
			ztFillPasses(t, b, "the next start", steps, again)
			stop(t, again)
		})

		for _, state := range []struct{ name, before string }{
			{"none begun, as in production", `update key_fills set started_at = null, done_at = null, next_block = 0 where table_name = $1`},
			{"begun and interrupted", `update key_fills set started_at = now() - interval '1 day', done_at = null, next_block = 3 where table_name = $1`},
			{"no row", `delete from key_fills where table_name = $1`},
			{"ended before the change", `update key_fills set started_at = now() - interval '2 days', done_at = now() - interval '1 day' where table_name = $1`},
		} {
			t.Run(state.name, func(t *testing.T) {
				ztOpenSteps(t, b, steps)
				ztExec(t, b, state.before, ztMarks)
				ztExec(t, b, marksRow)
				t.Logf("its row after the migration: %s", ztRow(t, b))
				run := ztStartFilling(t, b)
				ztFillPasses(t, b, state.name, steps, run)
				want := len(steps) - 1 - ztOne[int](t, b, `select count(*) from key_fills where table_name = any($1) and `+ztRetired, steps)
				if walked := ztStepsWalked(run); len(walked) != want || slices.Contains(walked, ztMarks) {
					t.Errorf("the fill walked %d steps, want the %d others: %q", len(walked), want, walked)
				}
				stop(t, run)
			})
		}

		t.Run("observed: done_at alone", func(t *testing.T) {
			ztOpenSteps(t, b, steps)
			ztExec(t, b, `update key_fills set started_at = null, done_at = now() where table_name = $1`, ztMarks)
			run := ztStartFilling(t, b)
			left, stopped, _ := ztFillEnds(t, b, "done_at alone", steps, run)
			t.Logf("with done_at alone: left %q, stop %q, its row %s, lines %q", left, stopped, ztRow(t, b), ztFillLines(run, true))
			stop(t, run)
		})

		t.Run("control: without the row that the change writes", func(t *testing.T) {
			ztExec(t, b, `update key_fill_control set paused = false, stopped_because = null`)
			ztOpenSteps(t, b, steps)
			run := ztStartFilling(t, b)
			left, stopped, _ := ztFillEnds(t, b, "control", steps, run)
			if !strings.Contains(stopped, ztMarks) || !slices.Contains(left, ztMarks) {
				t.Errorf("the control did not stop on %s: stop %q, left %q, lines %q", ztMarks, stopped, left, ztFillLines(run, true))
			}
			t.Logf("the control's stop: %q; its lines: %q", stopped, ztFillLines(run, true))
			stop(t, run)
		})
	})
	t.Run("fails on purpose so that Bazel prints the log", func(t *testing.T) { t.Error("not a finding") })
}
