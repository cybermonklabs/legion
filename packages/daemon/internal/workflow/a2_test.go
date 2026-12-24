package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func seedA2Architect(t *testing.T, pool *pgxpool.Pool, mode string, turnStart time.Time) claim.Token {
	t.Helper()
	engine := dispatch.EngineState{RunEpoch: 1, Mode: mode, ModeEpoch: 2}
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Repo: "sjawhar/legion", DefaultBranch: "main",
		GitHubRepo: "sjawhar/legion", Phase: phase.Admitted, Status: "in_progress", DispatchStatus: "in_progress", Generation: 1, Engine: engine,
		HandedOver: true, Rank: "T", LastDispatchSeq: 34})
	token, err := claim.NewToken("legion", "LEGION-208", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, last_turn_start)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, 'ses-architect', '', 'idle', 0, 0, 0, 0, $2)`, string(token), turnStart)
		if err != nil {
			return err
		}
		_, err = tx.Exec(t.Context(), `insert into claim_sessions (project, kind, name, claim) values ('legion', 'session', 'ses-architect', $1)`, string(token))
		return err
	})
	return token
}

func TestAVerifiedCloseOfAnA2RootIsNotSetBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mode   string
		closed bool
	}{
		{"an A2 root", dispatch.ModeA2, true},
		{"control: an A1 root", dispatch.ModeA1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedA2Architect(t, pool, tc.mode, time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyMirrored(t, pool, engine, "event:35", intake.DispatchIssue{Key: "LEGION-208", Seq: 35, Type: "issue.closed", Status: record.DoneStatus,
				Title: "LEGION-208", Rank: "T", HandedOver: true, ResolvedRepo: "sjawhar/legion", StatusChanged: true, ActorSession: "ses-architect",
				Engine: dispatch.EngineState{RunEpoch: 1, Mode: tc.mode, ModeEpoch: 2}})
			var setBacks int
			if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = 'LEGION-208' and kind = 'dispatch_status'
				and payload->>'kind' = $1`, string(record.ReassertStatusRow)).Scan(&setBacks); err != nil {
				t.Fatal(err)
			}
			got := issueRecord(t, pool, "LEGION-208")
			if closed := !record.InWorkflow(*got) && setBacks == 0; closed != tc.closed {
				t.Fatalf("after the architect's done on %s the daemon holds phase %s with %d set-backs; want the close to stand %t",
					tc.name, got.Phase, setBacks, tc.closed)
			}
		})
	}
}

func TestAClaimWaitDeclaredAfterTheEventItNamesEndsAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		turn  time.Time
		wakes int
	}{
		{"the event came in the session's turn", time.Date(2026, 9, 22, 23, 0, 0, 0, time.UTC), 1},
		{"control: the event came before the session's turn", time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			token := seedA2Architect(t, pool, dispatch.ModeA2, tc.turn)
			engine := testEngine(config.DesignGateRootIssues, nil)
			a2 := dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA2, ModeEpoch: 2}
			applyOwned(t, pool, engine, "event:26", intake.EngineNews{Issue: "LEGION-208", Seq: 26, Type: engineevent.EventPullRequestFinalized,
				ID: "acme/widgets#12", Engine: a2})
			at := time.Now().UTC()
			declared := applyOwned(t, pool, engine, "wait-declared:late", intake.WaitDeclared{Issue: "LEGION-208", Claim: token,
				Session: "ses-architect", ID: "late-wait", WaitingOn: "the merge", WakeAt: at.Add(12 * time.Hour), At: at,
				EndsOn: []string{engineevent.EventPullRequestFinalized}})
			if declared.Refusal != nil || declared.ClaimWait == nil {
				t.Fatalf("the declaration answered %+v, want the wait stored", declared)
			}
			wakes := 0
			for _, row := range queuedRows(t, pool) {
				if start, ok := row.payload.(record.SuperviseRequest); ok && start.Op == "start" && start.WaitID == "late-wait" {
					wakes++
				}
			}
			if wakes != tc.wakes {
				t.Fatalf("a wait declared after its event (%s) queued %d wakes, want %d", tc.name, wakes, tc.wakes)
			}
		})
	}
}

func TestAWokenClaimWaitIsTheCurrentWaitOfItsWakeAndAReplacedOneIsNot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	token := seedA2Architect(t, pool, dispatch.ModeA2, time.Date(2026, 9, 22, 23, 0, 0, 0, time.UTC))
	engine := testEngine(config.DesignGateRootIssues, nil)
	a2 := dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA2, ModeEpoch: 2}
	at := time.Now().UTC()
	declare := func(id string) {
		applyOwned(t, pool, engine, "wait-declared:"+id, intake.WaitDeclared{Issue: "LEGION-208", Claim: token, Session: "ses-architect",
			ID: id, WaitingOn: "a report", WakeAt: at.Add(time.Hour), At: at, EndsOn: []string{engineevent.EventWorkObligationOpened}})
	}
	current := func(id string) bool {
		t.Helper()
		var holds bool
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			holds, err = engine.WaitTaskCurrent(t.Context(), tx, supervise.Claim{Token: token, Issue: "LEGION-208", Session: "ses-architect"}, id)
			return err
		})
		return holds
	}
	declare("first")
	applyOwned(t, pool, engine, "event:40", intake.EngineNews{Issue: "LEGION-208", Seq: 40, Type: engineevent.EventWorkObligationOpened,
		ID: "o-1", Engine: a2})
	if !current("first") {
		t.Fatal("the wake of a claim wait its event ended is not current, so its delivery would be dropped as replaced")
	}
	declare("second")
	if current("first") {
		t.Fatal("the wake of a claim wait a later declaration replaced is still current")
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

func TestAPullRequestOnAnA2IssuesBranchIsNoA1PullRequestOfIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		mode  string
		owned bool
	}{
		{"an A2 root", dispatch.ModeA2, false},
		{"control: an A1 root", dispatch.ModeA1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedA2Architect(t, pool, tc.mode, time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))
			applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("opened", intake.PullRequestOpened{
				Repo: "sjawhar/legion", Number: 42, Branch: claim.IssueBranch("LEGION-208"), Base: "main", HeadSHA: "head",
				UpdatedAt: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)})
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); (pr != nil && pr.Issue == "LEGION-208") != tc.owned {
				t.Fatalf("the daemon's pull request #42 on %s's branch = %+v, want it the issue's own %t", tc.name, pr, tc.owned)
			}
		})
	}
}
