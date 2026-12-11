package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// runStart is the start of a run of place by agent at at, raising no entry, whose record names
// the run's count of starts as its id.
func runStart(place StepPlace, agent claim.Token, at time.Time) RunStart {
	return RunStart{Claim: agent, StartedAt: at, Record: func(ref StepRef) StepRecord {
		return StepRecord{ID: fmt.Sprint(ref.Starts()), Task: place.Task, Step: place.Place, Kind: place.Kind, Agent: string(agent), Generation: ref.Generation(), StartedAt: &at}
	}}
}

// start begins one run of place on issue, run by agent at at, through StartRun, and answers the
// run.
func start(t *testing.T, tx pgx.Tx, issue string, place StepPlace, agent claim.Token, at time.Time) Run {
	t.Helper()
	run, err := NewStore().StartRun(t.Context(), tx, runTask(t, tx, issue, 1, place.Task), TaskPlace{Kind: place.Kind, Position: place.Place}, runStart(place, agent, at))
	if err != nil {
		t.Fatalf("StartRun of %s %+v: %v", issue, place, err)
	}
	return run
}

// runTask supplies a stored identity for run fixtures that need no steps in their plan.
func runTask(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) TaskID {
	t.Helper()
	if row, ok := readPlan(t, tx, issue, generation).TaskOf(task); ok {
		return row.ID
	}
	_, err := tx.Exec(t.Context(), `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, $2, 0, 'default', '', '', now()) on conflict do nothing`, issue, int64(generation))
	must(t, err)
	_, err = tx.Exec(t.Context(), `insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		values ($1, $2, $3, (select max(version) from issue_plans where issue = $1 and generation = $2), $3, 'waiting')`,
		issue, int64(generation), task)
	must(t, err)
	return taskOf(t, tx, issue, generation, task).ID
}

// end ends the open run ref names through EndRun, naming no end commit, and fails unless it was
// open.
func end(t *testing.T, tx pgx.Tx, ref StepRef) Run {
	t.Helper()
	run, ended, err := NewStore().EndRun(t.Context(), tx, ref, "")
	if err != nil || !ended {
		t.Fatalf("EndRun of %+v = %t, %v; want it ended now", ref, ended, err)
	}
	return run
}

