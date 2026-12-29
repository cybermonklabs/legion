package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestARowOfATesterStepReachesItsAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	keyed := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	own := mustClaimToken(t, issue.Key, claim.RoleTester)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		at := time.Now().UTC()
		v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: at}
		task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "t", PlanVersion: 1, BlockText: "Build the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
		steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
			{Issue: issue.Key, Generation: 1, Task: "t", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "a"},
			{Issue: issue.Key, Generation: 1, Task: "t", Position: 2, Role: "tester", Type: "testing", AgentKey: "a"},
		})
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, issue.Key, 1, "t"), task.Place,
			record.RunStart{Claim: keyed, StartedAt: at, Entry: record.RunEntry{Entry: 2},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
						Task: "t", Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleTester), Type: "testing",
						Agent: string(keyed), Generation: 1, StartedAt: &at}
				},
			}); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
			return err
		}
		for _, row := range []record.PhaseRow{
			{Issue: issue.Key, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1},
			{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2},
		} {
			if err := records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write the phases rows of key a's two steps: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued, UpdateRound: "r1"})
	if err != nil {
		t.Fatalf("create the claim of key a: %v", err)
	}
	publisher := &outboxPublisher{}
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: publisher,
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Claim: keyed,
		Phase: phase.Testing, Entry: 2, Task: "Test it.", Generation: 1}, time.Now())
	start.ID = 57
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("the tester's start: %v", err)
	}
	if _, found := sup.Machine(own); found {
		t.Fatalf("the tester's start made a claim %s, want it delivered to key a's claim %s", own, keyed)
	}
	if got := machine.Claim(); got.Pending == nil || got.Pending.ID != "outbox:57" {
		t.Fatalf("key a's claim after the tester's start = %s holding %+v, want the start's task outbox:57", got.State, got.Pending)
	}

	launch := machine.Claim().Generation
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: keyed, Generation: launch, Session: "ses-a", SessionFile: "/tmp/a.jsonl"}); err != nil {
		t.Fatalf("register key a's agent: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: keyed, Generation: launch, Session: "ses-a"}); err != nil {
		t.Fatalf("ready key a's agent: %v", err)
	}

	ask := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue.Key, record.UpdateAsk{Role: claim.RoleTester, Claim: keyed, Round: "r1", Text: "Push your work."}, time.Now()))
	if err := runner.execute(ctx, ask); err != nil {
		t.Fatalf("the update ask: %v", err)
	}
	topic := notify.RoleTopicPrefix + string(keyed)
	if published := publisher.publishes(); len(published) != 1 || published[0].topic != topic || published[0].message != "Push your work." {
		t.Fatalf("the update ask was published as %+v, want it on %s", published, topic)
	}

	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: own, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleTester, State: supervise.StateQueued, UpdateRound: "r1"}); err != nil {
		t.Fatalf("create the earlier version's tester claim: %v", err)
	}
	before := leasedOutboxRow(t, pool, records, record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindUpdateAsk, NextAt: time.Now(),
		Payload: json.RawMessage(`{"role":"tester","round":"r1","text":"Push yours too."}`)})
	if err := runner.execute(ctx, before); err != nil {
		t.Fatalf("the update ask of the tester's own claim: %v", err)
	}
	ownTopic := notify.RoleTopicPrefix + string(own)
	if published := publisher.publishes(); len(published) != 2 || published[1].topic != ownTopic || published[1].message != "Push yours too." {
		t.Fatalf("the update ask of the tester's own claim was published as %+v, want it on %s", published, ownTopic)
	}

	stop := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "step_stop", Tree: issue.Tree, Role: claim.RoleTester, Claim: keyed,
		Generation: 1}, time.Now())
	stop.ID = 58
	if err := runner.execute(ctx, stop); err != nil {
		t.Fatalf("the tester's step stop: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateQueued {
		t.Fatalf("key a's claim after the tester's step stop = %s, want queued, its session ended", got)
	}
}

func TestASuspendOfALeftTreeStopsTheClaimItReaches(t *testing.T) {
	t.Parallel()
	const oldTree = "LEGION-207"
	for _, tc := range []struct {
		name  string
		names bool
	}{
		{name: "a row naming the claim", names: true},
		{name: "a row naming none", names: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 2, Status: "testing"}
			putOutboxIssue(t, pool, records, record.Issue{Key: oldTree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: oldTree, Title: "Root", Phase: phase.Done, Generation: 1, Status: "done"})
			putOutboxIssue(t, pool, records, issue)
			keyed := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
			}); err != nil {
				t.Fatalf("name key a's claim on the tester's step: %v", err)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			launchedClaimAs(t, sup, oldTree, issue.Key, claim.RoleImplementer, "ses-a", keyed)
			own := launchedClaimAs(t, sup, oldTree, issue.Key, claim.RoleTester, "ses-tester", mustClaimToken(t, issue.Key, claim.RoleTester)).Claim().Token
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
				trees: outboxTreeStore(t, pool, oldTree, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			request := record.SuperviseRequest{Op: "end_session", Tree: oldTree, Role: claim.RoleTester, Generation: 1,
				Reason: "the tree of LEGION-207 lingers"}
			stopped, runs := own, keyed
			if tc.names {
				request.Claim = keyed
				stopped, runs = keyed, own
			}
			if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, request, time.Now())); err != nil {
				t.Fatalf("the old tree's suspend of the tester: %v", err)
			}
			for token, want := range map[claim.Token]supervise.ClaimState{stopped: supervise.StateQueued, runs: supervise.StateReady} {
				machine, _ := sup.Machine(token)
				if got := machine.Claim().State; got != want {
					t.Fatalf("%s after the old tree's suspend of the tester = %s, want %s: the suspend reaches %s alone", token, got, want, stopped)
				}
			}
		})
	}
}

