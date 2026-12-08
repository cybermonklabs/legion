package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The role's one backstop belongs to the claim that works its step (roleWorkerTx): a release
// of a pod whose implementer role holds two released claims — the role's own and a numbered agent
// `…-implementer-2` that works the step — arms one backstop, for the
// worker alone (armBackstops reads the worker, so the second released claim arms none). A suspend
// of the role's own claim takes its release over and keeps the backstop, since the own claim is not
// the worker (takeOverRelease, store's CancelPodBackstopsOf); a suspend of the numbered agent, the
// step's worker, drops it. The two suspends are each other's control.
func TestTheRolesBackstopIsTheStepWorkersAndASuspendOfTheOtherClaimKeepsIt(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	own := mustClaimToken(t, pauseIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, pauseIssue, claim.RoleImplementer)
	for _, token := range []claim.Token{own, numbered} {
		c := r.claim(claim.RoleImplementer, supervise.StateSuspended)
		c.Token, c.ServedEntry, c.GivenEntry = token, 1, 1
		r.putClaim(c)
	}
	// The implementer's actual run holds entry 1 and belongs to the numbered agent.
	held := seedEntryRun(t, r.pool, pauseIssue, claim.RoleImplementer, record.RunEntry{Entry: 1}, time.Now().UTC())
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := r.pauses.records
		if _, _, err := records.EndRun(ctx, tx, held.Ref); err != nil {
			return err
		}
		at, place := time.Now().UTC(), held.Ref.Place()
		_, err := records.StartRun(ctx, tx, held.Ref.Task(), record.TaskPlace{Kind: place.Kind, Position: place.Place},
			record.RunStart{Claim: numbered, StartedAt: at, Entry: held.Entry, Record: func(ref record.StepRef) record.StepRecord {
				kept := held.Kept
				kept.ID = workflow.StepID(pauseIssue, ref.Generation(), ref.Place(), ref.Starts())
				kept.Agent, kept.StartedAt = string(numbered), &at
				return kept
			}})
		return err
	}); err != nil {
		t.Fatalf("name the implementer's step for the numbered agent: %v", err)
	}
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion", backstop: time.Hour,
		now: time.Now, log: quietLogger()}
	issue, err := runner.issue(r.ctx, pauseIssue)
	if err != nil {
		t.Fatalf("read %s as the teardown does: %v", pauseIssue, err)
	}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatalf("arm the backstops of %s's release: %v", pauseIssue, err)
	}
	open := func() int {
		return r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = $2 and not fired`,
			pauseIssue, string(claim.RoleImplementer))
	}
	if open() != 1 {
		t.Fatalf("the release armed %d open implementer backstops, want one for the step's worker", open())
	}
	// A suspend of the role's own claim takes over its release but keeps the backstop: the own
	// claim is not the step's worker.
	runner.takeOverRelease(r.ctx, pauseIssue, own)
	if open() != 1 {
		t.Fatalf("a suspend of the own claim dropped the implementer backstop, want it kept: the worker is the numbered agent")
	}
	// A suspend of the numbered agent, the step's worker, drops it.
	runner.takeOverRelease(r.ctx, pauseIssue, numbered)
	if open() != 0 {
		t.Fatalf("a suspend of the numbered agent left the implementer backstop, want it dropped: it works the step")
	}
}

// A due backstop of a role whose step a numbered agent works wakes that agent (`…-implementer-2`),
// the step's worker, not the role's first released claim: podBackstopDue reads the worker
// (record.Store.OpenRuns, store's ReleasedClaimOfToken), so the start its wake queues names the
// numbered agent. The pod holds two released claims of the implementer role; the release armed the
// backstop for the numbered agent, and its fire brings that claim back. The control is the plant
// that reads the role's first released claim by token, which wakes the role's own claim.
func TestADueBackstopWakesTheStepWorkerNotTheRolesFirstReleasedClaim(t *testing.T) {
	t.Parallel()
	w, pool, _ := wakeRuntime(t)
	ctx := context.Background()
	putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: pauseIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: pauseIssue, Title: "Workflow", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5})
	own := mustClaimToken(t, pauseIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, pauseIssue, claim.RoleImplementer)
	// Two released claims of the implementer role; the numbered agent works the step.
	for _, token := range []claim.Token{own, numbered} {
		if err := w.idleStore.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
			Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByReleased, Session: "ses-" + string(token)}); err != nil {
			t.Fatalf("store the released claim %s: %v", token, err)
		}
	}
	held := seedEntryRun(t, pool, pauseIssue, claim.RoleImplementer, record.RunEntry{Entry: 1}, time.Now().UTC())
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, _, err := records.EndRun(ctx, tx, held.Ref); err != nil {
			return err
		}
		at, place := time.Now().UTC(), held.Ref.Place()
		_, err := records.StartRun(ctx, tx, held.Ref.Task(), record.TaskPlace{Kind: place.Kind, Position: place.Place},
			record.RunStart{Claim: numbered, StartedAt: at, Entry: held.Entry, Record: func(ref record.StepRef) record.StepRecord {
				kept := held.Kept
				kept.ID = workflow.StepID(pauseIssue, ref.Generation(), ref.Place(), ref.Starts())
				kept.Agent, kept.StartedAt = string(numbered), &at
				return kept
			}})
		return err
	}); err != nil {
		t.Fatalf("name the implementer's step for the numbered agent: %v", err)
	}
	// A release recorded, then its backstop armed and due (ArmPodBackstop refuses one with no arm
	// time).
	woke := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	if _, _, err := w.idleStore.RecordPodRelease(ctx, store.PodRelease{Project: "legion", Issue: pauseIssue, Generation: 1,
		Roles: []string{string(claim.RoleImplementer)}, At: woke}); err != nil {
		t.Fatalf("record the pod's release: %v", err)
	}
	if err := w.idleStore.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: "legion", Issue: pauseIssue,
		Role: claim.RoleImplementer, ArmedAt: woke, DueAt: time.Now().UTC().Add(-time.Minute)}); err != nil {
		t.Fatalf("arm the backstop: %v", err)
	}
	podRecords, err := w.idleStore.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	records := projectRecords{Store: record.NewStore(), project: "LEGION", wake: w.wakeOutbox, log: quietLogger()}
	w.handlers = []intake.Handler{workflow.New(records, workflow.Config{Project: "LEGION", Pods: podRecords, Linger: time.Hour}, quietLogger())}

	w.fireDueBackstops(ctx, time.Now().UTC())

	woken := backstopWokeClaim(t, pool)
	if woken != numbered {
		t.Fatalf("the backstop's wake queued a start for %s, want the numbered agent %s that works the step", woken, numbered)
	}
}

// backstopWokeClaim is the one claim the backstop's wake queued a start for (the start row's claim
// as the executor reads it, record.SuperviseRequest.ClaimOf), failing the test where there is not
// exactly one such row.
func backstopWokeClaim(t *testing.T, pool *store.Pool) claim.Token {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload->>'wakeKind' = $2`, pauseIssue, string(pods.WakeBackstop))
	if err != nil {
		t.Fatalf("read the backstop's start rows: %v", err)
	}
	defer rows.Close()
	var tokens []claim.Token
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a start row: %v", err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("decode a start row: %v", err)
		}
		token, err := req.ClaimOf("legion", pauseIssue)
		if err != nil {
			t.Fatalf("read the claim of a start row: %v", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the backstop's start rows: %v", err)
	}
	if len(tokens) != 1 {
		t.Fatalf("the backstop's wake queued %d start rows, want one: %v", len(tokens), tokens)
	}
	return tokens[0]
}