// runsOf is each row of step_starts of issue, `<kind> <place> <starts> <run>`, in the order of
// task, kind, place and count.
func runsOf(t *testing.T, tx pgx.Tx, issue string) []string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select kind || ' ' || place || ' ' || starts || ' ' || run from step_starts where issue = $1
		order by task, kind, place, starts`, issue)
	if err != nil {
		t.Fatalf("read the runs of %s: %v", issue, err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the runs of %s: %v", issue, err)
	}
	return runs
}

// A start keeps, on its run, its record's write as the start named it: every identity field and
// the moment, which is all a start writes (workflow's startStep). It is what the end of a run no
// step of its walk holds writes again (workflow's endOffWalk), and what the roll forward of a
// rollback writes that record's end under where an earlier release ended the run (store migration
// 20261117064152). The run answers its key, its claim, its moment and its entry.
func TestAStartKeepsTheIdentityOfItsRecord(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	testing3 := StepPlace{Task: "default", Kind: "step", Place: 3}
	const tester claim.Token = "legion-legion-legion-1-tester"
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	entry := RunEntry{Entry: 4, Task: "the text sent", Given: "the task composed", From: "implementing", MovedBack: true}
	inTx(t, st, func(tx pgx.Tx) {
		var write StepRecord
		run, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 2, "default"), TaskPlace{Kind: testing3.Kind, Position: testing3.Place}, RunStart{Claim: tester, StartedAt: at, Entry: entry,
			Record: func(ref StepRef) StepRecord {
				write = StepRecord{ID: fmt.Sprintf("run %d", ref.Starts()), Task: "default", Step: 3, Kind: "step", Role: "tester", Type: "testing",
					Agent: string(tester), Generation: ref.Generation(), StartedAt: &at}
				return write
			}})
		if err != nil || write.ID != "run 1" {
			t.Fatalf("StartRun = %+v, %v; want the write Record built for the count 1", run, err)
		}
		if !reflect.DeepEqual(run.Kept, write) {
			t.Fatalf("the kept record = %+v, want the start's write: %+v", run.Kept, write)
		}
		ref := run.Ref
		if ref.Issue() != "LEGION-1" || ref.Generation() != 2 || ref.Task().String() != "default" || ref.Kind() != "step" || ref.Position() != 3 ||
			ref.Starts() != 1 || ref.Place() != testing3 || ref.Notice() != (NoticeStep{Task: "default", Kind: "step", Place: 3, Starts: 1}) {
			t.Fatalf("the run's ref = %+v, want LEGION-1's first run of %+v at generation 2", ref, testing3)
		}
		if run.Claim != tester || !run.StartedAt.Equal(at) || run.Mark != RunOpen || run.Entry != entry || run.StartTotals != nil ||
			run.OwnerTold != (OwnerTold{}) || !run.NoticeEndedAt.IsZero() {
			t.Fatalf("the run = %+v, want the tester's open run of %s with its entry %+v and nothing kept since", run, at, entry)
		}
		var kept []byte
		if err := tx.QueryRow(t.Context(), `select record from step_starts where issue = 'LEGION-1'`).Scan(&kept); err != nil {
			t.Fatalf("read the kept record: %v", err)
		}
		var got StepRecord
		if err := json.Unmarshal(kept, &got); err != nil {
			t.Fatalf("decode the kept record %s: %v", kept, err)
		}
		if !reflect.DeepEqual(got, write) {
			t.Fatalf("the stored record = %+v, want the start's write: %+v", got, write)
		}
	})
}

// Each start of a place is a run of its own: the first is the count 1 and the second the count 2,
// two rows, the first ended before the second opens, and a start of another place, of another kind
// (a retro and a merge, both at the place 0), of another task and of another issue each count
// apart. The count rises across generations: a start at a later generation goes on from the
// place's highest count, so each run of a place keeps an id of its own (workflow's StepID).
func TestEachStartOfAPlaceIsARunAtTheNextCount(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	const tester, implementer, merger claim.Token = "legion-legion-legion-1-tester", "legion-legion-legion-1-implementer", "legion-legion-legion-1-merger"
	testing3, merge := StepPlace{Task: "default", Kind: "step", Place: 3}, StepPlace{Task: "default", Kind: "merge", Place: 0}
	first := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		one := start(t, tx, "LEGION-1", testing3, tester, first)
		if one.Ref.Starts() != 1 {
			t.Fatalf("the first start's run = %+v; want the count 1", one.Ref)
		}
		end(t, tx, one.Ref)
		if two := start(t, tx, "LEGION-1", testing3, tester, first.Add(time.Hour)); two.Ref.Starts() != 2 {
			t.Fatalf("the second start's run = %+v; want the count 2", two.Ref)
		}
		for _, other := range []struct {
			issue string
			place StepPlace
			agent claim.Token
		}{
			{"LEGION-1", StepPlace{Task: "default", Kind: "step", Place: 2}, implementer},
			{"LEGION-1", StepPlace{Task: "default", Kind: "retro", Place: 0}, implementer},
			{"LEGION-1", merge, merger},
			{"LEGION-1", StepPlace{Task: "a", Kind: "step", Place: 3}, tester},
			{"LEGION-2", testing3, "legion-legion-legion-2-tester"},
		} {
			if run := start(t, tx, other.issue, other.place, other.agent, first); run.Ref.Starts() != 1 {
				t.Fatalf("StartRun of %s %+v = %+v; want its own first run", other.issue, other.place, run.Ref)
			}
		}
		if got, want := runsOf(t, tx, "LEGION-1"), []string{"step 3 1 open", "merge 0 1 open", "retro 0 1 open", "step 2 1 open",
			"step 3 1 ended", "step 3 2 open"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the runs of LEGION-1 = %q, want each start a run of its own: %q", got, want)
		}
		later := runStart(testing3, tester, first.Add(2*time.Hour))
		latest, ran, err := store.LatestRun(t.Context(), tx, "LEGION-1", testing3)
		must(t, err)
		if !ran {
			t.Fatal("the second run is missing")
		}
		end(t, tx, latest.Ref)
		run, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 2, "default"), TaskPlace{Kind: testing3.Kind, Position: testing3.Place}, later)
		if err != nil || run.Ref.Starts() != 3 || run.Ref.Generation() != 2 {
			t.Fatalf("a start at the next generation = %+v, %v; want the count 3 at generation 2", run.Ref, err)
		}
	})
}

// Every run names the claim that runs it: a start that names none is refused, and writes nothing.
// The table's own refusal of a row of no claim is the store's (TestTheStepRunTableRefusesAnEmptyClaim).
func TestAStartWithNoClaimIsRefused(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	testing3 := StepPlace{Task: "default", Kind: "step", Place: 3}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 1, "default"), TaskPlace{Kind: testing3.Kind, Position: testing3.Place}, runStart(testing3, "", time.Now()))
		if err == nil || !strings.Contains(err.Error(), "names no claim") {
			t.Fatalf("StartRun with no claim = %v, want it refused for its claim", err)
		}
		if runs := runsOf(t, tx, "LEGION-1"); len(runs) != 0 {
			t.Fatalf("the refused start left the runs %q, want none", runs)
		}
	})
}

// A place holds one open run at a time: a second start of a place whose run is still open is
// refused, and so is a boot's open of a run there, so the count never leaves a run with no end. The
// workflow ends the open run of a place before it starts the place again (settleStart), and the
// next start after that end opens the next count.
func TestASecondOpenRunOfAPlaceIsRefused(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	testing3 := StepPlace{Task: "default", Kind: "step", Place: 3}
	const tester claim.Token = "legion-legion-legion-1-tester"
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		first := start(t, tx, "LEGION-1", testing3, tester, at)
		// The refused insert aborts what it runs in, so it runs in a savepoint of its own.
		nested, err := tx.Begin(t.Context())
		if err != nil {
			t.Fatalf("open a savepoint: %v", err)
		}
		_, err = store.StartRun(t.Context(), nested, first.Ref.Task(), TaskPlace{Kind: testing3.Kind, Position: testing3.Place}, runStart(testing3, tester, at.Add(time.Hour)))
		if rollback := nested.Rollback(t.Context()); rollback != nil {
			t.Fatalf("roll the savepoint back: %v", rollback)
		}
		if err == nil || !strings.Contains(err.Error(), "step_starts_open_run") {
			t.Fatalf("a second start while the first run is open = %v, want the one open run of a place to refuse it", err)
		}
		if got := runsOf(t, tx, "LEGION-1"); !reflect.DeepEqual(got, []string{"step 3 1 open"}) || first.Ref.Starts() != 1 {
			t.Fatalf("the runs after the refused start = %q, want the first alone, open", got)
		}
		if opened, err := store.OpenUncountedStep(t.Context(), tx, first.Ref.Task(), TaskPlace{Kind: testing3.Kind, Position: testing3.Place}, runStart(testing3, tester, at)); err != nil || opened {
			t.Fatalf("the boot's open of the place's open run = %t, %v; want nothing opened", opened, err)
		}
		latest, ran, err := store.LatestRun(t.Context(), tx, "LEGION-1", testing3)
		if err != nil || !ran {
			t.Fatalf("LatestRun = %t, %v; want the open run", ran, err)
		}
		end(t, tx, latest.Ref)
		if run := start(t, tx, "LEGION-1", testing3, tester, at.Add(time.Hour)); run.Ref.Starts() != 2 {
			t.Fatalf("the start after the end = %+v; want the count 2", run.Ref)
		}
	})
}

// One run of a step gets one end, decided in the daemon's own store in the transaction that ends
// it: the first end marks the run ended and answers it, and every later end of that run finds the
// mark and writes nothing, whatever later run the place holds. The settle of a fact is the one
// writer of an end (workflow's settleRuns), and the mark is what holds it to one end of a run,
// whichever fact asks it to end that run again.
func TestOneRunOfAStepEndsOnce(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	merge := StepPlace{Task: "default", Kind: "merge", Place: 0}
	const merger claim.Token = "legion-legion-legion-1-merger"
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		first := start(t, tx, "LEGION-1", merge, merger, at)
		if ended := end(t, tx, first.Ref); ended.Ref != first.Ref || ended.Mark != RunEnded || ended.Claim != merger || !ended.StartedAt.Equal(at) {
			t.Fatalf("the first end = %+v; want the first run, its claim and its moment, ended now", ended)
		}
		if _, ended, err := store.EndRun(t.Context(), tx, first.Ref, ""); err != nil || ended {
			t.Fatalf("a second end of the same run = %t, %v; want the run already ended", ended, err)
		}
		next := start(t, tx, "LEGION-1", merge, merger, at)
		if _, ended, err := store.EndRun(t.Context(), tx, first.Ref, ""); err != nil || ended {
			t.Fatalf("an end of the first run while the next is open = %t, %v; want nothing ended", ended, err)
		}
		if got := runsOf(t, tx, "LEGION-1"); !reflect.DeepEqual(got, []string{"merge 0 1 ended", "merge 0 2 open"}) {
			t.Fatalf("the runs after a late end of the first = %q, want the next run open still", got)
		}
		if ended := end(t, tx, next.Ref); ended.Ref.Starts() != 2 {
			t.Fatalf("the end of the next run = %+v; want the count 2", ended.Ref)
		}
	})
}

// The latest run of a place is the run of its highest count, whatever its mark: the zero run and
// false for a place no start counted, the open run while it runs, and the ended run once it ends,
// until the next start. The other places and the other issues are none of it.
func TestTheLatestRunOfAPlaceIsItsHighestCount(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	testing3 := StepPlace{Task: "default", Kind: "step", Place: 3}
	const tester claim.Token = "legion-legion-legion-1-tester"
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	latest := func(tx pgx.Tx) (Run, bool) {
		t.Helper()
		run, ran, err := store.LatestRun(t.Context(), tx, "LEGION-1", testing3)
		if err != nil {
			t.Fatalf("LatestRun: %v", err)
		}
		return run, ran
	}
	inTx(t, st, func(tx pgx.Tx) {
		if run, ran := latest(tx); ran || run.Ref != (StepRef{}) {
			t.Fatalf("LatestRun before any start = %+v, %t; want the zero run and false", run, ran)
		}
		start(t, tx, "LEGION-1", StepPlace{Task: "default", Kind: "step", Place: 4}, "legion-legion-legion-1-reviewer", at)
		start(t, tx, "LEGION-2", testing3, "legion-legion-legion-2-tester", at)
		first := start(t, tx, "LEGION-1", testing3, tester, at)
		if run, ran := latest(tx); !ran || run.Ref != first.Ref || run.Mark != RunOpen {
			t.Fatalf("LatestRun while the first run runs = %+v, %t; want it open", run, ran)
		}
		end(t, tx, first.Ref)
		if run, ran := latest(tx); !ran || run.Ref != first.Ref || run.Mark != RunEnded {
			t.Fatalf("LatestRun after its end = %+v, %t; want it ended", run, ran)
		}
		second := start(t, tx, "LEGION-1", testing3, tester, at.Add(time.Hour))
		if run, ran := latest(tx); !ran || run.Ref != second.Ref || run.Ref.Starts() != 2 || !run.StartedAt.Equal(at.Add(time.Hour)) {
			t.Fatalf("LatestRun after the next start = %+v, %t; want the second run", run, ran)
		}
	})
}

// The runs of a few issues are read in one statement each way: the open runs alone (OpenRuns), and
// the latest run of each place whatever its mark (Runs). An earlier run of a place is in neither.
func TestTheOpenRunsAndTheLatestRunOfEachPlace(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	testing3, reviewing4 := StepPlace{Task: "default", Kind: "step", Place: 3}, StepPlace{Task: "default", Kind: "step", Place: 4}
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	names := func(runs []Run) []string {
		var got []string
		for _, run := range runs {
			got = append(got, fmt.Sprintf("%s %d %d %s", run.Ref.Issue(), run.Ref.Position(), run.Ref.Starts(), run.Mark))
		}
		return got
	}
	inTx(t, st, func(tx pgx.Tx) {
		end(t, tx, start(t, tx, "LEGION-1", testing3, "legion-legion-legion-1-tester", at).Ref)
		start(t, tx, "LEGION-1", testing3, "legion-legion-legion-1-tester", at)
		end(t, tx, start(t, tx, "LEGION-1", reviewing4, "legion-legion-legion-1-reviewer", at).Ref)
		start(t, tx, "LEGION-2", testing3, "legion-legion-legion-2-tester", at)
		start(t, tx, "LEGION-3", testing3, "legion-legion-legion-3-tester", at)
		open, err := store.OpenRuns(t.Context(), tx, []string{"LEGION-1", "LEGION-2"})
		if got, want := names(open), []string{"LEGION-1 3 2 open", "LEGION-2 3 1 open"}; err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("OpenRuns = %q, %v; want %q", got, err, want)
		}
		latest, err := store.Runs(t.Context(), tx, []string{"LEGION-1", "LEGION-2"})
		if got, want := names(latest), []string{"LEGION-1 3 2 open", "LEGION-1 4 1 ended", "LEGION-2 3 1 open"}; err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Runs = %q, %v; want %q", got, err, want)
		}
		if none, err := store.OpenRuns(t.Context(), tx, nil); err != nil || none != nil {
			t.Fatalf("OpenRuns of no issues = %v, %v; want nothing read", none, err)
		}
	})
}

// The open run of a role is the one of an issue's open runs (OpenRuns) that the role works
// (RunOfRole), by the role the run stores: the merger's merge, the issue's own architect's
// acceptance of the key owner, and the plan step's role elsewhere, which the run answers as its
// Role. A role that works no open run names none. A request by role on an issue where the role
// works two open runs, of two tasks, is refused naming both by the API's selector (workerToken's
// tasksOfRole), which internal/api's TestARequestByRoleOfAnIssueOfSeveralTasksReachesTheAgentOfItsTask
// holds.
func TestTheOpenRunOfARole(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	ofRole := func(tx pgx.Tx, role claim.Role) (Run, bool) {
		t.Helper()
		runs, err := store.OpenRuns(t.Context(), tx, []string{"LEGION-1"})
		if err != nil {
			t.Fatalf("OpenRuns: %v", err)
		}
		return RunOfRole(runs, "LEGION-1", role)
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-1', 1, 1, 'owner', 'doc', 'giver', now());
			insert into plan_tasks (issue, generation, task, plan_version, block_text, state) values
				('LEGION-1', 1, 'a', 1, 'a', 'running'), ('LEGION-1', 1, 'b', 1, 'b', 'running');
			insert into plan_steps (issue, generation, task, position, role, type, agent_key) values
				('LEGION-1', 1, 'a', 1, 'implementer', 'implementation', ''), ('LEGION-1', 1, 'a', 2, 'acceptance', 'review', 'owner'),
				('LEGION-1', 1, 'b', 1, 'implementer', 'implementation', ''), ('LEGION-1', 1, 'b', 2, 'reviewer', 'review', '')`); err != nil {
			t.Fatalf("give LEGION-1 a plan of two tasks: %v", err)
		}
		if _, ran := ofRole(tx, claim.RoleImplementer); ran {
			t.Fatal("the implementer's open run before any start is read, want none")
		}
		implementing := start(t, tx, "LEGION-1", StepPlace{Task: "a", Kind: "step", Place: 1}, "legion-legion-legion-1-implementer", at)
		accepting := start(t, tx, "LEGION-1", StepPlace{Task: "a", Kind: "step", Place: 2}, "legion-legion-legion-1-architect", at)
		merging := start(t, tx, "LEGION-1", StepPlace{Task: "b", Kind: "merge", Place: 0}, "legion-legion-legion-1-merger", at)
		for _, tc := range []struct {
			role claim.Role
			want StepRef
		}{
			{claim.RoleImplementer, implementing.Ref},
			{claim.RoleArchitect, accepting.Ref},
			{claim.RoleMerger, merging.Ref},
		} {
			if run, ran := ofRole(tx, tc.role); !ran || run.Ref != tc.want || run.Role != tc.role {
				t.Fatalf("the %s's open run = %+v of %q, %t; want %+v of %[1]s", tc.role, run.Ref, run.Role, ran, tc.want)
			}
		}
		if _, ran := ofRole(tx, claim.RoleReviewer); ran {
			t.Fatal("the reviewer's open run is read, want none, since its step has not started")
		}
	})
}