func TestAWholeIssueStopReachesTheClaimsItsRowsNameAndSparesAnExceptedOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	excepted := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: excepted, StepTask: "t", StepPlace: 2, Entry: 2})
	}); err != nil {
		t.Fatalf("name key a's claim on the tester's step: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	launchedClaimAs(t, sup, issue.Tree, issue.Key, claim.RoleImplementer, "ses-a", excepted)
	own := launchedClaimAs(t, sup, issue.Tree, issue.Key, claim.RoleTester, "ses-tester", mustClaimToken(t, issue.Key, claim.RoleTester)).Claim().Token
	other := launchedClaimAs(t, sup, issue.Tree, issue.Key, claim.RoleReviewer, "ses-b", mustClaimToken(t, issue.Key, claim.RoleReviewer)).Claim().Token
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	for _, named := range []claim.Token{"", other} {
		request := record.SuperviseRequest{Op: "end_session", Tree: issue.Tree, Role: claim.RoleTester, Claim: named, Generation: 1,
			Reason: "LEGION-208 is parked"}
		if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, request, time.Now())); err != nil {
			t.Fatalf("the suspend of the tester naming %q: %v", named, err)
		}
	}
	for token, want := range map[claim.Token]supervise.ClaimState{own: supervise.StateQueued, other: supervise.StateQueued,
		excepted: supervise.StateReady} {
		machine, _ := sup.Machine(token)
		if got := machine.Claim().State; got != want {
			t.Fatalf("%s after the issue's suspend = %s, want %s", token, got, want)
		}
	}
}

func TestAHookPromptReachesTheClaimItNames(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	keyed := mustClaimToken(t, issue, claim.RoleImplementer)
	own := mustClaimToken(t, issue, claim.RoleTester)
	for _, tc := range []struct {
		name    string
		payload string
		want    claim.Token
	}{
		{name: "a row naming the keyed agent", payload: `{"hook":"again","role":"tester","claim":"` + string(keyed) +
			`","from":"reviewing","to":"testing","count":1,"counts":{"reviewing-testing":1},"prompt":"Test it again."}`, want: keyed},
		{name: "a row with no claim member", payload: `{"hook":"again","role":"tester","from":"reviewing","to":"testing","count":1,` +
			`"counts":{"reviewing-testing":1},"prompt":"Test it again."}`, want: own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: issue, Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
			}); err != nil {
				t.Fatalf("name key a's claim on the tester's step: %v", err)
			}
			publisher := &outboxPublisher{}
			runner := &outbox{project: "legion", pool: pool, records: records, notices: publisher, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			row := leasedOutboxRow(t, pool, records, record.OutboxRow{Issue: issue, Kind: record.OutboxKindHookPrompt, NextAt: time.Now(), CreatedAt: time.Now(),
				Payload: json.RawMessage(tc.payload)})
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("run the hook prompt: %v", err)
			}
			topic := notify.RoleTopicPrefix + string(tc.want)
			if published := publisher.publishes(); len(published) != 1 || published[0].topic != topic {
				t.Fatalf("the hook prompt was published as %+v, want it on %s", published, topic)
			}
		})
	}
}

func TestAPhaseEndedMessageReachesTheClaimItNames(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	keyed := mustClaimToken(t, issue, claim.RoleImplementer)
	later := mustClaimToken(t, issue, claim.RoleReviewer)
	own := mustClaimToken(t, issue, claim.RoleTester)
	for _, tc := range []struct {
		name    string
		payload string
		step    claim.Token
		want    claim.Token
	}{
		{name: "a row naming the keyed agent", payload: `{"role":"tester","claim":"` + string(keyed) +
			`","from":"testing","to":"awaiting_children","reason":"` + endedByTheWait.Reason + `"}`, step: later, want: keyed},
		{name: "a row with no claim member", payload: `{"role":"tester","from":"testing","to":"awaiting_children","reason":"` +
			endedByTheWait.Reason + `"}`, step: keyed, want: own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			waited := time.Now().UTC().Add(-time.Minute)
			putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: issue, Title: "Workflow", Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress",
				ChildrenWaitedAt: &waited, ChildrenWait: &record.ChildrenWait{Start: phase.Testing,
					Task: "Continue Workflow. Issue: LEGION-208. Phase: testing.", Reason: endedByTheWait.Reason, Since: waited}})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue, Role: claim.RoleTester, Claim: tc.step, StepTask: "t", StepPlace: 2, Entry: 2})
			}); err != nil {
				t.Fatalf("name %s on the tester's step: %v", tc.step, err)
			}
			publisher := &outboxPublisher{}
			runner := &outbox{project: "legion", pool: pool, records: records, notices: publisher, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			row := leasedOutboxRow(t, pool, records, record.OutboxRow{Issue: issue, Kind: record.OutboxKindPhaseEnded, NextAt: time.Now(), CreatedAt: time.Now(),
				Payload: json.RawMessage(tc.payload)})
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("run the phase-ended message: %v", err)
			}
			topic := notify.RoleTopicPrefix + string(tc.want)
			if published := publisher.publishes(); len(published) != 1 || published[0].topic != topic ||
				published[0].message != endedByTheWait.Message(issue) {
				t.Fatalf("the phase-ended message was published as %+v, want the tester's message on %s", published, topic)
			}
		})
	}
}
