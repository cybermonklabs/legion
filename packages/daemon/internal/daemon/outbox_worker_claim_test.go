package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A keyed agent works the tester's step in the claim it started on the implementer's step, and the
// tester's phases row names that claim. Each supervise row the workflow writes for that agent names
// its claim (record.SuperviseRequest.Claim), and reaches it: the start delivers to its claim rather
// than starting a second session of the key, and the step's stop suspends it. An update round's ask
// of that agent names its claim (record.UpdateAsk.Claim) and reaches it. An ask that names no
// claim, as the sweep writes the tester's own claim's and as the release before wrote every row,
// reaches the tester's own token (record.ClaimOrOwn): a fresh tester an earlier version of the plan
// started still holds its claim in the pod, and its ask must not reach key a's agent, which the
// round asks on its own row. The asks run while key a's agent is ready, before the step's stop: a
// claim whose session ended is published no ask (supervise's UpdateAskSessionEnded).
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
		Role: claim.RoleImplementer, State: supervise.StateQueued, UpdateRound: "r1"}, "")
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

	takeAsk := func(row record.OutboxRow, token claim.Token, text string, count int) {
		t.Helper()
		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("execute the update ask for %s: %v, want it held until Envoy's take", token, err)
		}
		published := publisher.delivered()
		topic := notify.RoleTopicPrefix + string(token)
		key := record.UpdateAskKey(token, row.ID, row.CreatedAt)
		if len(published) != count || published[count-1].topic != topic || published[count-1].key != key || published[count-1].message != text {
			t.Fatalf("update asks published as %+v; want %d with the latest on %s under %q saying %q", published, count, topic, key, text)
		}
		takePublishedNotice(t, runner, published[count-1], runner.now())
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("settle the update ask for %s after its take: %v", token, err)
		}
		if err := runner.finish(ctx, row); err != nil {
			t.Fatalf("finish the update ask for %s: %v", token, err)
		}
		if sent := publisher.publishes(); len(sent) != count {
			t.Fatalf("after the take, got %d sends, want the %d already sent", len(sent), count)
		}
	}

	// Key a's agent's ask names its claim, the worker on the tester's step.
	ask := leasedOutboxRow(t, pool, records,
		mustOutboxRow(t, issue.Key, record.UpdateAsk{Role: claim.RoleTester, Claim: keyed, Round: "r1", Text: "Push your work."}, time.Now()))
	takeAsk(ask, keyed, "Push your work.", 1)

	// The tester's own claim of an earlier version of the plan records the round too, and its ask
	// names no claim: it reaches that claim, not key a's agent, which the record gives the step.
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: own, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleTester, State: supervise.StateReady, Generation: 1, Session: "ses-tester", SessionFile: "/tmp/tester.jsonl", UpdateRound: "r1"}, ""); err != nil {
		t.Fatalf("create the earlier version's tester claim: %v", err)
	}
	before := leasedOutboxRow(t, pool, records, record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindUpdateAsk, NextAt: time.Now(),
		Payload: json.RawMessage(`{"role":"tester","round":"r1","text":"Push yours too."}`)})
	takeAsk(before, own, "Push yours too.", 2)

	// The step's stop names key a's agent, the claim the record gives the tester's step.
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