// A role's last run is selected within the requested generation before another generation's run
// at the same place can hide it. An open run wins over a later ended run; after it ends, the
// latest start of that role wins, not another role's later start or a newer generation's open run.
// Removing LastRunOfRole's generation predicate is the negative control.
func TestTheLastRunOfARoleIsScopedToItsGeneration(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	const own, numbered claim.Token = "legion-legion-legion-1-tester", "legion-legion-legion-1-tester-2"
	inTx(t, st, func(tx pgx.Tx) {
		for _, generation := range []uint64{1, 2} {
			runTask(t, tx, "LEGION-1", generation, "a")
			_, err := tx.Exec(t.Context(), `insert into plan_steps (issue, generation, task, position, role, type, agent_key) values
				('LEGION-1', $1, 'a', 1, 'tester', 'testing', ''),
				('LEGION-1', $1, 'a', 2, 'tester', 'testing', ''),
				('LEGION-1', $1, 'a', 3, 'reviewer', 'review', '')`, int64(generation))
			must(t, err)
		}
		begin := func(generation uint64, position int, token claim.Token, when time.Time) Run {
			t.Helper()
			place := StepPlace{Task: "a", Kind: PlaceStep, Place: position}
			run, err := records.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", generation, "a"),
				TaskPlace{Kind: PlaceStep, Position: position}, runStart(place, token, when))
			must(t, err)
			return run
		}
		requireRun := func(want Run) {
			t.Helper()
			got, found, err := records.LastRunOfRole(t.Context(), tx, "LEGION-1", want.Ref.Generation(), want.Ref.Task().String(), want.Role)
			if err != nil || !found || got.Ref != want.Ref || got.Claim != want.Claim || got.Role != want.Role || got.Mark != want.Mark {
				t.Fatalf("LastRunOfRole(%d, %s) = %+v, %t, %v; want %+v", want.Ref.Generation(), want.Role, got, found, err, want)
			}
		}
		if got, found, err := records.LastRunOfRole(t.Context(), tx, "LEGION-1", 1, "", claim.RoleTester); err != nil || found {
			t.Fatalf("the tester's last run before a start = %+v, %t, %v; want none", got, found, err)
		}
		open := begin(1, 1, own, at)
		latest := end(t, tx, begin(1, 2, numbered, at.Add(time.Hour)).Ref)
		end(t, tx, begin(1, 3, own, at.Add(2*time.Hour)).Ref)
		requireRun(open)
		end(t, tx, open.Ref)
		requireRun(latest)
		newer := begin(2, 2, own, at.Add(3*time.Hour))
		requireRun(latest)
		requireRun(newer)
		if got, found, err := records.LastRunOfRole(t.Context(), tx, "LEGION-1", 1, "", claim.RoleTester); err != nil || !found || got.Ref != latest.Ref {
			t.Fatalf("taskless discovery of the tester's last run = %+v, %t, %v; want its only task's run %+v", got, found, err, latest.Ref)
		}
		otherTask := runTask(t, tx, "LEGION-1", 1, "b")
		_, err := tx.Exec(t.Context(), `insert into plan_steps (issue, generation, task, position, role, type, agent_key)
			values ('LEGION-1', 1, 'b', 1, 'tester', 'testing', '')`)
		must(t, err)
		otherPlace := StepPlace{Task: "b", Kind: PlaceStep, Place: 1}
		other, err := records.StartRun(t.Context(), tx, otherTask, TaskPlace{Kind: PlaceStep, Position: 1},
			runStart(otherPlace, own, at.Add(4*time.Hour)))
		must(t, err)
		requireRun(latest)
		requireRun(other)
		_, _, err = records.LastRunOfRole(t.Context(), tx, "LEGION-1", 1, "", claim.RoleTester)
		if err == nil || !strings.Contains(err.Error(), "two tasks") || !strings.Contains(err.Error(), "a/step/2") || !strings.Contains(err.Error(), "b/step/1") {
			t.Fatalf("taskless discovery across two tester tasks = %v; want a refusal naming both runs", err)
		}
		for _, missing := range []struct {
			issue      string
			generation uint64
			role       claim.Role
		}{{"LEGION-1", 3, claim.RoleTester}, {"LEGION-1", 1, claim.RoleImplementer}, {"LEGION-2", 1, claim.RoleTester}} {
			if got, found, err := records.LastRunOfRole(t.Context(), tx, missing.issue, missing.generation, "", missing.role); err != nil || found {
				t.Fatalf("LastRunOfRole(%s, %d, %s) = %+v, %t, %v; want none", missing.issue, missing.generation, missing.role, got, found, err)
			}
		}
	})
}

// A fact a claim reports names the claim and not its run, so its task is read from the run of that
// claim: its open run, which a later start of the claim elsewhere does not hide once that one has
// ended; and once none is open, its latest run at the issue's generation, the one whose start came
// last, since a late report is of the run that ended. A generation the claim ran nothing at, and a
// claim that ran nothing, name no run. A run of a step no plan step names is worked by no role.
// Every run read is of the generation asked: the claim's open run of generation 1, which the store
// still holds open, is no run at generation 2, where the claim ran nothing, hides neither the
// claim's ended run there nor its open run there that started earlier, and is still its open run
// at generation 1 beside them. Its control: RunOfClaim's `generation = $3 and claim = $2` read as
// `claim = $2 and (run = 'open' or generation = $3)`, under which generation 2 reads the open run of
// generation 1.
func TestTheRunOfAClaimIsItsOpenRunElseItsLatestAtTheGeneration(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	early, late := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC), time.Date(2026, 11, 17, 2, 0, 0, 0, time.UTC)
	const keyed claim.Token = "legion-legion-legion-1-k"
	ofClaim := func(tx pgx.Tx, generation uint64, token claim.Token) (Run, bool) {
		t.Helper()
		run, ran, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", generation, token)
		if err != nil {
			t.Fatalf("RunOfClaim of %s at %d: %v", token, generation, err)
		}
		return run, ran
	}
	// begin starts the run of step 1 of task at generation under keyed at at, through StartRun.
	begin := func(tx pgx.Tx, generation uint64, task string, at time.Time) Run {
		t.Helper()
		place := StepPlace{Task: task, Kind: PlaceStep, Place: 1}
		run, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", generation, task),
			TaskPlace{Kind: PlaceStep, Position: 1}, runStart(place, keyed, at))
		must(t, err)
		return run
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, ran := ofClaim(tx, 1, keyed); ran {
			t.Fatal("the run of a claim that started nothing is named, want none")
		}
		first := start(t, tx, "LEGION-1", StepPlace{Task: "a", Kind: "step", Place: 1}, keyed, early)
		if run, ran := ofClaim(tx, 1, keyed); !ran || run.Ref != first.Ref || run.Role != "" {
			t.Fatalf("the run of %s while it runs one = %+v of %q, %t; want its open run %+v, worked by no role since no plan step names it", keyed, run.Ref, run.Role, ran, first.Ref)
		}
		end(t, tx, start(t, tx, "LEGION-1", StepPlace{Task: "b", Kind: "step", Place: 1}, keyed, late).Ref)
		if run, ran := ofClaim(tx, 1, keyed); !ran || run.Ref != first.Ref {
			t.Fatalf("the run of %s beside a later run that ended = %+v, %t; want its open run %+v", keyed, run.Ref, ran, first.Ref)
		}
		end(t, tx, first.Ref)
		later, ran := ofClaim(tx, 1, keyed)
		if !ran || later.Ref.Task().String() != "b" || later.Mark != RunEnded {
			t.Fatalf("the run of %s once none is open = %+v, %t; want its latest run at generation 1, b's, ended", keyed, later.Ref, ran)
		}
		if run, ran := ofClaim(tx, 2, keyed); ran {
			t.Fatalf("the run of %s at generation 2 = %+v, want none: its runs are of generation 1 and ended", keyed, run.Ref)
		}
		if run, ran := ofClaim(tx, 1, "legion-legion-legion-1-tester"); ran {
			t.Fatalf("the run of a claim that ran nothing = %+v, want none", run.Ref)
		}
		stale := begin(tx, 1, "c", late.Add(2*time.Hour))
		if run, ran := ofClaim(tx, 2, keyed); ran {
			t.Fatalf("the run of %s at generation 2 beside its open run of generation 1 = %+v of generation %d, want none: it ran nothing at generation 2", keyed, run.Ref, run.Ref.Generation())
		}
		if run, ran := ofClaim(tx, 1, keyed); !ran || run.Ref != stale.Ref {
			t.Fatalf("the run of %s at generation 1 = %+v, %t; want its open run there %+v", keyed, run.Ref, ran, stale.Ref)
		}
		current := end(t, tx, begin(tx, 2, "a", late.Add(3*time.Hour)).Ref)
		if run, ran := ofClaim(tx, 2, keyed); !ran || run.Ref != current.Ref || run.Mark != RunEnded {
			t.Fatalf("the run of %s at generation 2 once its run there ended = %+v, %t; want that ended run %+v, not its open run of generation 1 %+v", keyed, run.Ref, ran, current.Ref, stale.Ref)
		}
		running := begin(tx, 2, "b", late.Add(time.Hour))
		if run, ran := ofClaim(tx, 2, keyed); !ran || run.Ref != running.Ref {
			t.Fatalf("the run of %s at generation 2 beside a later ended run there and a later open run of generation 1 = %+v, %t; want its open run of generation 2 %+v", keyed, run.Ref, ran, running.Ref)
		}
		if run, ran := ofClaim(tx, 1, keyed); !ran || run.Ref != stale.Ref {
			t.Fatalf("the run of %s at generation 1 beside its runs of generation 2 = %+v, %t; want its open run of generation 1 %+v", keyed, run.Ref, ran, stale.Ref)
		}
	})
}

