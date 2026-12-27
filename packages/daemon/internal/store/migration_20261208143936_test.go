package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// stepCommitsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const stepCommitsVersion = 20261208143936

// stepCommitsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const stepCommitsRelease = "the release that names the commits of each step's run"

// stepCommitsAddedFields are the fields this migration's release added to the step record the
// release before decodes: the commits its run started and ended at (record.StepRecord.StartCommit
// and EndCommit).
var stepCommitsAddedFields = []string{"StartCommit", "EndCommit"}

// storedCommits is the start and the end commit of the issue's latest run of place as the record
// reads them (record.Run.StartCommit and EndCommit).
func storedCommits(t *testing.T, store *Store, place record.StepPlace) (string, string) {
	t.Helper()
	var run record.Run
	if err := Transact(context.Background(), store.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, _, err = record.NewStore().LatestRun(ctx, tx, "LEGION-208", place)
		return err
	}); err != nil {
		t.Fatalf("read the latest run of LEGION-208: %v", err)
	}
	return run.StartCommit, run.EndCommit
}

// 20261208143936 adds step_starts.start_commit and step_starts.end_commit, the commits a run's
// start named and its end named (record.Run.StartCommit and EndCommit), each the empty string for
// none. On a fresh database it applies after 20261207052831_step_runs, whose stamp is lower, so the
// rows it finds are runs: a run a release before it wrote reads with no commit, and so does every
// row such a release inserts after the upgrade, since it names no such column.
//
// The way back, the last paragraph of the migration's header (migrations.WayBack), takes the keys
// startCommit and endCommit, which the release before decodes strictly and knows nothing of, off
// each queued step_record row and off each kept start (step_starts.record), which the roll forward
// of a rollback below the release that records each step copies into a step record; it leaves every
// other key and every other row, drops the two columns, deletes the version row, and runs again
// with no error. The roll forward then runs the migration again, which gives every row the
// defaults.
//
// The control is the release before's strict decode of the end and the kept start as this release
// wrote them (decodeWithout): it refuses the commits, and after the way back it takes both.
func TestTheStepCommitsMigrationKeepsEachRowAndItsWayBackTakesTheCommitsOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, stepCommitsVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const (
		tester      = "legion-legion-legion-208-tester"
		recordID    = "0b9e5c2a-7f43-5d1e-9a6b-3c4d5e6f7a8b"
		startCommit = "1111111111111111111111111111111111111111"
		endCommit   = "2222222222222222222222222222222222222222"
		commitless  = `{"id":"7a1b2c3d-4e5f-5a6b-8c7d-e8f9a0b1c2d3","task":"default","step":2,"kind":"step","role":"implementer",` +
			`"type":"implementation","agent":"legion-legion-legion-208-implementer","generation":1,"started_at":"2026-12-07T03:00:00Z"}`
	)
	started := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	testing3 := record.StepPlace{Task: "default", Kind: "step", Place: 3}
	// The release before's start names each column it writes, and none of the new ones is among
	// them.
	exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role)
		values ('LEGION-208', 1, 'default', 'step', 3, 1, $1, $2, 'open', $3, 0, 'legion/LEGION-208', 'tester')`, tester, started,
		`{"id":"`+recordID+`","task":"default","step":3,"kind":"step","role":"tester","type":"testing","agent":"`+tester+`","generation":1}`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the commits of each step's run: %v", err)
	}
	for _, column := range []string{"start_commit", "end_commit"} {
		if got, want := columnShape(t, store, "step_starts", column), "text nullable=NO default=''::text"; got != want {
			t.Fatalf("step_starts.%s after the migration is %q, want %q", column, got, want)
		}
	}
	if got, want := storedStart(t, store, testing3), startWords(1, tester, started, record.RunOpen, false); got != want {
		t.Fatalf("the start of the release before reads as %s, want %s", got, want)
	}
	if start, end := storedCommits(t, store, testing3); start != "" || end != "" {
		t.Fatalf("the start of the release before names the commits %q and %q, want none", start, end)
	}

	// The start and the end of the tester's run as this release writes them: the start keeps its
	// commit on the row and in its kept write, the end its own on the row, and the queued end names
	// both. Beside it stands an end that names no commit.
	exec(`update step_starts set start_commit = $1, end_commit = $2, run = 'ended',
		record = record || jsonb_build_object('startCommit', $1::text) where issue = 'LEGION-208'`, startCommit, endCommit)
	end := `{"id":"` + recordID + `","task":"default","step":3,"kind":"step","role":"tester","type":"testing","agent":"` + tester + `",` +
		`"generation":1,"session":"ses-tester","ended_at":"2026-12-07T05:00:00Z","result":"passed",` +
		`"startCommit":"` + startCommit + `","endCommit":"` + endCommit + `"}`
	if err := decodeWithout([]byte(end), record.StepRecord{}, stepCommitsAddedFields); err == nil ||
		!strings.Contains(err.Error(), `unknown field "startCommit"`) {
		t.Fatalf("the release before decoding the end %s = %v, want the strict decode's refusal of its commits", end, err)
	}
	ids := map[string]int64{}
	for name, payload := range map[string]string{"end": end, "commitless": commitless} {
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('step_record', 'LEGION-208', $1, 0, now(), '', '') returning id`, payload).Scan(&id); err != nil {
			t.Fatalf("queue the %s row: %v", name, err)
		}
		ids[name] = id
	}
	kept := rowsAsText(t, store, `select record::text from step_starts where issue = 'LEGION-208'`)
	if len(kept) != 1 || decodeWithout([]byte(kept[0]), record.StepRecord{}, stepCommitsAddedFields) == nil {
		t.Fatalf("control: the kept start %v decodes as the release before reads it, want it refused for its start commit", kept)
	}

	for run := 1; run <= 2; run++ {
		exec(wayBackOf(t, stepCommitsVersion, stepCommitsRelease))
		for _, column := range []string{"start_commit", "end_commit"} {
			if shape := columnShape(t, store, "step_starts", column); shape != "" {
				t.Fatalf("step_starts.%s after way back run %d is %q, want it dropped", column, run, shape)
			}
		}
		if got := timesRecorded(t, store, stepCommitsVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", run, got)
		}
		for name, queued := range map[string]string{"end": end, "commitless": commitless} {
			var payload []byte
			if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[name]).Scan(&payload); err != nil {
				t.Fatalf("read the %s row after way back run %d: %v", name, run, err)
			}
			if err := decodeWithout(payload, record.StepRecord{}, stepCommitsAddedFields); err != nil {
				t.Fatalf("the release before decoding the %s row after way back run %d = %v, want it decoded: %s", name, run, err, payload)
			}
			keptAllBut(t, "the queued "+name, queued, payload, "startCommit", "endCommit")
		}
		kept := rowsAsText(t, store, `select record::text from step_starts where issue = 'LEGION-208'`)
		if len(kept) != 1 {
			t.Fatalf("the kept starts after way back run %d = %v, want the tester's one", run, kept)
		}
		if err := decodeWithout([]byte(kept[0]), record.StepRecord{}, stepCommitsAddedFields); err != nil {
			t.Fatalf("the release before decoding the kept start after way back run %d = %v, want it decoded: %s", run, err, kept[0])
		}
		keptAllBut(t, "the kept start", `{"id":"`+recordID+`","task":"default","step":3,"kind":"step","role":"tester","type":"testing","agent":"`+tester+`","generation":1,"startCommit":"`+startCommit+`"}`,
			[]byte(kept[0]), "startCommit")
	}

	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the one the way back re-armed", applied, err)
	}
	if got, want := storedStart(t, store, testing3), startWords(1, tester, started, record.RunEnded, false); got != want {
		t.Fatalf("after the roll forward the start reads as %s, want %s", got, want)
	}
	if start, end := storedCommits(t, store, testing3); start != "" || end != "" {
		t.Fatalf("after the roll forward the start names the commits %q and %q, want none", start, end)
	}
}

