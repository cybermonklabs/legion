package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const a2RequestID = "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e"

func sessionRequested(runEpoch, modeEpoch int64) intake.SessionRequested {
	return intake.SessionRequested{Issue: "LEGION-208", Seq: 9, Request: engineevent.WorkSessionRequestedPayload{
		RunEpoch: runEpoch, Mode: dispatch.ModeA2, ModeEpoch: modeEpoch, RequestID: a2RequestID, RuntimeHandle: "rh-1",
		Role: "implementer", TaskID: "t1"}}
}

func TestASessionRequestOfTheIssuesRunAndModeQueuesOneStartOfItsOwnClaim(t *testing.T) {
	t.Parallel()
	a2 := dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA2, ModeEpoch: 2}
	for _, tc := range []struct {
		name   string
		issue  dispatch.EngineState
		fact   intake.SessionRequested
		starts int
	}{
		{"the issue's run and mode epoch", a2, sessionRequested(1, 2), 1},
		{"an older mode epoch", a2, sessionRequested(1, 1), 0},
		{"an older run epoch", dispatch.EngineState{RunEpoch: 2, Mode: dispatch.ModeA2, ModeEpoch: 1}, sessionRequested(1, 2), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Repo: "sjawhar/legion", DefaultBranch: "main",
				GitHubRepo: "sjawhar/legion", Phase: phase.Planning, Status: "in_progress",
				DispatchStatus: "in_progress", Generation: 1, Engine: tc.issue})
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyOwned(t, pool, engine, "session-requested:"+tc.name, tc.fact)
			var starts []record.SuperviseRequest
			for _, row := range queuedRows(t, pool) {
				if start, ok := row.payload.(record.SuperviseRequest); ok && start.Request != nil {
					starts = append(starts, start)
				}
			}
			if len(starts) != tc.starts {
				t.Fatalf("queued %d request starts %#v, want %d", len(starts), starts, tc.starts)
			}
			if tc.starts == 0 {
				return
			}
			want, err := RequestClaim("legion", "LEGION-208", a2RequestID)
			if err != nil {
				t.Fatal(err)
			}
			if got := starts[0]; got.Claim != want || got.Role != claim.RoleImplementer || got.Request.ID != a2RequestID ||
				got.Request.RuntimeHandle != "rh-1" || got.Request.RunEpoch != 1 || got.Request.ModeEpoch != 2 {
				t.Fatalf("the start is %#v, want claim %s carrying the request", got, want)
			}
		})
	}
}

func TestAClaimsWaitEndsAtTheEventItNamesAndWakesItsSessionOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	a2 := dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA2, ModeEpoch: 2}
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Repo: "sjawhar/legion", DefaultBranch: "main",
		GitHubRepo: "sjawhar/legion", Phase: phase.Planning, Status: "in_progress",
		DispatchStatus: "in_progress", Generation: 1, Engine: a2})
	token, err := claim.NewToken("legion", "LEGION-208", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, 'ses-architect', '', 'idle', 0, 0, 0, 0)`, string(token))
		return err
	})
	engine := testEngine(config.DesignGateRootIssues, nil)
	at := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	declared := applyOwned(t, pool, engine, "wait-declared:w1", intake.WaitDeclared{Issue: "LEGION-208", Claim: token, Session: "ses-architect",
		ID: "6f1d1a6e-58f5-4c3e-9d58-0d7a7b1c2e3f", WaitingOn: "the implementer's report", WakeAt: at.Add(time.Hour), At: at,
		EndsOn: []string{engineevent.EventWorkObligationOpened}})
	if declared.Refusal != nil || declared.ClaimWait == nil {
		t.Fatalf("the declaration answered %+v, want a wait on the claim", declared)
	}
	wakes := func() int {
		t.Helper()
		n := 0
		for _, row := range queuedRows(t, pool) {
			if start, ok := row.payload.(record.SuperviseRequest); ok && start.Op == "start" && start.Role == claim.RoleArchitect &&
				start.WaitID == "6f1d1a6e-58f5-4c3e-9d58-0d7a7b1c2e3f" {
				n++
			}
		}
		return n
	}
	news := func(eventType string, seq int64) intake.EngineNews {
		return intake.EngineNews{Issue: "LEGION-208", Seq: seq, Type: eventType, ID: "x", Engine: a2}
	}
	applyOwned(t, pool, engine, "event:10", news(engineevent.EventPullRequestFinalized, 10))
	if got := wakes(); got != 0 {
		t.Fatalf("an event the wait does not name queued %d wakes, want none", got)
	}
	applyOwned(t, pool, engine, "event:11", news(engineevent.EventWorkObligationOpened, 11))
	applyOwned(t, pool, engine, "event:12", news(engineevent.EventWorkObligationOpened, 12))
	if got := wakes(); got != 1 {
		t.Fatalf("two events the wait names queued %d wakes, want one", got)
	}
}

func TestAnA2RootWhoseGateOpensGetsNoA1PlannerStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		engine   dispatch.EngineState
		planners int
	}{
		{"an A2 root", dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA2, ModeEpoch: 2}, 0},
		{"control: an A1 root", dispatch.EngineState{}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedGatedTree(t, pool)
			seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4)})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().PutIssueEngine(t.Context(), tx, gatedRoot, tc.engine)
				return err
			})
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				root, err := record.NewStore().Issue(ctx, tx, gatedRoot)
				if err != nil {
					return err
				}
				return engine.StartFirstPhase(ctx, tx, *root, nil)
			})
			queued := queuedRows(t, pool)
			plans := 0
			for _, row := range queued {
				if _, ok := row.payload.(record.PlanRecord); ok {
					plans++
				}
			}
			if got := startsOf(queued, claim.RolePlanner); len(got) != tc.planners || plans != tc.planners {
				t.Fatalf("the open gate queued %d planner starts and %d default plans, want %d of each", len(got), plans, tc.planners)
			}
		})
	}
}

func TestAnA2ArchitectStartsWithCustodyAndNoA1Task(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Repo: "sjawhar/legion", DefaultBranch: "main",
		GitHubRepo: "sjawhar/legion", Phase: phase.Planning, Status: "in_progress", DispatchStatus: "in_progress", Generation: 1,
		Engine: dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA2, ModeEpoch: 2}}
	seedIssue(t, pool, issue)
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error { return engine.startArchitect(ctx, tx, issue, false) })
	queued := queuedRows(t, pool)
	architect := startsOf(queued, claim.RoleArchitect)
	if len(architect) != 1 {
		t.Fatalf("queued %d architect starts, want one", len(architect))
	}
	if start := queued[architect[0]].payload.(record.SuperviseRequest); !strings.Contains(start.Task, "custody of LEGION-208 in A2") || start.Phase != "" {
		t.Fatalf("the architect's start is %#v, want the A2 custody task and no phase", start)
	}
}