// A claim's run is a run that stores that claim (Run.Claim), never a run of a step whose plan step
// names the claim's agent: a keyed agent of another role runs that step on the step's role's own
// claim (PlaceAgents). Under LEGION-1's plan `implementer:a tester:a reviewer`, key a's agent is
// named implementer, and the tester step it is named on runs on the tester's own claim. The
// implementer's run of step 1 raised entry 1 and ended; the tester's run of step 2 raised the
// tester's entry 1 and runs. The implementer's claim reads its own ended run, at entry 1 too, and
// its completion is of implementing; the tester's claim reads the tester's run. The fault it
// catches is a read that also takes a run whose plan step names the claim's agent (its control:
// RunOfClaim's and RunOfEntry's `claim = $2` widened to a run whose plan step at its place names
// the token's agent), under which the implementer's claim reads the tester's open run, of
// testing, and its entry 1 the tester's later one.
func TestAClaimsRunIsARunThatStoresTheClaim(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	const implementer, tester claim.Token = "legion-legion-legion-1-implementer", "legion-legion-legion-1-tester"
	early, late := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC), time.Date(2026, 11, 17, 2, 0, 0, 0, time.UTC)
	first, second := StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, StepPlace{Task: "a", Kind: PlaceStep, Place: 2}
	inTx(t, st, func(tx pgx.Tx) {
		steps := NameAgents(nil, nil, nil, []PlanStep{
			{Issue: "LEGION-1", Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "a", Type: BuiltinDeployment.Roles["implementer"].Type},
			{Issue: "LEGION-1", Generation: 1, Task: "a", Position: 2, Role: "tester", AgentKey: "a", Type: BuiltinDeployment.Roles["tester"].Type},
			{Issue: "LEGION-1", Generation: 1, Task: "a", Position: 3, Role: "reviewer", Type: BuiltinDeployment.Roles["reviewer"].Type},
		})
		if steps[1].AgentName() != claim.Agent(claim.RoleImplementer) {
			t.Fatalf("UNKNOWN: key a's tester step names the agent %q, want implementer, so the case cannot tell the two reads apart", steps[1].AgentName())
		}
		v := PlanVersion{Issue: "LEGION-1", Generation: 1, Version: 1, ArtifactID: "doc", Source: PlanSourceOwner,
			GivenBy: "legion-legion-legion-1-architect", GivenAt: early}
		task := PlanTask{Issue: "LEGION-1", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskRunning,
			Place: TaskPlace{Kind: PlaceStep, Position: 2}}
		must(t, store.PutPlan(t.Context(), tx, v, []PlanTask{task}, steps))
		begin := func(place StepPlace, token claim.Token, at time.Time) Run {
			t.Helper()
			start := runStart(place, token, at)
			start.Entry = RunEntry{Entry: 1}
			run, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 1, place.Task), TaskPlace{Kind: place.Kind, Position: place.Place}, start)
			must(t, err)
			return run
		}
		ran := begin(first, implementer, early)
		end(t, tx, ran.Ref)
		runs := begin(second, tester, late)
		if run, found, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", 1, implementer); err != nil || !found || run.Ref != ran.Ref || run.Role != claim.RoleImplementer {
			t.Fatalf("the run of the implementer's claim = %+v of %q, %t, %v; want its own ended run of step 1 %+v, not the tester's run its key's name is on", run.Ref, run.Role, found, err, ran.Ref)
		}
		if run, found, err := store.RunOfEntry(t.Context(), tx, "LEGION-1", 1, implementer, claim.RoleImplementer, 1); err != nil || !found || run.Ref != ran.Ref {
			t.Fatalf("the run of the implementer's entry 1 = %+v, %t, %v; want its own run of step 1 %+v", run.Ref, found, err, ran.Ref)
		}
		if run, found, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", 1, implementer); err != nil || !found {
			t.Fatalf("the run of the implementer's claim = %t, %v; want its own run", found, err)
		} else if p, known := run.Phase(); !known || p != phase.Implementing {
			t.Fatalf("the phase of the implementer's completion = %q, %t; want implementing, the phase of its own run", p, known)
		}
		if run, found, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", 1, tester); err != nil || !found || run.Ref != runs.Ref || run.Role != claim.RoleTester {
			t.Fatalf("the run of the tester's claim = %+v of %q, %t, %v; want the tester's open run of step 2 %+v", run.Ref, run.Role, found, err, runs.Ref)
		}
		end(t, tx, runs.Ref)
		shared := begin(second, implementer, late.Add(time.Hour))
		for _, want := range []Run{ran, shared} {
			if got, found, err := store.RunOfEntry(t.Context(), tx, "LEGION-1", 1, implementer, want.Role, 1); err != nil ||
				!found || got.Ref != want.Ref {
				t.Fatalf("the shared claim's %s entry 1 = %+v, %t, %v; want its own run %+v", want.Role, got, found, err, want.Ref)
			}
		}
	})
}

// A run keeps the role its step ran as, which its start wrote from the plan rows in force then
// (StartRun), whatever a later version of the plan does to its place: version 1 of LEGION-1's plan
// puts the tester at step 2 of task a, whose start opens the tester's run; version 2 puts the
// reviewer at that place and the tester after it, and version 3 takes the place off the task's
// line. Through each version the run reads the tester as its role (Run.Role), it is the open run
// of the tester's role and of no reviewer's (RunOfRole over OpenRuns), the tester's completion is
// of testing (RunOfClaim's Run.Phase), the step stands at testing and not at reviewing
// (StepStands), and the issue's step role is the tester (pods.StepRoleSQL); and once the run has
// ended, a late completion of it is still of testing.
//
// The fault it catches is a reader of the role of a run that takes the plan rows in force rather
// than the run's own role (its control: internal/pods/pods.go's RunRoleSQL body
// "return row + `.role`" read as
// "return `step_run_role(` + row + `.issue, ` + row + `.generation, ` + row + `.task, ` + row + `.kind, ` + row + `.place)`",
// under which the run reads the reviewer once version 2 is in force).
func TestARunKeepsItsRoleWhenALaterVersionChangesItsPlace(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	const tester claim.Token = "legion-legion-legion-1-tester"
	testing2 := StepPlace{Task: "a", Kind: PlaceStep, Place: 2}
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	// give writes version of LEGION-1's plan at generation 1: its one task a, running at step 2,
	// with a step of each of roles in order.
	give := func(tx pgx.Tx, version int, roles ...string) {
		t.Helper()
		v := PlanVersion{Issue: "LEGION-1", Generation: 1, Version: version, ArtifactID: "doc", Source: PlanSourceOwner,
			GivenBy: "legion-legion-legion-1-architect", GivenAt: at}
		task := PlanTask{Issue: "LEGION-1", Generation: 1, Task: "a", PlanVersion: version, BlockText: "Build the widget.", State: TaskRunning,
			Place: TaskPlace{Kind: PlaceStep, Position: 2}}
		steps := make([]PlanStep, len(roles))
		for i, role := range roles {
			steps[i] = PlanStep{Issue: "LEGION-1", Generation: 1, Task: "a", Position: i + 1, Role: role, Type: BuiltinDeployment.Roles[role].Type}
		}
		must(t, store.PutPlan(t.Context(), tx, v, []PlanTask{task}, steps))
	}
	inTx(t, st, func(tx pgx.Tx) {
		give(tx, 1, "implementer", "tester", "reviewer")
		run := start(t, tx, "LEGION-1", testing2, tester, at)
		reads := func(when string, open bool) {
			t.Helper()
			latest, ran, err := store.LatestRun(t.Context(), tx, "LEGION-1", testing2)
			if err != nil || !ran || latest.Ref != run.Ref || latest.Role != claim.RoleTester {
				t.Fatalf("the run of task a's step 2 %s = %+v of %q, %t, %v; want the tester's run %+v, of the tester", when, latest.Ref, latest.Role, ran, err, run.Ref)
			}
			if latest, ran, err := store.RunOfClaim(t.Context(), tx, "LEGION-1", 1, tester); err != nil || !ran {
				t.Fatalf("the run of the tester's claim %s = %t, %v; want its run", when, ran, err)
			} else if p, known := latest.Phase(); !known || p != phase.Testing {
				t.Fatalf("the phase of the tester's completion %s = %q, %t; want testing, the phase its run ran as", when, p, known)
			}
			if !open {
				return
			}
			for p, want := range map[phase.Phase]bool{phase.Testing: true, phase.Reviewing: false} {
				if stands, err := store.StepStands(t.Context(), tx, "LEGION-1", 1, tester, p); err != nil || stands != want {
					t.Fatalf("whether the tester's step stands at %s %s = %t, %v; want %t", p, when, stands, err, want)
				}
			}
			runs, err := store.OpenRuns(t.Context(), tx, []string{"LEGION-1"})
			if err != nil {
				t.Fatalf("the open runs of LEGION-1 %s: %v", when, err)
			}
			for role, want := range map[claim.Role]bool{claim.RoleTester: true, claim.RoleReviewer: false} {
				if got, ran := RunOfRole(runs, "LEGION-1", role); ran != want || ran && got.Ref != run.Ref {
					t.Fatalf("the %s's open run %s = %+v, %t; want the tester's run: %t", role, when, got.Ref, ran, want)
				}
			}
			var role string
			if err := tx.QueryRow(t.Context(), `select `+pods.StepRoleSQL("$1::text", "$2::bigint"), "LEGION-1", int64(1)).Scan(&role); err != nil ||
				role != string(claim.RoleTester) {
				t.Fatalf("the step role of LEGION-1 %s = %q, %v; want the tester, its open run's", when, role, err)
			}
		}
		reads("at its start", true)
		if run.Role != claim.RoleTester {
			t.Fatalf("the start answered the run of %q, want the tester's, the role of its place in version 1", run.Role)
		}
		give(tx, 2, "implementer", "reviewer", "tester")
		reads("once version 2 puts the reviewer at its place", true)
		give(tx, 3, "implementer")
		reads("once version 3 takes its place off the task's line", true)
		end(t, tx, run.Ref)
		reads("once it ended", false)
	})
}

