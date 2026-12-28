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
	for _, boundary := range []string{"retry after boot"} {
		for _, stale := range []string{"a", "b"} {
			t.Run(boundary+"/cancelled "+stale, func(t *testing.T) {
				pool := migratedPool(t)
				state := supervise.StateIdle
				if boundary == "boot resumes the claim" {
					state = supervise.StateQueued
				}
				a, b := twoReviewerSteps(t, pool, state, false)
				dead, live, liveToken, entry := a, "b", b, int64(5)
				if stale == "b" {
					dead, live, liveToken, entry = b, "a", a, 3
					if _, err := pool.Exec(t.Context(), `update claims set state = $2 where token = $1`, a, state); err != nil {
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
