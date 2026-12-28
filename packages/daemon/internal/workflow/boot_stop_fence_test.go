package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type fenceStart struct {
	row     int64
	request record.SuperviseRequest
}

func fenceStartsOf(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role) []fenceStart {
	t.Helper()
	var starts []fenceStart
	for _, row := range issueOutboxOf(t, pool, issue, "supervise") {
		if request := decodeSupervise(t, row); string(request.Op) == "start" && request.Role == role {
			starts = append(starts, fenceStart{row: row.id, request: request})
		}
	}
	return starts
}

func startRowIDs(starts []fenceStart) []int64 {
	rows := make([]int64, 0, len(starts))
	for _, start := range starts {
		rows = append(rows, start.row)
	}
	return rows
}

func stopAboveEveryRow(t *testing.T, pool *pgxpool.Pool, token claim.Token) int64 {
	t.Helper()
	var stop int64
	if err := pool.QueryRow(t.Context(), `update claims set stopped_start_row = nextval(pg_get_serial_sequence('outbox', 'id'))
		where token = $1 returning stopped_start_row`, string(token)).Scan(&stop); err != nil {
		t.Fatalf("record a stop of %s above every outbox row: %v", token, err)
	}
	return stop
}

func stoppedStartRowOf(t *testing.T, pool *pgxpool.Pool, token claim.Token) int64 {
	t.Helper()
	var stop int64
	if err := pool.QueryRow(t.Context(), `select stopped_start_row from claims where token = $1`, string(token)).Scan(&stop); err != nil {
		t.Fatalf("read the stop row of %s: %v", token, err)
	}
	return stop
}