// A step that started under the release before has no run. The daemon's boot opens its run
// (OpenUncountedStep) at the count 0, with the claim its start would have named (the moment
// unknown where no entry was raised), and keeps the write built at that count as a start keeps
// its own. A second open writes nothing, the run's end ends it as it ends a counted run, once, and
// the next start counts 1. A boot's open that names no claim is refused.
func TestTheBootOpensAStepNoStartCountedAtTheCount0(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	accepting := StepPlace{Task: "default", Kind: "step", Place: 5}
	const architect claim.Token = "legion-legion-legion-1-architect"
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	open := func(tx pgx.Tx) bool {
		t.Helper()
		opened, err := store.OpenUncountedStep(t.Context(), tx, runTask(t, tx, "LEGION-1", 1, "default"), TaskPlace{Kind: accepting.Kind, Position: accepting.Place}, RunStart{Claim: architect,
			Record: func(ref StepRef) StepRecord {
				return StepRecord{ID: fmt.Sprintf("run %d", ref.Starts()), Task: "default", Step: 5, Kind: "step", Role: "acceptance",
					Agent: string(architect), Generation: 1}
			}})
		if err != nil {
			t.Fatalf("OpenUncountedStep: %v", err)
		}
		return opened
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := store.OpenUncountedStep(t.Context(), tx, runTask(t, tx, "LEGION-1", 1, "default"), TaskPlace{Kind: accepting.Kind, Position: accepting.Place}, runStart(accepting, "", at)); err == nil {
			t.Fatal("the boot's open of a run with no claim was taken, want it refused")
		}
		if !open(tx) {
			t.Fatal("the boot's first open of the uncounted step wrote nothing, want its run opened")
		}
		run, ran, err := store.LatestRun(t.Context(), tx, "LEGION-1", accepting)
		if err != nil || !ran || run.Ref.Starts() != 0 || run.Claim != architect || !run.StartedAt.IsZero() || run.Mark != RunOpen || run.Kept.ID != "run 0" {
			t.Fatalf("LatestRun after the open = %+v, %t, %v; want the count 0, the claim, no moment, open", run, ran, err)
		}
		if open(tx) {
			t.Fatal("a second open of the same run wrote it again, want nothing")
		}
		end(t, tx, run.Ref)
		if _, ended, err := store.EndRun(t.Context(), tx, run.Ref, ""); err != nil || ended {
			t.Fatalf("a second end of that run = %t, %v; want none", ended, err)
		}
		if next := start(t, tx, "LEGION-1", accepting, architect, at); next.Ref.Starts() != 1 {
			t.Fatalf("the next start = %+v; want the count 1", next.Ref)
		}
	})
}

// A re-admission clears a generation's facts (ClearGeneration, ClearTreeGeneration), and the runs
// are none of them: the generation is part of a record's id already, and a count that started again
// would give a later run of the same generation and place the id of an earlier one. So each clear
// leaves every run whole — the count, the claim, the moment and the mark — of the issue it clears,
// of each member of the tree it clears, and of an issue of another tree; the tree's clear reaches
// its root and its child, which the clear's own facts show it did.
func TestAClearedGenerationKeepsTheRuns(t *testing.T) {
	for _, clear := range []string{"the issue's", "the tree's"} {
		t.Run(clear, func(t *testing.T) {
			st := migratedStore(t)
			store := NewStore()
			testing3 := StepPlace{Task: "default", Kind: "step", Place: 3}
			at := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
			inTx(t, st, func(tx pgx.Tx) {
				for _, issue := range []struct{ key, tree string }{{"LEGION-1", "LEGION-1"}, {"LEGION-2", "LEGION-1"}, {"LEGION-3", "LEGION-3"}} {
					if _, err := tx.Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ($1, $2, 'LEGION', $1, 'testing', 1, 'testing', 'A', 1)`, issue.key, issue.tree); err != nil {
						t.Fatalf("record %s: %v", issue.key, err)
					}
					// A handoff commit each clear empties, which shows the clear reached the issue.
					if _, err := tx.Exec(t.Context(), `insert into phases (issue, role, claim, handoff_commit, rounds, verdict)
						values ($1, 'tester', '', 'head', 0, '')`, issue.key); err != nil {
						t.Fatalf("record the tester's row of %s: %v", issue.key, err)
					}
				}
				// Runs that differ in every field: the root's third open, the child's fifth ended,
				// and the other tree's issue's second uncounted.
				for _, seed := range []struct {
					key   string
					count int
					agent claim.Token
					at    time.Time
					run   StepRun
				}{
					{"LEGION-1", 3, "legion-legion-legion-1-tester", at, RunOpen},
					{"LEGION-2", 5, "legion-legion-legion-2-tester", at.Add(time.Hour), RunEnded},
					{"LEGION-3", 2, "legion-legion-legion-3-tester", at.Add(2 * time.Hour), RunUncounted},
				} {
					for i := range seed.count {
						run := start(t, tx, seed.key, testing3, seed.agent, seed.at)
						if i < seed.count-1 || seed.run == RunEnded {
							end(t, tx, run.Ref)
						}
					}
					if seed.run == RunUncounted {
						if _, err := tx.Exec(t.Context(), `update step_starts set run = 'uncounted' where issue = $1 and run = 'open'`, seed.key); err != nil {
							t.Fatalf("mark %s uncounted: %v", seed.key, err)
						}
					}
				}
				runs := func() []string {
					t.Helper()
					var all []string
					for _, key := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
						all = append(all, runsOf(t, tx, key)...)
					}
					return all
				}
				before := runs()
				cleared := []string{"LEGION-1"}
				if clear == "the issue's" {
					if _, err := store.ClearGeneration(t.Context(), tx, Issue{Key: "LEGION-1", Tree: "LEGION-1"}, forgetNothing); err != nil {
						t.Fatalf("ClearGeneration: %v", err)
					}
				} else {
					if _, err := store.ClearTreeGeneration(t.Context(), tx, "LEGION-1", 0, forgetNothing); err != nil {
						t.Fatalf("ClearTreeGeneration: %v", err)
					}
					cleared = append(cleared, "LEGION-2")
				}
				rows, err := tx.Query(t.Context(), `select issue from phases where role = 'tester' and handoff_commit = '' order by issue`)
				if err != nil {
					t.Fatalf("read which issues the clear reached: %v", err)
				}
				reached, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read which issues the clear reached: %v", err)
				}
				if !reflect.DeepEqual(reached, cleared) {
					t.Fatalf("%s clear reached %v (their handoff commits emptied), want %v: a clear that reaches no issue proves nothing of the runs", clear, reached, cleared)
				}
				if after := runs(); !reflect.DeepEqual(after, before) || len(before) != 10 {
					t.Fatalf("the runs after %s clear = %q, want the ten as they stood: %q", clear, after, before)
				}
			})
		})
	}
}

// The roll forward of a rollback marks the latest run of each place of an issue the earlier
// release moved uncounted (store migration 20261117064152), the run open or ended at the rollback.
// It counted a run that is over, so the daemon's boot marks it ended and opens the run now there
// at the count after it (OpenUncountedStep), and the run it counted keeps its id. The end ends
// that run at that count, a second end writes nothing, and the next start counts on.
func TestTheBootOpensAnUncountedPlaceAtTheNextCount(t *testing.T) {
	for _, before := range []StepRun{RunOpen, RunEnded} {
		t.Run(string(before), func(t *testing.T) {
			st := migratedStore(t)
			store := NewStore()
			testing3 := StepPlace{Task: "default", Kind: "step", Place: 3}
			const tester claim.Token = "legion-legion-legion-1-tester"
			counted, later := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC), time.Date(2026, 11, 17, 2, 0, 0, 0, time.UTC)
			inTx(t, st, func(tx pgx.Tx) {
				end(t, tx, start(t, tx, "LEGION-1", testing3, tester, counted).Ref)
				second := start(t, tx, "LEGION-1", testing3, tester, counted)
				if before == RunEnded {
					end(t, tx, second.Ref)
				}
				if _, err := tx.Exec(t.Context(), `update step_starts set run = 'uncounted' where issue = 'LEGION-1' and starts = 2`); err != nil {
					t.Fatalf("mark the place's latest run uncounted as the roll forward does: %v", err)
				}
				if _, ended, err := store.EndRun(t.Context(), tx, second.Ref, ""); err != nil || ended {
					t.Fatalf("EndRun of the uncounted run before the boot = %t, %v; want no run ended", ended, err)
				}
				opened, err := store.OpenUncountedStep(t.Context(), tx, second.Ref.Task(), TaskPlace{Kind: testing3.Kind, Position: testing3.Place}, runStart(testing3, tester, later))
				if err != nil || !opened {
					t.Fatalf("OpenUncountedStep of the uncounted place = %t, %v; want its run opened", opened, err)
				}
				if got := runsOf(t, tx, "LEGION-1"); !reflect.DeepEqual(got, []string{"step 3 1 ended", "step 3 2 ended", "step 3 3 open"}) {
					t.Fatalf("the runs after the open = %q, want the uncounted run ended and the third open", got)
				}
				run, ran, err := store.LatestRun(t.Context(), tx, "LEGION-1", testing3)
				if err != nil || !ran || run.Ref.Starts() != 3 || run.Claim != tester || !run.StartedAt.Equal(later) || run.Mark != RunOpen {
					t.Fatalf("LatestRun after the open = %+v, %t, %v; want the third count, its start, open", run, ran, err)
				}
				end(t, tx, run.Ref)
				if _, ended, err := store.EndRun(t.Context(), tx, run.Ref, ""); err != nil || ended {
					t.Fatalf("a second end of that run = %t, %v; want none", ended, err)
				}
				if next := start(t, tx, "LEGION-1", testing3, tester, later); next.Ref.Starts() != 4 {
					t.Fatalf("the next start = %+v; want the count 4", next.Ref)
				}
			})
		})
	}
}

// A run names the plan in force at its generation, the branch of its task and the pull request of
// that branch: a start reads each where it inserts the run, the task's branch, else the issue's,
// and a write of a pull request names it on each open run of its branch at the issue's generation,
// and on no ended run, no run of another branch and no run of another generation.
func TestARunNamesItsPlanItsBranchAndItsPullRequest(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	put := func(tx pgx.Tx, branch string, number int) {
		t.Helper()
		if err := store.PutPullRequest(t.Context(), tx, PullRequest{Issue: "LEGION-1", Repo: "sjawhar/legion", Number: number, Branch: branch,
			HeadSHA: "head", State: PullRequestOpen, MergeState: MergeStateClean, Failing: []string{}}); err != nil {
			t.Fatalf("put the pull request on %s: %v", branch, err)
		}
	}
	pullRequest := func(tx pgx.Tx, ref StepRef) *RunPullRequest {
		t.Helper()
		run, ran, err := store.LatestRun(t.Context(), tx, ref.Issue(), ref.Place())
		if err != nil || !ran {
			t.Fatalf("LatestRun of %+v = %t, %v", ref, ran, err)
		}
		return run.PullRequest
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-1', 'LEGION-1', 'LEGION', 'a plan', 'implementing', 2, 'in_progress', 'A', 1);
			insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
				('LEGION-1', 2, 1, 'owner', 'doc', 'giver', now()), ('LEGION-1', 2, 3, 'owner', 'doc', 'giver', now());
			insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch) values
				('LEGION-1', 2, 'a', 3, 'a', 'running', 'legion/LEGION-1.a'), ('LEGION-1', 2, 'b', 3, 'b', 'running', '')`); err != nil {
			t.Fatalf("give LEGION-1 a plan: %v", err)
		}
		at2 := runStart(StepPlace{}, "legion-legion-legion-1-implementer", at)
		ofA, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 2, "a"), TaskPlace{Kind: PlaceStep, Position: 1}, at2)
		if err != nil {
			t.Fatalf("start task a: %v", err)
		}
		if ofA.PlanArtifact != "doc" || ofA.PlanVersion != 3 || ofA.Branch != "legion/LEGION-1.a" || ofA.PullRequest != nil {
			t.Fatalf("the run of task a = %+v; want version 3 of doc, the task's branch and no pull request", ofA)
		}
		ofB, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 2, "b"), TaskPlace{Kind: PlaceStep, Position: 1}, at2)
		if err != nil || ofB.Branch != "legion/LEGION-1" {
			t.Fatalf("the run of task b = %+v, %v; want the issue's branch", ofB, err)
		}
		ended, err := store.StartRun(t.Context(), tx, ofA.Ref.Task(), TaskPlace{Kind: PlaceStep, Position: 2}, at2)
		if err != nil {
			t.Fatalf("start task a's second step: %v", err)
		}
		end(t, tx, ended.Ref)
		if _, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 1, "a"), TaskPlace{Kind: PlaceStep, Position: 3}, at2); err != nil {
			t.Fatalf("start a run of generation 1: %v", err)
		}
		put(tx, "legion/LEGION-1.a", 7)
		if got := pullRequest(tx, ofA.Ref); got == nil || *got != (RunPullRequest{Repo: "sjawhar/legion", Number: 7}) {
			t.Fatalf("task a's open run names %+v, want #7", got)
		}
		for _, other := range []StepRef{ofB.Ref, ended.Ref} {
			if got := pullRequest(tx, other); got != nil {
				t.Fatalf("%+v names %+v, want no pull request: it is of another branch, or ended", other, got)
			}
		}
		var generation1 *int
		if err := tx.QueryRow(t.Context(), `select pr_number from step_starts where issue = 'LEGION-1' and generation = 1`).Scan(&generation1); err != nil || generation1 != nil {
			t.Fatalf("the run of generation 1 names #%v, %v; want none", generation1, err)
		}
		later, err := store.StartRun(t.Context(), tx, ofA.Ref.Task(), TaskPlace{Kind: PlaceStep, Position: 4}, at2)
		if err != nil || later.PullRequest == nil || later.PullRequest.Number != 7 {
			t.Fatalf("a start on the branch of a stored pull request = %+v, %v; want #7", later, err)
		}
	})
}

