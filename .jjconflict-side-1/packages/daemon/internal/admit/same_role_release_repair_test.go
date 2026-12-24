package admit

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestRepairsAndRetryLeaveACancelledSameRoleTaskAlone(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"admission owes the entry", "boot resumes the claim", "retry after boot"} {
		for _, stale := range []string{"a", "b"} {
			t.Run(boundary+"/cancelled "+stale, func(t *testing.T) {
				pool := migratedPool(t)
				state, source := supervise.StateIdle, supervise.SuspendSource("")
				if boundary == "boot resumes the claim" {
					state, source = supervise.StateSuspended, supervise.SuspendedByDaemon
				}
				a, b := twoReviewerSteps(t, pool, state, source, false)
				dead, live, liveToken, entry := a, "b", b, int64(5)
				if stale == "b" {
					dead, live, liveToken, entry = b, "a", a, 3
					if _, err := pool.Exec(t.Context(), `update claims set state = $2, suspended_by = $3 where token = $1`, a, state, source); err != nil {
						t.Fatal(err)
					}
				}
				markGivenEntry(t, pool, dead, 0)
				markGivenEntry(t, pool, liveToken, 0)
				inTx(t, pool, func(tx pgx.Tx) {
					ctx, records := t.Context(), record.NewStore()
					run, found, err := records.RunOfClaim(ctx, tx, twoStepsKey, 1, dead)
					if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Place() != (record.StepPlace{Task: stale, Kind: record.PlaceStep, Place: 2}) {
						t.Fatalf("stale claim's starting run = %+v (found %t, err %v); want %s/2 open", run, found, err, stale)
					}
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						t.Fatal(err)
					}
					if err := records.StopTask(ctx, tx, run.Ref.Task(), "cancelled after queueing"); err != nil {
						t.Fatal(err)
					}
					active, found, err := records.RunOfClaim(ctx, tx, twoStepsKey, 1, liveToken)
					if err != nil || !found || active.Mark != record.RunOpen || active.Entry.Entry != entry || active.Role != claim.RoleReviewer ||
						active.Ref.Place() != (record.StepPlace{Task: live, Kind: record.PlaceStep, Place: 2}) {
						t.Fatalf("live claim's run = %+v (found %t, err %v); want %s/2 at entry %d", active, found, err, live, entry)
					}
				})
				engine := twoStepsEngine()
				if boundary == "admission owes the entry" {
					tick(t, pool, quiet(t, 2), "same-role-after-cancellation")
				} else {
					if boot, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil || boot.Refusal != nil {
						t.Fatalf("boot: %+v, %v", boot, err)
					}
					if boundary == "retry after boot" {
						if got := reviewerStartsOf(t, pool); len(got) != 0 {
							t.Fatalf("boot queued %q for idle claims; want no starts before the explicit retry", got)
						}
						retry := func(id string, token claim.Token) intake.Result {
							result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", id, intake.RestartPhase{Issue: twoStepsKey, Role: claim.RoleReviewer, Claim: token}, engine)
							if err != nil {
								t.Fatalf("retry %s: %v", token, err)
							}
							return result
						}
						retry("retry-cancelled-claim", dead)
						if got := reviewerStartsOf(t, pool); len(got) != 0 {
							t.Errorf("the cancelled claim's retry queued %q; want no starts", got)
						}
						if got := retry("retry-live-claim", liveToken); got.Refusal != nil {
							t.Fatalf("live claim's retry was refused: %+v", got.Refusal)
						}
					}
				}
				starts := roleStarts(t, pool, twoStepsKey, claim.RoleReviewer)
				if len(starts) != 1 {
					t.Fatalf("%s queued %q; want one start for %s", boundary, reviewerStartsOf(t, pool), liveToken)
				}
				start := starts[0]
				token, err := start.ClaimOf("legion", twoStepsKey)
				if err != nil || token != liveToken || start.PlanTask != live || start.Phase != phase.Reviewing || start.Generation != 1 || start.Entry != entry ||
					start.Task == "" || boundary != "retry after boot" && !strings.Contains(start.Task, "Review "+live+".") {
					t.Fatalf("%s queued %+v to %s (%v); want %s/2 on %s in reviewing at generation 1 entry %d", boundary, start, token, err, live, liveToken, entry)
				}
			})
		}
	}
}

func TestBootRepairsTheOpenTerminalWorkerNotTheIssueDisplayPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind string
		at   phase.Phase
		role claim.Role
	}{
		{record.PlaceRetro, phase.Retro, claim.RoleImplementer},
		{record.PlaceMerge, phase.Merging, claim.RoleMerger},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			pool := migratedPool(t)
			_, old := twoReviewerSteps(t, pool, supervise.StateIdle, "", false)
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			worker := agentToken(t, twoStepsKey, "terminal-worker-b")
			putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, worker, tc.role, 1, supervise.StateSuspended, supervise.SuspendedByDaemon)
			const work = "Finish B's terminal step."
			inTx(t, pool, func(tx pgx.Tx) {
				ctx, records := t.Context(), record.NewStore()
				run, found, err := records.RunOfClaim(ctx, tx, twoStepsKey, 1, old)
				if err != nil || !found {
					t.Fatalf("find b's prior reviewer run: found %t, %v", found, err)
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					t.Fatal(err)
				}
				p, err := records.Plan(ctx, tx, twoStepsKey, 1)
				if err != nil || p == nil {
					t.Fatalf("read b's plan = %+v, %v", p, err)
				}
				v := p.Version
				v.Version++
				var steps []record.PlanStep
				for i := range p.Tasks {
					row := &p.Tasks[i]
					row.PlanVersion = v.Version
					if row.Task == "b" {
						row.Needs, row.Merges = []string{"a", "c"}, true
					}
					if row.Task == "c" {
						row.Needs, row.Merges = nil, false
					}
					steps = append(steps, p.Steps[row.Task]...)
				}
				if err := records.PutPlan(ctx, tx, v, p.Tasks, steps); err != nil {
					t.Fatal(err)
				}
				place := record.TaskPlace{Kind: tc.kind}
				task := storedTaskID(t, tx, records, twoStepsKey, 1, "b")
				if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
					t.Fatal(err)
				}
				startStepRun(t, tx, records, twoStepsKey, 1, "b", place, worker, record.RunEntry{Entry: 7, Task: work}, fixedNow)
				issue, err := records.Issue(ctx, tx, twoStepsKey)
				if err != nil || issue == nil || issue.Phase != phase.Reviewing || !issue.RunsAt(tc.at, tc.role) {
					t.Fatalf("issue = %+v, %v; want a's reviewing display beside b's open %s", issue, err, tc.at)
				}
			})
			engine := twoStepsEngine()
			if got, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil || got.Refusal != nil {
				t.Fatalf("boot: %+v, %v", got, err)
			}
			starts := roleStarts(t, pool, twoStepsKey, tc.role)
			if len(starts) != 1 {
				t.Fatalf("boot queued %+v; want one start for b's %s", starts, tc.at)
			}
			start := starts[0]
			token, err := start.ClaimOf(project, twoStepsKey)
			if err != nil || token != worker || start.PlanTask != "b" || start.Phase != tc.at || start.Generation != 1 || start.Entry != 7 ||
				!strings.Contains(start.Task, work) {
				t.Fatalf("boot queued %+v to %s (%v); want b's %s, generation 1, entry 7, on %s", start, token, err, tc.at, worker)
			}
		})
	}
}