// LEGION-208 has left tree LEGION-207 for a tree of its own, and two claims of its tester's role
// still stand in the old tree: key a's agent, which the tester's phases row names on the step, and
// the tester's own claim of an earlier version of the plan. A suspend of the old tree
// (stopInLeftTree) stops the claim it names, and a suspend that names none, as the release before
// wrote every row, stops the tester's own claim (record.SuperviseRequest.ClaimOf); the other claim
// runs on either way.
func TestASuspendOfALeftTreeStopsTheClaimItReaches(t *testing.T) {
	t.Parallel()
	const oldTree = "LEGION-207"
	for _, tc := range []struct {
		name string
		// names is whether the suspend row names key a's claim.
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

// A request for every claim of an issue but some (workflow's everyClaim) writes one row for each
// stored claim it reaches, naming the claim only where it is not its role's own token. Here the
// agent of key a, `…-implementer`, works the tester's step and is excepted, as a close spares the
// claim whose work goes on after it; the tester's own claim and a second keyed agent holding the
// tester's role, `…-reviewer`, are reached. The executor stops the claim a row names and, for the
// row that names none, the tester's own claim (record.SuperviseRequest.ClaimOf), and spares the
// excepted claim. Read as the worker on the tester's step, the row naming none would stop the
// excepted agent and leave the tester's own claim running.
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

// A hook prompt reaches the claim it names (record.HookPrompt.Claim): here the agent of key a,
// `…-implementer`, which the workflow read as the worker on the tester's step. A row with no
// `claim` member, as a release before wrote every row, reaches the tester's own claim
// (record.ClaimOrOwn), whatever claim the phases row names on the step when it runs; read as no
// claim at all, it would be published to no claim's topic. The row is queued and leased as the
// runner runs one, the claim it reaches runs a session (a token with no claim and no start queued
// has no holder), and the delivered prompt waits for Envoy's receipt.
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
			runner := workerClaimRunner(t, pool, records, publisher, tc.want)
			row := leasedOutboxRow(t, pool, records, record.OutboxRow{Issue: issue, Kind: record.OutboxKindHookPrompt, NextAt: time.Now(),
				CreatedAt: time.Now(), Payload: json.RawMessage(tc.payload)})
			if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("run the hook prompt = %v, want it delivered and waiting for Envoy's receipt", err)
			}
			topic := notify.RoleTopicPrefix + string(tc.want)
			key := record.OutboxPublishKey(row.ID, row.CreatedAt)
			if published := publisher.publishes(); len(published) != 1 || published[0].topic != topic || published[0].key != key {
				t.Fatalf("the hook prompt was published as %+v, want it on %s under %q", published, topic, key)
			}
		})
	}
}

// workerClaimRunner is an outbox over pool and records that publishes to publisher, with a
// supervisor in which holder's claim on LEGION-208 runs a session, LEGION's Dispatch project, and
// an alert route with no topic: what the notice core reads for a role message. holder is the claim
// of one of the issue's roles.
func workerClaimRunner(t *testing.T, pool *store.Pool, records record.Store, publisher outboxNotices, holder claim.Token) *outbox {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	var role claim.Role
	for _, r := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleArchitect, claim.RolePlanner} {
		if mustClaimToken(t, "LEGION-208", r) == holder {
			role = r
		}
	}
	if role == "" {
		t.Fatalf("%s is no claim of a role of LEGION-208", holder)
	}
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: holder, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: role, State: supervise.StateWorking, Session: "ses-" + string(role)}, ""); err != nil {
		t.Fatalf("create the claim %s: %v", holder, err)
	}
	return &outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: records, notices: publisher, supervisor: sup,
		log: quietLogger(), now: time.Now, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
}

// A phase-ended message reaches the claim its row names (record.PhaseEnded.Claim), the agent that
// worked the role's step when the move into awaiting_children ended it: here the agent of key a,
// `…-implementer`, stopped on the tester's step. The executor reads the row and not the record,
// so the message goes to that agent though a later entry of the step names another claim by the
// time the row runs, here key b's, `…-reviewer`. A row with no `claim` member, as the workflow
// writes the row of the tester's own claim and as a release before wrote every row, reaches the
// tester's own claim (record.ClaimOrOwn), whatever claim the phases row names on the step.
// The row is queued and leased, the claim it reaches runs a session, and the delivered message
// waits for Envoy's receipt.
func TestAPhaseEndedMessageReachesTheClaimItNames(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	keyed := mustClaimToken(t, issue, claim.RoleImplementer)
	later := mustClaimToken(t, issue, claim.RoleReviewer)
	own := mustClaimToken(t, issue, claim.RoleTester)
	for _, tc := range []struct {
		name    string
		payload string
		// step is the claim the tester's phases row names on its step when the row runs.
		step claim.Token
		want claim.Token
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
			runner := workerClaimRunner(t, pool, records, publisher, tc.want)
			row := leasedOutboxRow(t, pool, records, record.OutboxRow{Issue: issue, Kind: record.OutboxKindPhaseEnded, NextAt: time.Now(),
				CreatedAt: time.Now(), Payload: json.RawMessage(tc.payload)})
			if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("run the phase-ended message = %v, want it delivered and waiting for Envoy's receipt", err)
			}
			topic := notify.RoleTopicPrefix + string(tc.want)
			key := record.OutboxPublishKey(row.ID, row.CreatedAt)
			if published := publisher.publishes(); len(published) != 1 || published[0].topic != topic || published[0].key != key ||
				published[0].message != endedByTheWait.Message(issue) {
				t.Fatalf("the phase-ended message was published as %+v, want the tester's message on %s under %q", published, topic, key)
			}
		})
	}
}