// everyRun is each row of step_starts with every column a write of a run can change, in the key's
// order.
func everyRun(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select to_jsonb(step_starts)::text
		from step_starts order by issue, generation, task, kind, place, starts`)
	if err != nil {
		t.Fatalf("read every run: %v", err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read every run: %v", err)
	}
	return runs
}

// zeroControlPlace and zeroControlClaim are the place and the claim of the control run the
// zero-identity tests start: an open run and its stored task, which every refusal leaves unchanged.
var zeroControlPlace = StepPlace{Task: "default", Kind: "step", Place: 3}

const zeroControlClaim claim.Token = "legion-legion-legion-1-tester"

// zeroIdentityControl starts the control run of the zero-identity tests at at and answers it, with
// a check that fails t, naming the call, where any run or the plan changed since.
func zeroIdentityControl(t *testing.T, tx pgx.Tx, at time.Time) (Run, func(name string)) {
	t.Helper()
	open := start(t, tx, "LEGION-1", zeroControlPlace, zeroControlClaim, at)
	before := everyRun(t, tx)
	planned := readPlan(t, tx, "LEGION-1", 1)
	return open, func(name string) {
		t.Helper()
		if after := everyRun(t, tx); !reflect.DeepEqual(after, before) {
			t.Fatalf("%s changed runs:\n%s\nwant:\n%s", name, strings.Join(after, "\n"), strings.Join(before, "\n"))
		}
		if after := readPlan(t, tx, "LEGION-1", 1); !reflect.DeepEqual(after, planned) {
			t.Fatalf("%s changed the plan: %+v, want %+v", name, after, planned)
		}
	}
}

// Every typed task operation refuses a TaskID no store read supplied, before SQL.
// The control is an open run and its stored task, which remain unchanged after every refusal.
// Removing an operation's zero-identity guard must fail its case, even for a read.
func TestAZeroTaskIDIsRefused(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		open, unchanged := zeroIdentityControl(t, tx, at)
		place := TaskPlace{Kind: zeroControlPlace.Kind, Position: zeroControlPlace.Place}
		for _, op := range []struct {
			name string
			call func(pgx.Tx) error
		}{
			{"StartRun", func(tx pgx.Tx) error {
				_, err := store.StartRun(t.Context(), tx, TaskID{}, place, runStart(zeroControlPlace, zeroControlClaim, at))
				return err
			}},
			{"OpenUncountedStep", func(tx pgx.Tx) error {
				_, err := store.OpenUncountedStep(t.Context(), tx, TaskID{}, place, runStart(zeroControlPlace, zeroControlClaim, at))
				return err
			}},
			{"MoveTask", func(tx pgx.Tx) error {
				return store.MoveTask(t.Context(), tx, TaskID{}, place, TaskRunning)
			}},
			{"StopTask", func(tx pgx.Tx) error {
				return store.StopTask(t.Context(), tx, TaskID{}, "stopped")
			}},
			{"HoldTask", func(tx pgx.Tx) error {
				return store.HoldTask(t.Context(), tx, TaskID{}, HoldEscalated)
			}},
			{"ReleaseTask", func(tx pgx.Tx) error {
				return store.ReleaseTask(t.Context(), tx, TaskID{})
			}},
			{"AssignTaskBranch", func(tx pgx.Tx) error {
				_, err := store.AssignTaskBranch(t.Context(), tx, TaskID{})
				return err
			}},
			{"MarkSignedOff", func(tx pgx.Tx) error {
				return store.MarkSignedOff(t.Context(), tx, TaskID{}, place)
			}},
			{"TakeSignOff", func(tx pgx.Tx) error {
				_, err := store.TakeSignOff(t.Context(), tx, TaskID{}, place)
				return err
			}},
			{"PullRequestOfTask", func(tx pgx.Tx) error {
				_, err := store.PullRequestOfTask(t.Context(), tx, TaskID{})
				return err
			}},
			{"PullRequestRowOfTask", func(tx pgx.Tx) error {
				_, err := store.PullRequestRowOfTask(t.Context(), tx, TaskID{})
				return err
			}},
			{"PullRequestOfLatestRun", func(tx pgx.Tx) error {
				_, _, err := store.PullRequestOfLatestRun(t.Context(), tx, TaskID{}, place)
				return err
			}},
			{"LatestRunPullRequest", func(tx pgx.Tx) error {
				_, _, err := store.LatestRunPullRequest(t.Context(), tx, TaskID{}, place)
				return err
			}},
			{"PullRequestRowOfLatestRun", func(tx pgx.Tx) error {
				_, _, err := store.PullRequestRowOfLatestRun(t.Context(), tx, TaskID{}, place)
				return err
			}},
		} {
			if err := op.call(tx); !errors.Is(err, errNoTask) {
				t.Fatalf("%s of the zero TaskID = %v, want it refused", op.name, err)
			}
			unchanged(op.name)
			// Attempted SQL on a nil transaction panics. Probe it after the diagnostic refusal
			// and unchanged-row checks, so a regressed guard fails by operation first.
			if err := op.call(nil); !errors.Is(err, errNoTask) {
				t.Fatalf("%s of the zero TaskID = %v, want the identity refused before SQL", op.name, err)
			}
		}
		if _, ended, err := store.EndRun(t.Context(), tx, open.Ref, ""); err != nil || !ended {
			t.Fatalf("EndRun of the open run = %t, %v; want it ended: the refusals are of the identities alone", ended, err)
		}
	})
}

// Every typed run operation refuses a StepRef no store read supplied, the zero StepRef and one of
// the zero TaskID, before SQL. The control is an open run and its stored task, which remain
// unchanged after every refusal. Removing an operation's zero-reference guard must fail its case,
// even for a read.
func TestAZeroStepRefIsRefused(t *testing.T) {
	st := migratedStore(t)
	store := NewStore()
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		open, unchanged := zeroIdentityControl(t, tx, at)
		noTask := open.Ref
		noTask.task = TaskID{}
		for _, ref := range []StepRef{{}, noTask} {
			for _, op := range []struct {
				name string
				call func(pgx.Tx) error
			}{
				{"Run", func(tx pgx.Tx) error {
					_, _, err := store.Run(t.Context(), tx, ref)
					return err
				}},
				{"EndRun", func(tx pgx.Tx) error {
					_, _, err := store.EndRun(t.Context(), tx, ref, "")
					return err
				}},
				{"KeepStartTotals", func(tx pgx.Tx) error {
					return store.KeepStartTotals(t.Context(), tx, ref, StartTotals{})
				}},
				{"GiveRunTask", func(tx pgx.Tx) error {
					return store.GiveRunTask(t.Context(), tx, ref, "given task")
				}},
				{"PullRequestOfRun", func(tx pgx.Tx) error {
					_, err := store.PullRequestOfRun(t.Context(), tx, ref)
					return err
				}},
				{"PullRequestRowOfRun", func(tx pgx.Tx) error {
					_, err := store.PullRequestRowOfRun(t.Context(), tx, ref)
					return err
				}},
				{"MarkOwnerStepTold", func(tx pgx.Tx) error {
					return store.MarkOwnerStepTold(t.Context(), tx, ref, OwnerTold{Launch: 1, Session: "owner-session"})
				}},
				{"MarkOwnerStepEnded", func(tx pgx.Tx) error {
					return store.MarkOwnerStepEnded(t.Context(), tx, ref, at)
				}},
				{"ForgetOwnerStepTold", func(tx pgx.Tx) error {
					return store.ForgetOwnerStepTold(t.Context(), tx, ref)
				}},
			} {
				if err := op.call(tx); !errors.Is(err, errNoRun) {
					t.Fatalf("%s of %+v = %v, want it refused", op.name, ref, err)
				}
				unchanged(op.name)
				// SQL on nil panics; the real-transaction probe above gives a diagnostic first.
				if err := op.call(nil); !errors.Is(err, errNoRun) {
					t.Fatalf("%s of %+v = %v, want the reference refused before SQL", op.name, ref, err)
				}
			}
		}
		if _, ended, err := store.EndRun(t.Context(), tx, open.Ref, ""); err != nil || !ended {
			t.Fatalf("EndRun of the open run = %t, %v; want it ended: the refusals are of the references alone", ended, err)
		}
	})
}

// A start keeps the commit its step starts at, and the end of its run keeps the commit it ends at.
// The next start of the place is a run of its own: it keeps its own start commit, and no end commit
// until its end. A start that names no commit keeps none.
func TestAStepStartKeepsItsCommits(t *testing.T) {
	const (
		startCommit = "1111111111111111111111111111111111111111"
		endCommit   = "2222222222222222222222222222222222222222"
	)
	st := migratedStore(t)
	store := NewStore()
	implementing1 := StepPlace{Task: "a", Kind: "step", Place: 1}
	const implementer claim.Token = "legion-legion-legion-1-implementer"
	at := time.Date(2026, 11, 23, 15, 0, 0, 0, time.UTC)
	// kept is what a run keeps of its start and its end: its count, its claim, its moment, where it
	// stands and its two commits.
	type kept struct {
		starts     int64
		claim      claim.Token
		at         time.Time
		mark       StepRun
		start, end string
	}
	keptOf := func(run Run) kept {
		return kept{starts: run.Ref.Starts(), claim: run.Claim, at: run.StartedAt, mark: run.Mark, start: run.StartCommit, end: run.EndCommit}
	}
	begin := func(tx pgx.Tx, commit *string) Run {
		t.Helper()
		run, err := store.StartRun(t.Context(), tx, runTask(t, tx, "LEGION-1", 1, implementing1.Task),
			TaskPlace{Kind: implementing1.Kind, Position: implementing1.Place}, RunStart{Claim: implementer, StartedAt: at,
				Record: func(ref StepRef) StepRecord {
					return StepRecord{ID: fmt.Sprint(ref.Starts()), Task: "a", Step: 1, Kind: "step", Agent: string(implementer), StartedAt: &at,
						StartCommit: commit}
				}})
		if err != nil {
			t.Fatalf("StartRun: %v", err)
		}
		return run
	}
	read := func(tx pgx.Tx, ref StepRef) kept {
		t.Helper()
		run, found, err := store.Run(t.Context(), tx, ref)
		if err != nil || !found {
			t.Fatalf("Run of %+v = %t, %v; want the stored run", ref, found, err)
		}
		return keptOf(run)
	}
	inTx(t, st, func(tx pgx.Tx) {
		first := begin(tx, new(startCommit))
		want := kept{starts: 1, claim: implementer, at: at, mark: RunOpen, start: startCommit}
		if got := keptOf(first); got != want {
			t.Fatalf("StartRun = %+v; want %+v", got, want)
		}
		if got := read(tx, first.Ref); got != want {
			t.Fatalf("Run of the start = %+v; want %+v", got, want)
		}
		want.mark, want.end = RunEnded, endCommit
		if got, ended, err := store.EndRun(t.Context(), tx, first.Ref, endCommit); err != nil || !ended || keptOf(got) != want {
			t.Fatalf("EndRun of the run at %s = %+v, %t, %v; want %+v", endCommit, keptOf(got), ended, err, want)
		}
		if got := read(tx, first.Ref); got != want {
			t.Fatalf("Run of the ended run = %+v; want %+v", got, want)
		}
		next := begin(tx, nil)
		if got, want := read(tx, next.Ref), (kept{starts: 2, claim: implementer, at: at, mark: RunOpen}); got != want {
			t.Fatalf("Run of the next start, which names no commit = %+v; want %+v", got, want)
		}
		if got := read(tx, first.Ref); got != want {
			t.Fatalf("Run of the first run after the next start = %+v; want it as it ended: %+v", got, want)
		}
	})
}

// The narrow latest-run pull request reads distinguish a place with no run from a run that names
// none, including after that run ends and a pull request opens later on the branch. They read
// nothing at an unstarted place, fence the exact task generation and place, and keep the run
// present when its named pull request row is gone.
func TestTheLatestRunPullRequestReadsDistinguishNoRunFromNoPullRequest(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	ctx := t.Context()
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(planIssue)
		must(t, records.PutIssue(ctx, tx, issue))
		task := runTask(t, tx, issue.Key, issue.Generation, "a")
		branch, err := records.AssignTaskBranch(ctx, tx, task)
		must(t, err)
		place := TaskPlace{Kind: PlaceStep, Position: 1}
		check := func(why string, tx pgx.Tx, task TaskID, place TaskPlace, wantRun bool, wantNumber int) {
			t.Helper()
			for _, read := range []struct {
				name string
				read func(context.Context, pgx.Tx, TaskID, TaskPlace) (*PullRequest, bool, error)
			}{
				{"whole", records.PullRequestOfLatestRun},
				{"row", records.PullRequestRowOfLatestRun},
				{"identity", func(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*PullRequest, bool, error) {
					named, ran, err := records.LatestRunPullRequest(ctx, tx, task, place)
					if named == nil {
						return nil, ran, err
					}
					return &PullRequest{Repo: named.Repo, Number: named.Number}, ran, err
				}},
			} {
				pr, ran, err := read.read(ctx, tx, task, place)
				if err != nil || ran != wantRun || (pr == nil) != (wantNumber == 0) ||
					pr != nil && (pr.Number != wantNumber || !strings.EqualFold(pr.Repo, issue.Repo)) {
					t.Fatalf("%s, %s read = %+v, ran %t, %v; want #%d, ran %t",
						why, read.name, pr, ran, err, wantNumber, wantRun)
				}
			}
		}
		check("unstarted place reads nothing", nil, task, TaskPlace{}, false, 0)
		check("before the first run", tx, task, place, false, 0)
		start := runStart(place.StepPlace("a"), "legion-legion-legion-208-implementer", planGivenAt)
		unnamed, err := records.StartRun(ctx, tx, task, place, start)
		must(t, err)
		check("open run naming none", tx, task, place, true, 0)
		end(t, tx, unnamed.Ref)
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 41,
			Branch: branch, Base: issue.DefaultBranch, State: PullRequestOpen, HeadSHA: "head-41", Failing: []string{}}))
		check("ended unnamed run does not take a later row", tx, task, place, true, 0)
		named, err := records.StartRun(ctx, tx, task, place, start)
		must(t, err)
		check("open named run", tx, task, place, true, 41)
		end(t, tx, named.Ref)
		check("ended named run", tx, task, place, true, 41)
		check("another place has no run", tx, task, TaskPlace{Kind: PlaceStep, Position: 2}, false, 0)
		earlier := runTask(t, tx, issue.Key, issue.Generation-1, "a")
		check("another generation has no run", tx, earlier, place, false, 0)
		_, err = tx.Exec(ctx, `delete from pull_requests where issue = $1 and number = 41`, issue.Key)
		must(t, err)
		// The identity is still stored on the run; only the row reads answer none.
		for _, read := range []func(context.Context, pgx.Tx, TaskID, TaskPlace) (*PullRequest, bool, error){
			records.PullRequestOfLatestRun, records.PullRequestRowOfLatestRun,
		} {
			if pr, ran, err := read(ctx, tx, task, place); err != nil || !ran || pr != nil {
				t.Fatalf("the run whose pull request row is gone = %+v, ran %t, %v; want no row, ran true", pr, ran, err)
			}
		}
		if kept, ran, err := records.LatestRunPullRequest(ctx, tx, task, place); err != nil || !ran || !kept.Names(issue.Repo, 41) {
			t.Fatalf("the run whose pull request row is gone keeps %+v, ran %t, %v; want the identity of #41", kept, ran, err)
		}
	})
}

// runDecision is a decided authorship decision of the tester's step at place 3, for the start
// after before, the place's highest count of starts before it (AuthorDecision.Starts).
func runDecision(before int64, fence string, at time.Time) *AuthorDecision {
	return &AuthorDecision{Position: 3, Starts: before, Candidate: "legion-legion-legion-1-tester", Fence: fence,
		DefaultCommit: "default-branch-commit", Verdict: AuthorshipNotAuthor,
		Reason: "claim ran no implementation of the attested tasks", DecidedAt: at}
}

// A start keeps its authorship decision and reason on the run it inserts, and every reader of a
// run answers it, the start's and the end's own answers among them. Two starts of one place keep
// their own decisions, while the task's column holds only the later hand-off (R24).
// One-site control in step_starts.go:
// old: 	run.Author, err = authorDecisionFrom(author)
// new: 	run.Author, err = authorDecisionFrom(nil)
// The reader assertion fails with "every run reader must answer the decision its start kept".
func TestEveryRunReaderAnswersTheDecisionItsStartKept(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	const issue = "LEGION-1"
	const tester claim.Token = "legion-legion-legion-1-tester"
	testing3 := StepPlace{Task: "default", Kind: PlaceStep, Place: 3}
	at := time.Date(2026, 12, 11, 14, 3, 45, 123456000, time.UTC)
	first, second := runDecision(0, "fence-one", at), runDecision(1, "fence-two", at.Add(time.Minute))
	want := map[StepRef]*AuthorDecision{}
	kept := func(name string, runs ...Run) {
		t.Helper()
		if len(runs) == 0 {
			t.Fatalf("%s answered no run", name)
		}
		for _, run := range runs {
			decision, ok := want[run.Ref]
			if !ok || !reflect.DeepEqual(run.Author, decision) {
				t.Fatalf("%s answered %+v with decision %+v: every run reader must answer the decision its start kept", name, run.Ref, run.Author)
			}
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		task := runTask(t, tx, issue, 1, testing3.Task)
		for i, decision := range []*AuthorDecision{first, second} {
			must(t, records.SetAuthorDecision(ctx, tx, issue, 1, testing3.Task, decision))
			start := runStart(testing3, tester, at.Add(time.Duration(i)*time.Hour))
			start.Author = decision
			run, err := records.StartRun(ctx, tx, task, TaskPlace{Kind: PlaceStep, Position: 3}, start)
			must(t, err)
			want[run.Ref] = decision
			kept("StartRun", run)
			if i == 0 {
				kept("EndRun", end(t, tx, run.Ref))
			}
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		for ref := range want {
			run, found, err := records.Run(ctx, tx, ref)
			if err != nil || !found {
				t.Fatalf("Run of %+v = %t, %v; want the stored run", ref, found, err)
			}
			kept("Run", run)
		}
		latest, found, err := records.LatestRun(ctx, tx, issue, testing3)
		if err != nil || !found {
			t.Fatalf("LatestRun = %t, %v; want the second run", found, err)
		}
		kept("LatestRun", latest)
		claimed, found, err := records.RunOfClaim(ctx, tx, issue, 1, tester)
		if err != nil || !found {
			t.Fatalf("RunOfClaim = %t, %v; want the open run", found, err)
		}
		kept("RunOfClaim", claimed)
		open, err := records.OpenRuns(ctx, tx, []string{issue})
		must(t, err)
		kept("OpenRuns", open...)
		latestRuns, err := records.Runs(ctx, tx, []string{issue})
		must(t, err)
		kept("Runs", latestRuns...)
		all, err := records.AllRuns(ctx, tx, issue)
		must(t, err)
		if len(all) != 2 {
			t.Fatalf("AllRuns = %+v; want both runs", all)
		}
		kept("AllRuns", all...)
		if got := taskOf(t, tx, issue, 1, testing3.Task).AuthorDecision; !reflect.DeepEqual(got, second) {
			t.Fatalf("the task's hand-off = %+v; the task column must hold only the later hand-off while each run keeps its own", got)
		}
	})
}

// A start refuses, before it writes, a decision that is not of the run it would insert: another
// position, a count other than the place's highest before this start, or a verdict that decides
// nothing. The refused start leaves no run, and the start with the run's own decision then
// inserts it (R24).
// One-site control in step_starts.go:
// old: 	if start.Author != nil && start.Author.Starts != starts-1 {
// new: 	if start.Author != nil && start.Author.Starts < 0 {
// The count assertion fails with "a decision of another start count must be refused with nothing written".
func TestAStartRefusesADecisionOfAnotherRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	const issue = "LEGION-1"
	const tester claim.Token = "legion-legion-legion-1-tester"
	testing3 := StepPlace{Task: "default", Kind: PlaceStep, Place: 3}
	at := time.Date(2026, 12, 11, 14, 3, 45, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		task := runTask(t, tx, issue, 1, testing3.Task)
		end(t, tx, start(t, tx, issue, testing3, tester, at).Ref)
		for _, refused := range []struct {
			name, refusal, message string
			change                 func(*AuthorDecision)
		}{
			{"another position", "names position 2", "a decision of another position must be refused with nothing written",
				func(d *AuthorDecision) { d.Position = 2 }},
			{"the new run's count", "names start count 2", "a decision of another start count must be refused with nothing written",
				func(d *AuthorDecision) { d.Starts = 2 }},
			{"an earlier count", "names start count 0", "a decision of another start count must be refused with nothing written",
				func(d *AuthorDecision) { d.Starts = 0 }},
			{"read_needed", "no decided verdict", "an undecided verdict must be refused with nothing written",
				func(d *AuthorDecision) { d.Verdict = AuthorshipReadNeeded }},
		} {
			decision := runDecision(1, "fence", at)
			refused.change(decision)
			attempt := runStart(testing3, tester, at.Add(time.Hour))
			attempt.Author = decision
			_, err := records.StartRun(ctx, tx, task, TaskPlace{Kind: PlaceStep, Position: 3}, attempt)
			if err == nil || !strings.Contains(err.Error(), refused.refusal) || !reflect.DeepEqual(runsOf(t, tx, issue), []string{"step 3 1 ended"}) {
				t.Fatalf("%s: StartRun = %v, runs %q: %s", refused.name, err, runsOf(t, tx, issue), refused.message)
			}
		}
		attempt := runStart(testing3, tester, at.Add(time.Hour))
		attempt.Author = runDecision(1, "fence", at)
		run, err := records.StartRun(ctx, tx, task, TaskPlace{Kind: PlaceStep, Position: 3}, attempt)
		if err != nil || run.Ref.Starts() != 2 || !reflect.DeepEqual(run.Author, attempt.Author) {
			t.Fatalf("the start with its own run's decision = %+v, %v; want the count 2 keeping %+v", run, err, attempt.Author)
		}
	})
}

// The boot's open of a run that no start of this release counted keeps no authorship decision:
// no read decided one for it, so a start that names one is refused with nothing written, and the
// run it opens reads none (R24).
// One-site control in step_starts.go:
// old: 		return false, fmt.Errorf("%s: the boot's open of an uncounted run keeps no authorship decision", describe)
// new: 		start.Author = nil
// The refusal assertion fails with "the boot's open must refuse a decision with nothing written".
func TestTheBootsOpenOfAnUncountedRunKeepsNoDecision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	const issue = "LEGION-1"
	const tester claim.Token = "legion-legion-legion-1-tester"
	testing3 := StepPlace{Task: "default", Kind: PlaceStep, Place: 3}
	at := time.Date(2026, 12, 11, 14, 3, 45, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		task := runTask(t, tx, issue, 1, testing3.Task)
		boot := runStart(testing3, tester, at)
		boot.Author = runDecision(0, "fence", at)
		opened, err := records.OpenUncountedStep(ctx, tx, task, TaskPlace{Kind: PlaceStep, Position: 3}, boot)
		if err == nil || opened || !strings.Contains(err.Error(), "keeps no authorship decision") || len(runsOf(t, tx, issue)) != 0 {
			t.Fatalf("OpenUncountedStep with a decision = %t, %v, runs %q: the boot's open must refuse a decision with nothing written",
				opened, err, runsOf(t, tx, issue))
		}
		boot.Author = nil
		if opened, err := records.OpenUncountedStep(ctx, tx, task, TaskPlace{Kind: PlaceStep, Position: 3}, boot); err != nil || !opened {
			t.Fatalf("OpenUncountedStep = %t, %v; want the run opened at the count 0", opened, err)
		}
		run, found, err := records.LatestRun(ctx, tx, issue, testing3)
		var stored bool
		must(t, tx.QueryRow(ctx, `select author_decision is null from step_starts where issue = $1`, issue).Scan(&stored))
		if err != nil || !found || run.Ref.Starts() != 0 || run.Author != nil || !stored {
			t.Fatalf("the opened run = %+v, %t, %v, null column %t; want the count 0 with no decision", run, found, err, stored)
		}
	})
}