// A database main migrated recorded 20261208143936_step_commits, and every other migration of
// main's, before 20261207052831_step_runs reached it, so the daemon that merges the two applies the
// step runs, out of the order of their stamps, over rows that hold their commits, and then the
// migrations above them that were never on main and change the step runs' rows or schema
// (notOnMainVersions): 20261210084214_legacy_reviewer_runs, which reads the rows the step runs make,
// 20261215102522_plan_run_generation_bounds, which replaces their check on step_starts, and
// 20261217084900_step_sign_off_time, which adds a column to their step_sign_offs. The
// step runs change step_starts in place (they rename agent to claim, add each run's columns and key
// a row by its run), so each run they find keeps the commits its start and its end named, and the
// record reads them (record.Run.StartCommit and EndCommit). A rollback to main runs the way back of
// each migration main does not hold, newest first: the sign-off moment's, which drops its column,
// the generation bounds', which puts back the step runs' check, the legacy reviewer runs', which
// deletes its version row alone, then the step runs'. The step-run way back folds step_starts back
// to one row for each place, the latest run of each, and touches neither commit column, so each
// row keeps its commits there, and the four run again with no error; the roll forward applies the
// four again, and each run reads its commits once more. A rollback past the step commits runs those
// four ways back, then the step-commits way back, as
// docs/rollbacks/20261207052831_step_runs.md#release-rollback-order orders the releases rather than
// their migration stamps. The step-run way back folds the rows and keeps their commits; the
// step-commits way back drops the commits. The roll forward applies the five in stamp order, as a
// fresh database does, over the rows left, which read with no commit and keep their claims.
//
// The faults it catches are a step-run migration or way back that names a commit column, which a
// database of one order lacks when it runs, and one that drops or rewrites a row's commits as it
// keys the rows by their runs or folds them back.
func TestTheStepRunsAfterTheStepCommitsKeepEachRunsCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	mains := slices.DeleteFunc(slices.Clone(all), notOnMain)
	if len(mains) != len(all)-len(notOnMainVersions) {
		t.Fatalf("the embedded migrations hold not every one of %v", notOnMainVersions)
	}
	store := emptyStore(t)
	if _, err := store.migrate(ctx, mains); err != nil {
		t.Fatalf("migrate as main did, every migration but %v: %v", notOnMainVersions, err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const (
		tester      = "legion-legion-legion-208-tester"
		reviewer    = "legion-legion-legion-208-reviewer"
		testStart   = "1111111111111111111111111111111111111111"
		testEnd     = "2222222222222222222222222222222222222222"
		reviewStart = "3333333333333333333333333333333333333333"
	)
	started := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	testing3 := record.StepPlace{Task: "default", Kind: "step", Place: 3}
	reviewing4 := record.StepPlace{Task: "default", Kind: "step", Place: 4}
	// The issue reviews as main's release left it, with no plan rows: its tester's run ended,
	// naming the commits its start and its end named, its reviewer's run open, naming its start's
	// commit alone, and the issue's own pull request on its branch.
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'reviewing', 'reviewing', 1, 'in_progress', 'A', 1)`)
	exec(`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record, start_commit, end_commit)
		select 'LEGION-208', 'default', 'step', place, 1, agent, $1, run,
			jsonb_build_object('id', md5('LEGION-208' || place)::uuid, 'task', 'default', 'kind', 'step', 'step', place, 'agent', agent,
				'generation', 1, 'startCommit', start_commit),
			start_commit, end_commit
		from (values (3, $2::text, 'ended', $4::text, $5::text), (4, $3::text, 'open', $6::text, '')) s (place, agent, run, start_commit, end_commit)`,
		started, tester, reviewer, testStart, testEnd, reviewStart)
	exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts,
		check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head, required_workflows,
		required_workflows_head, mergeability, merge_state, base)
		values ('LEGION-208', 'sjawhar/legion', 41, 'legion/LEGION-208', 'h4', now(), '[]', '[]', 0, 0, '[]',
		1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main')`)

	if applied, err := store.migrate(ctx, all); err != nil || applied != len(notOnMainVersions) {
		t.Fatalf("the upgrade of main's database applied %d migrations, %v; want each of %v", applied, err, notOnMainVersions)
	}
	const runs = `select concat_ws(' ', place, starts, generation, claim, run, quote_literal(start_commit), quote_literal(end_commit),
		coalesce(pr_repo, '-'), coalesce(pr_number::text, '-')) from step_starts where issue = 'LEGION-208' order by place, starts`
	upgraded := []string{
		"3 1 1 " + tester + " ended '" + testStart + "' '" + testEnd + "' sjawhar/legion 41",
		"4 1 1 " + reviewer + " open '" + reviewStart + "' '' sjawhar/legion 41",
	}
	if got := rowsAsText(t, store, runs); !reflect.DeepEqual(got, upgraded) {
		t.Fatalf("the runs after the upgrade = %q, want %q: each run keeps its commits", got, upgraded)
	}
	readsCommits := func(when string, place record.StepPlace, start, end string) {
		t.Helper()
		if gotStart, gotEnd := storedCommits(t, store, place); gotStart != start || gotEnd != end {
			t.Fatalf("%s, the run of %+v names the commits %q and %q, want %q and %q", when, place, gotStart, gotEnd, start, end)
		}
	}
	readsCommits("after the upgrade", testing3, testStart, testEnd)
	readsCommits("after the upgrade", reviewing4, reviewStart, "")

	const folded = `select concat_ws(' ', place, starts, agent, run, quote_literal(start_commit), quote_literal(end_commit))
		from step_starts where issue = 'LEGION-208' order by place`
	foldedRows := []string{
		"3 1 " + tester + " ended '" + testStart + "' '" + testEnd + "'",
		"4 1 " + reviewer + " open '" + reviewStart + "' ''",
	}
	for run := 1; run <= 2; run++ {
<<<<<<< HEAD
		execAll(t, store, wayBackOf(t, AttestationBlockIdentityVersion, attestationBlockIdentityRelease),
			wayBackOf(t, AttestationPullsVersion, attestationPullsRelease),
			wayBackOf(t, noRoundCountVersion, noRoundCountRelease), wayBackOf(t, signOffTimeVersion, signOffTimeRelease), wayBackOf(t, generationBoundsVersion, generationBoundsRelease),
||||||| merged common ancestors
		execAll(t, store, wayBackOf(t, noRoundCountVersion, noRoundCountRelease), wayBackOf(t, signOffTimeVersion, signOffTimeRelease), wayBackOf(t, generationBoundsVersion, generationBoundsRelease),
=======
		execAll(t, store, wayBackOf(t, ownerPlanSelectionVersion, ownerPlanSelectionRelease), wayBackOf(t, noRoundCountVersion, noRoundCountRelease),
			wayBackOf(t, signOffTimeVersion, signOffTimeRelease), wayBackOf(t, generationBoundsVersion, generationBoundsRelease),
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			wayBackOf(t, legacyReviewerRunsVersion, legacyReviewerRunsRelease), wayBackOf(t, stepRunsVersion, stepRunsRelease))
		if got := rowsAsText(t, store, folded); !reflect.DeepEqual(got, foldedRows) {
			t.Fatalf("the rows after step-run way back run %d = %q, want %q: each row keeps its commits", run, got, foldedRows)
		}
		if got := timesRecorded(t, store, stepRunsVersion); got != 0 {
			t.Fatalf("the version rows of the step runs after way back run %d = %d, want none", run, got)
		}
	}
	if applied, err := store.migrate(ctx, all); err != nil || applied != len(notOnMainVersions) {
		t.Fatalf("the roll forward applied %d migrations, %v; want each of %v", applied, err, notOnMainVersions)
	}
	if got := rowsAsText(t, store, runs); !reflect.DeepEqual(got, upgraded) {
		t.Fatalf("the runs after the roll forward = %q, want %q", got, upgraded)
	}
	readsCommits("after the roll forward", testing3, testStart, testEnd)
	readsCommits("after the roll forward", reviewing4, reviewStart, "")

<<<<<<< HEAD
	execAll(t, store, wayBackOf(t, AttestationBlockIdentityVersion, attestationBlockIdentityRelease))
	execAll(t, store, wayBackOf(t, AttestationPullsVersion, attestationPullsRelease))
||||||| merged common ancestors
=======
	execAll(t, store, wayBackOf(t, ownerPlanSelectionVersion, ownerPlanSelectionRelease))
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	execAll(t, store, wayBackOf(t, noRoundCountVersion, noRoundCountRelease))
	execAll(t, store, wayBackOf(t, signOffTimeVersion, signOffTimeRelease))
	execAll(t, store, wayBackOf(t, generationBoundsVersion, generationBoundsRelease))
	execAll(t, store, wayBackOf(t, legacyReviewerRunsVersion, legacyReviewerRunsRelease))
	execAll(t, store, wayBackOf(t, stepRunsVersion, stepRunsRelease))
	execAll(t, store, wayBackOf(t, stepCommitsVersion, stepCommitsRelease))
	for _, column := range []string{"start_commit", "end_commit"} {
		if shape := columnShape(t, store, "step_starts", column); shape != "" {
			t.Fatalf("step_starts.%s after the ways back is %q, want it dropped", column, shape)
		}
	}
	if applied, err := store.migrate(ctx, all); err != nil || applied != len(notOnMainVersions)+1 {
		t.Fatalf("the roll forward of the four applied %d migrations, %v; want the step commits and each of %v", applied, err, notOnMainVersions)
	}
	readsCommits("after the roll forward of the four", testing3, "", "")
	readsCommits("after the roll forward of the four", reviewing4, "", "")
	if got, want := storedStart(t, store, testing3), startWords(1, tester, started, record.RunEnded, false); got != want {
		t.Fatalf("after the roll forward of the four the tester's run reads as %s, want %s", got, want)
	}
	if got, want := storedStart(t, store, reviewing4), startWords(1, reviewer, started, record.RunOpen, false); got != want {
		t.Fatalf("after the roll forward of the four the reviewer's run reads as %s, want %s", got, want)
	}
}
