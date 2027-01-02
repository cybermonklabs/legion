//go:build twobuild && testhooks

package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

var cjMissing = regexp.MustCompile(`(?i)sqlstate[" :=()]+(42P01|42703|42883|42P07|23505|40P01)|does not exist|undefined (table|column|function)`)

const (
	cjVerdicts = `select coalesce(string_agg(concat_ws('|', repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed), E'\n' order by head_sha), '') from `
	cjAttempts = `select coalesce(string_agg(concat_ws('|', id, replace(installation, 'mirrored:', ''), attempted_at, repo, head_sha, unresolved, creates_run, received_run_id, observe_after), E'\n' order by id), '') from `
)

// TestZZTesterARunningServerSurvivesTheJournalMigrations starts an older server on a database without
// the change's two migrations, has it store issues while this tree's migrate step runs, starts this
// tree's server beside it, and at last starts the older server alone.
//
//nolint:paralleltest // it starts this tree's process while the earlier build's runs.
func TestZZTesterARunningServerSurvivesTheJournalMigrations(t *testing.T) {
	for _, c := range []struct {
		name  string
		floor bool
	}{{"previous-release", false}, {"rollback-floor", true}} {
		t.Run(c.name, func(t *testing.T) {
			earlier := openPreviousBuild(t)
			if c.floor {
				earlier = openRollbackFloorBuild(t)
			}
			b := unmigratedPair(t, earlier)
			if c.floor {
				newer := openPreviousBuild(t)
				finishLaneMigrate(t, startLaneMigrate(t, newer.executable(), b.databaseURL(t), newer.path("web"), nil), 0)
			}
			ctx := testwait.Context(t)
			ask := func(sql string, args ...any) (answer string) {
				t.Helper()
				if err := b.database.Pool.QueryRow(ctx, sql, args...).Scan(&answer); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
				return answer
			}
			run := func(sql string) {
				t.Helper()
				if _, err := b.database.Pool.Exec(ctx, sql); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			const applied = `select count(*)::text from schema_migrations where version::text in ('20270101063132', '20270101063133')`
			same := func(when string) {
				t.Helper()
				for _, pair := range [][2]string{
					{cjVerdicts + `merge_window_verdicts`, cjVerdicts + `check_run_verdicts where check_name = 'merge-window'`},
					{cjAttempts + `merge_window_post_attempts`, cjAttempts + `check_run_post_attempts where check_name = 'merge-window'`},
				} {
					if older, newer := ask(pair[0]), ask(pair[1]); older != newer || older == "" {
						t.Errorf("%s, the two journals hold\n%s\nand\n%s", when, older, newer)
					}
				}
			}

			old := b.startPrevious(t, nil)
			if n := ask(applied); n != "0" {
				t.Fatalf("%s of the change's migrations stand before the older server runs", n)
			}
			t.Logf("the older server %s serves at migration %s", shortCommit(b.build.commit), ask(`select max(version)::text from schema_migrations`))
			old.createProject(t, "JRNL", "Written beside the journal's migrations")
			first, _ := old.createIssueIn(t, "JRNL", "Before the migrations", "A spec.\n")
			run(`insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at)
				values ('o/r', 'before-1', 1, 'success', 'one', 'a', now()), ('o/r', 'before-2', 2, 'failure', 'two', 'b', now()), ('o/r', 'before-3', 3, 'action_required', 'three', 'c', now())`)
			run(`insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha) values ('installation:7', now(), 'o/r', 'before-1'), ('broker:x', now(), 'o/r', 'before-2')`)
			verdicts, attempts := ask(cjVerdicts+`merge_window_verdicts`), ask(cjAttempts+`merge_window_post_attempts`)

			var (
				load    sync.WaitGroup
				stored  []string
				longest time.Duration
				failed  error
			)
			done := make(chan struct{})
			load.Go(func() {
				for n := 0; ; n++ {
					select {
					case <-done:
						return
					default:
					}
					at := time.Now()
					key, _, err := old.tryCreateIssueIn("JRNL", fmt.Sprintf("During the migrations %d", n), "A spec.\n")
					longest = max(longest, time.Since(at))
					if err != nil {
						failed = err
						return
					}
					stored = append(stored, key)
				}
			})
			at := time.Now()
			b.migrateLane(t, b.executable)
			took := time.Since(at)
			close(done)
			load.Wait()
			if failed != nil {
				t.Errorf("the older server refused a write while the migrations ran: %v", failed)
			}
			t.Logf("LOAD %d issues stored in %s of migrations, the longest request %s", len(stored), took, longest)
			if len(stored) < 3 {
				t.Errorf("only %d writes met the migrations", len(stored))
			}
			if n := ask(applied); n != "2" {
				t.Fatalf("%s of the change's migrations stand after the step", n)
			}
			if got := ask(cjVerdicts + `merge_window_verdicts`); got != verdicts {
				t.Errorf("the verdicts were\n%s\nand are\n%s", verdicts, got)
			}
			if got := ask(cjAttempts + `merge_window_post_attempts`); got != attempts {
				t.Errorf("the attempts were\n%s\nand are\n%s", attempts, got)
			}
			same("after the migrations")

			current := b.startCurrent(t, nil)
			after, _ := old.createIssueIn(t, "JRNL", "After the migrations", "A spec.\n")
			newest, _ := current.createIssueIn(t, "JRNL", "By this tree's server", "A spec.\n")
			run(`insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at) values ('o/r', 'beside-old', 4, 'success', 'four', 'd', now())`)
			run(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at) values ('o/r', 'beside-new', 'merge-window', 5, 'failure', 'five', 'e', now())`)
			same("with both servers up")
			issues := slices.Concat([]string{first, after, newest}, stored)
			for _, p := range []*dispatchProcess{old, current} {
				for _, key := range issues {
					getJSON(t, p, "/api/v1/issues/"+key, nil)
				}
			}

			stop(t, old, current)
			cjClean(t, "older server", old)
			cjClean(t, "this tree's server", current)
			alone := b.startPrevious(t, nil)
			for _, key := range issues {
				getJSON(t, alone, "/api/v1/issues/"+key, nil)
			}
			last, _ := alone.createIssueIn(t, "JRNL", "By the older server alone", "A spec.\n")
			getJSON(t, alone, "/api/v1/issues/"+last, nil)
			same("with the older server alone")
			cjClean(t, "older server alone", alone)
		})
	}
}

func cjClean(t *testing.T, name string, p *dispatchProcess) {
	t.Helper()
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		// The newer server drops embeddings.dead and its indexes in the background, and the release
		// before then logs this line in place of their build (internal/dispatch/store/README.md).
		// A release that drops a table has the same effect: 20270102034000 drops ci_merged_head_runs.
		if strings.Contains(line, "dispatch: an index build failed") &&
			(strings.Contains(line, `"table":"public.embeddings"`) || strings.Contains(line, `"table":"public.ci_merged_head_runs"`)) {
			t.Logf("main's own line in the log of the %s: %.300s", name, line)
			continue
		}
		if cjMissing.MatchString(line) {
			t.Errorf("the log of the %s holds: %.600s", name, line)
		}
	}
}