func seedQueuedRoleClaim(t *testing.T, pool *pgxpool.Pool, tree, issue string, role claim.Role, token claim.Token) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, $4, 1, $5, '/sessions/ses.jsonl', 'queued', 0, 0, 0, 0)`,
		string(token), tree, issue, string(role), "ses-"+string(token)); err != nil {
		t.Fatalf("seed the queued %s claim %s: %v", role, token, err)
	}
}

func seedQueuedPhaseOwner(t *testing.T, pool *pgxpool.Pool) claim.Token {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: entryIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true},
		phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
	token, err := claim.NewToken("legion", entryIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	seedEntryRow(t, pool, claim.RoleImplementer, token)
	seedQueuedRoleClaim(t, pool, entryIssue, entryIssue, claim.RoleImplementer, token)
	seedGivenEntry(t, pool, token, seededEntry)
	return token
}

func queueImplementerStart(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(entryIssue, record.SuperviseRequest{Op: "start", Tree: entryIssue, Role: claim.RoleImplementer,
			Task: seededEntryTask, Generation: 1, Phase: phase.Implementing, Entry: seededEntry}, time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(t.Context(), tx, row)
	})
}

func endPause(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var pause int64
	if err := pool.QueryRow(t.Context(), `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session, holds_controller)
		values ('LEGION', now() - interval '1 minute', 'operator', 'test pause', now(), 'operator', '', true) returning id`).Scan(&pause); err != nil {
		t.Fatalf("record the ended pause: %v", err)
	}
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "pause", "project-resumed:LEGION:1", intake.ProjectResumed{Pause: pause},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the pause's end: %v", err)
	}
}

func bootOnce(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
}

func TestNeitherTheBootNorAPausesEndStartsAQueuedPhaseOwnerAStopFenced(t *testing.T) {
	t.Parallel()
	for _, by := range []struct {
		name  string
		apply func(t *testing.T, pool *pgxpool.Pool)
	}{
		{name: "the boot", apply: bootOnce},
		{name: "a pause's end", apply: endPause},
	} {
		for _, tc := range []struct {
			name  string
			stop  bool
			later bool
		}{
			{name: "a stop fenced the claim", stop: true},
			{name: "a start was queued after the stop", stop: true, later: true},
			{name: "control: no stop"},
		} {
			t.Run(by.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				token := seedQueuedPhaseOwner(t, pool)
				var stop int64
				if tc.stop {
					stop = stopAboveEveryRow(t, pool, token)
				}
				var later []int64
				if tc.later {
					queueImplementerStart(t, pool)
					later = startRowIDs(fenceStartsOf(t, pool, entryIssue, claim.RoleImplementer))
					if len(later) != 1 || later[0] <= stop {
						t.Fatalf("the start queued after the stop at row %d is at rows %v, want one row above it", stop, later)
					}
				}

				by.apply(t, pool)

				starts := fenceStartsOf(t, pool, entryIssue, claim.RoleImplementer)
				if !tc.stop {
					if len(starts) != 1 || !starts[0].request.RuleResume {
						t.Fatalf("%s queued the starts %+v, want the one start it writes for the queued claim no stop fenced", by.name, starts)
					}
				} else if got := startRowIDs(starts); !slices.Equal(got, later) {
					t.Fatalf("%s left the claim the stop at row %d fenced the start rows %v, want %v: a row %s writes is no authority to lift the stop",
						by.name, stop, got, later, by.name)
				}
				if got := stoppedStartRowOf(t, pool, token); got != stop {
					t.Fatalf("the claim's stop row is %d after %s, want %d", got, by.name, stop)
				}
			})
		}
	}
}

func TestTheBootStartsNoClaimTheProjectReleaseStoppedThatAStopFenced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "a stop fenced the claim", stop: true},
		{name: "control: no stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := "LEGION-208"
			seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true},
				phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
			token := seedReleaseStopped(t, pool, root, claim.RoleArchitect, 0)
			var stop int64
			if tc.stop {
				stop = stopAboveEveryRow(t, pool, token)
			}

			bootOnce(t, pool)

			starts := fenceStartsOf(t, pool, root, claim.RoleArchitect)
			if want := map[bool]int{false: 1, true: 0}[tc.stop]; len(starts) != want {
				t.Fatalf("the boot queued the architect the project release stopped, with a stop at row %d, the start rows %v; want %d",
					stop, startRowIDs(starts), want)
			}
			if got := stoppedStartRowOf(t, pool, token); got != stop {
				t.Fatalf("the claim's stop row is %d after the boot, want %d", got, stop)
			}
		})
	}
}

func TestTheBootHandsBackNoRefusedStartOfAWorkerAStopFenced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "a stop fenced the worker", stop: true},
		{name: "control: no stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := listingModels("m-a", "m-b")
			root, refused := refusedCheckerAtStep2(t, pool)
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			worker, err := engine.TaskWorker(t.Context(), tx, issueOf(t, pool, engine, root.Key), "a", "checker")
			_ = tx.Rollback(t.Context())
			if err != nil {
				t.Fatalf("name the worker of task a's checker: %v", err)
			}
			seedQueuedRoleClaim(t, pool, root.Key, root.Key, "checker", worker)
			var stop int64
			if tc.stop {
				stop = stopAboveEveryRow(t, pool, worker)
			}

			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			if !tc.stop {
				assertRefusedStartHandedBack(t, pool, engine, root.Key, refused, root.Generation)
				return
			}
			if starts := fenceStartsOf(t, pool, root.Key, "checker"); len(starts) != 0 {
				t.Fatalf("the boot handed the refused start back to %s, which the stop at row %d fenced, as the start rows %v; want none",
					worker, stop, startRowIDs(starts))
			}
			if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{checkerRefused(2)}) {
				t.Fatalf("the start errors of %s = %q, want the refusal still standing", root.Key, errors)
			}
			if got := stoppedStartRowOf(t, pool, worker); got != stop {
				t.Fatalf("the worker's stop row is %d after the boot, want %d", got, stop)
			}
		})
	}
}

func checkerWorkerOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) claim.Token {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	worker, err := engine.TaskWorker(t.Context(), tx, issueOf(t, pool, engine, key), "a", "checker")
	_ = tx.Rollback(t.Context())
	if err != nil {
		t.Fatalf("name the worker of task a's checker: %v", err)
	}
	return worker
}

func stepReportsInABoot(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, summary, handoffRecord string) {
	t.Helper()
	bootBefore(t, pool, engine)
	ctx := context.WithValue(context.Background(), factRunsKey{}, &factRuns{boot: true, ends: map[runAt]StepEnd{}, closed: map[string]bool{},
		endedRuns: map[string]bool{}})
	id := string(role) + "-" + handoffRecord + "-" + summary + "-in-a-boot"
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: wakeTokenOf(t, key, role), Summary: summary, Commit: stepHead,
		HandoffRecord: handoffRecord, HandoffVersion: 1}
	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", id, fact, completion(pool, engine, id), engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("the %s's completion of %s in a boot's fact = %+v, %v; want it applied", role, key, result.Refusal, err)
	}
	factLeft(t, pool)
}

func TestTheBootHandsBackAStartOwedAfterTheStopOfItsWorkerAndRefusedForItsModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		report func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, summary, handoffRecord string)
		handed bool
	}{
		{name: "a completion after the stop owed it", report: stepReports, handed: true},
		{name: "a boot's fact after the stop owed it", report: stepReportsInABoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := listingModels("m-a", "m-b")
			root := stepRoot(t, pool, phase.Implementing)
			seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing"}, "implementer", "checker")
			worker := checkerWorkerOf(t, pool, engine, root.Key)
			seedQueuedRoleClaim(t, pool, root.Key, root.Key, "checker", worker)
			stop := stopAboveEveryRow(t, pool, worker)
			loseCheckersModel(t, pool, root.Key)
			tc.report(t, pool, lostChecker(), root.Key, claim.RoleImplementer, "built", "impl-1")
			assertStartRefused(t, pool, lostChecker(), root.Key, "checker", 2, 0, checkerRefused(2))
			seedTreeLifecycle(t, pool, root.Key)
			refused := *coreObligationControllerNotices(t, pool, root.Key)[0].Obligation

			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			if got := stoppedStartRowOf(t, pool, worker); got != stop {
				t.Fatalf("the worker's stop row is %d after the boot, want %d", got, stop)
			}
			starts := fenceStartsOf(t, pool, root.Key, "checker")
			if !tc.handed {
				if len(starts) != 0 {
					t.Fatalf("the boot handed the start a boot's fact owed back to %s, which the stop at row %d fenced, as the start rows %v; "+
						"want none: a row a boot writes is no authority to lift the stop", worker, stop, startRowIDs(starts))
				}
				if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{checkerRefused(2)}) {
					t.Fatalf("the start errors of %s = %q, want the refusal still standing", root.Key, errors)
				}
				return
			}
			if len(starts) != 1 || starts[0].row <= stop {
				t.Fatalf("the boot handed back to %s, which the stop at row %d fenced, the start rows %v; want one row above the stop: "+
					"the start was owed after the stop and only its model's loss held it back", worker, stop, startRowIDs(starts))
			}
			assertRefusedStartHandedBack(t, pool, engine, root.Key, refused, root.Generation)
		})
	}
}
