package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const mergerAskedAtEntryText = "workflow: a merge forward still owed is asked again at the move into merging"

var mergersOwedAsk = record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: owedAskHead, Base: "main",
	Phase: phase.Merging, PullRequest: 86, Why: record.ConflictMergeNext}

func askOwedInRetro(t *testing.T) (*outbox, *supervisor, *store.Pool, *holderPublisher, *workflow.Engine, *syncBuffer) {
	t.Helper()
	publisher := &holderPublisher{}
	asked := record.MergeForward{Head: owedAskHead, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
		Why: record.ConflictMergeNext, AskedAt: time.Now()}
	runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Retro, workflow.PhaseStatus(phase.Retro), record.PullRequestOpen, &asked)
	trees, ok := runner.trees.(*store.Store)
	if !ok {
		t.Fatalf("the runner's trees are a %T, want the store the move reads the merger's claim from", runner.trees)
	}
	sup.deps.Store = trees
	logs := &syncBuffer{}
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, slog.New(slog.NewJSONHandler(logs, nil)), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer,
			Claim: mustClaimToken(t, "LEGION-208", claim.RoleImplementer)})
	}); err != nil {
		t.Fatalf("record the implementer's retro phase of LEGION-208: %v", err)
	}
	publisher.setAbsent(architectTopic(t, "LEGION-208"))
	return runner, sup, pool, publisher, engine, logs
}

func storedMergerClaim(t *testing.T, pool *store.Pool) (uint64, supervise.ClaimState) {
	t.Helper()
	var launch uint64
	var state supervise.ClaimState
	if err := pool.QueryRow(context.Background(), `select generation, state from claims where token = $1`,
		string(mustClaimToken(t, "LEGION-208", claim.RoleMerger))).Scan(&launch, &state); err != nil {
		t.Fatalf("read the merger's stored claim: %v", err)
	}
	return launch, state
}

func retroCompletes(t *testing.T, pool *store.Pool, engine *workflow.Engine) {
	t.Helper()
	result, err := complete(t, context.Background(), pool, "retro-LEGION-208", intake.HandoffComplete{Generation: 1,
		Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: mustClaimToken(t, "LEGION-208", claim.RoleImplementer),
		Summary: "retro done", Commit: owedAskHead}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply retro's completion = %+v, %v; want it taken", result.Refusal, err)
	}
	issue := readIssue(t, pool, "LEGION-208")
	if issue == nil {
		t.Fatal("after retro's completion the record holds no LEGION-208")
	}
	if issue.Phase != phase.Merging {
		t.Fatalf("after retro's completion LEGION-208 is in %s, want merging", issue.Phase)
	}
}

// The merger's ask of the head is owed again at the move into merging by retro's completion, and
// the record names no launch it was told at. The merger that has been ready at its launch since
// before the move, whose ready came in retro and sent nothing, is told the ask once at the move,
// by a row the executor delivers to that launch's session, and the workflow logs the send with
// that launch. A released merger is woken by the move's row, and its woken launch, which comes
// ready while that row is still queued, is told the ask once by that row: the ready sends no
// second one.
func TestTheMoveIntoMergingTellsTheMergersLaunchTheAskItOwes(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleMerger)

	t.Run("a merger at its launch", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		runner, sup, pool, publisher, engine, logs := askOwedInRetro(t)
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleMerger, State: supervise.StateQueued, Session: "ses-merger", SessionFile: t.TempDir() + "/session.jsonl"}, "")
		if err != nil {
			t.Fatalf("create the merger's claim: %v", err)
		}
		sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatalf("launch the merger: %v", err)
		}
		comesUp(t, machine, true)
		if launch, state := storedMergerClaim(t, pool); launch != 1 || state != supervise.StateReady {
			t.Fatalf("before the move the store holds the merger %s at launch %d, want it ready at launch 1", state, launch)
		}
		publisher.holdBy(func() string { return machine.View().Claim.Session })

		retroCompletes(t, pool, engine)
		drainAt(t, runner, 0, "the attempts after the move into merging")
		drainAt(t, runner, 10*time.Minute, "a later attempt")
		askToldOnce(t, pool, publisher, mergersOwedAsk, 1)
		asked := loggedMessages(t, logs.String(), mergerAskedAtEntryText)
		if len(asked) != 1 || asked[0]["launch"] != float64(1) {
			t.Fatalf("the engine logged %v, want one %q line naming launch 1", asked, mergerAskedAtEntryText)
		}
	})

	t.Run("a released merger the ask wakes", func(t *testing.T) {
		t.Parallel()
		runner, sup, pool, publisher, engine, _ := askOwedInRetro(t)
		machine := releasedClaim(t, sup, claim.RoleMerger)
		if launch, state := storedMergerClaim(t, pool); launch != 1 || state != supervise.StateSuspended {
			t.Fatalf("before the move the store holds the merger %s at launch %d, want it released at launch 1", state, launch)
		}

		retroCompletes(t, pool, engine)
		drainAt(t, runner, 0, "the attempts after the move into merging")
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		if held := machine.Claim(); held.Released() || held.Generation < 2 {
			t.Fatalf("after the move's attempts the merger is %s at launch %d, want it woken into a new launch", held.State, held.Generation)
		}
		sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
		comesUp(t, machine, true)
		publisher.holdBy(func() string { return machine.View().Claim.Session })
		drainAt(t, runner, 10*time.Minute, "the attempt once the woken session holds the role")
		drainAt(t, runner, 20*time.Minute, "a later attempt")
		askToldOnce(t, pool, publisher, mergersOwedAsk, machine.Claim().Generation)
	})
}
