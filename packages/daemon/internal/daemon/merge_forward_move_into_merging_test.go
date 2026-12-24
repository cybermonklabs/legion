package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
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

func mergersStoredAsk(t *testing.T, pool *store.Pool, id int64) (message, key string) {
	t.Helper()
	message = supervise.MergingTask(mergersOwedAsk.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false), "LEGION-208", false)
	return message, heldKey(rowKey(t, pool, id), message)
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

func TestTheMoveIntoMergingTellsTheMergersLaunchTheAskItOwes(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	topic := notify.RoleTopicPrefix + string(token)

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
		id := mergeForwardRowID(t, pool)
		want, wantKey := mergersStoredAsk(t, pool, id)
		drainAt(t, runner, 0, "the attempts after the move into merging")
		attempts, stored := publisher.snapshot()
		live := machine.Claim()
		if len(stored) != 1 || stored[0].topic != topic || stored[0].message != want || stored[0].key != wantKey ||
			stored[0].holder != live.Session || live.Session == "" || !stored[0].keep {
			t.Fatalf("stored %+v, want the merger's ask with its rules under row %d's key for %q", stored, id, live.Session)
		}
		if before := recordedSentLaunch(t, pool); before != 0 || mergeForwardRowID(t, pool) != id {
			t.Fatalf("storage credited launch %d or replaced row %d before its take", before, id)
		}
		sessionsTakeDelivered(t, runner, stored, runner.now())
		drainAt(t, runner, 10*time.Minute, "a later attempt after the take")
		if later, _ := publisher.snapshot(); later != attempts {
			t.Fatalf("after the take there were %d publish attempts, want the same %d as before the take", later, attempts)
		}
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
		publisher.setAbsent(architectTopic(t, "LEGION-208"), topic)

		retroCompletes(t, pool, engine)
		id := mergeForwardRowID(t, pool)
		want, wantKey := mergersStoredAsk(t, pool, id)
		drainAt(t, runner, 0, "the attempts after the move into merging")
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		if held := machine.Claim(); !supervise.Unregistered(held.State) || held.Released() || held.Generation != 2 {
			t.Fatalf("after the move's attempts the merger is %s at launch %d, want launch 2 waiting to register", held.State, held.Generation)
		}
		if attempts, stored := publisher.snapshot(); attempts != 0 || len(stored) != 0 || mergeForwardRowID(t, pool) != id {
			t.Fatalf("before registration: %d attempts, stored %+v; want the original ask row %d waiting without a publish", attempts, stored, id)
		}
		sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
		comesUp(t, machine, true)
		publisher.setAbsent(architectTopic(t, "LEGION-208"))
		publisher.holdBy(func() string { return machine.View().Claim.Session })
		drainAt(t, runner, 10*time.Minute, "the woken session holds the role")
		attempts, stored := publisher.snapshot()
		live := machine.Claim()
		if attempts != 1 || len(stored) != 1 || stored[0].topic != topic || stored[0].message != want || stored[0].key != wantKey ||
			stored[0].holder != live.Session || live.Session == "" || !stored[0].keep || mergeForwardRowID(t, pool) != id {
			t.Fatalf("stored %+v after %d attempts; want one copy of row %d with the merger's rules still owed to launch 2's session %q", stored, attempts, id, live.Session)
		}
		if credited := recordedSentLaunch(t, pool); credited != 0 {
			t.Fatalf("storage credited launch %d before its take", credited)
		}
		sessionsTakeDelivered(t, runner, stored, runner.now())
		drainAt(t, runner, 20*time.Minute, "a later attempt after the take")
		if later, _ := publisher.snapshot(); later != attempts {
			t.Fatalf("published %d times after the take; want only the original publish", later)
		}
		askToldOnce(t, pool, publisher, mergersOwedAsk, live.Generation)
	})
}
