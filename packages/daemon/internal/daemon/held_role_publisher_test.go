package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A role message cannot use the session another claim holds. The running claim that cannot hold
// its session waits, and so does the queued claim whose kept session another claim holds: the
// notice core reads it as one Legion can start, and neither starts it in that session
// (startSessionEnded) nor publishes to it until it holds its session. A correctly held claim takes
// its own message, and the publisher's gate does not block a plain publish to a topic of no
// supervised claim.
func TestTheOutboxPublishesNothingToTheRoleOfAClaimThatDoesNotHoldItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true}, []supervise.Claim{
		{Token: mustClaimToken(t, "LEGION-941", claim.RoleImplementer), Tree: "LEGION-941", Issue: "LEGION-941", Role: claim.RoleImplementer, Session: "ses_941", State: supervise.StateReady},
		{Token: mustClaimToken(t, "LEGION-942", claim.RoleImplementer), Tree: "LEGION-942", Issue: "LEGION-942", Role: claim.RoleImplementer, Session: "ses_942", State: supervise.StateReady},
		{Token: mustClaimToken(t, "LEGION-944", claim.RoleTester), Tree: "LEGION-944", Issue: "LEGION-944", Role: claim.RoleTester, Session: "ses_944", State: supervise.StateQueued},
	}, "ses_942", "ses_944")
	held, unheld, retired := mustClaimToken(t, "LEGION-941", claim.RoleImplementer), mustClaimToken(t, "LEGION-942", claim.RoleImplementer), mustClaimToken(t, "LEGION-944", claim.RoleTester)

	outputs := captureNoticeOutputs(t, runner)
	for _, tc := range []struct {
		issue string
		token claim.Token
		waits bool
	}{
		{issue: "LEGION-942", token: unheld, waits: true},
		{issue: "LEGION-941", token: held, waits: true},
		{issue: "LEGION-944", token: retired, waits: true},
	} {
		putOutboxIssue(t, runner.pool, runner.records, rolePublisherIssue(tc.issue))
		row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, tc.issue,
			record.RoleMessage{Role: string(tc.token), Body: "CI settled at head"}, time.Now()))
		err := runner.execute(ctx, row)
		if tc.waits && !errors.Is(err, wait.ErrWaiting) || !tc.waits && err != nil {
			t.Fatalf("execute role message for %s with wait=%t: %v", tc.token, tc.waits, err)
		}
		switch tc.token {
		case held:
			published := publisher.delivered()
			if len(published) != 1 {
				t.Fatalf("the held session got %+v; want one stored role message", published)
			}
			takePublishedNotice(t, runner, published[0], runner.now())
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("settle the held role's take: %v", err)
			}
		case unheld, retired:
			continue
		}
		if err := runner.finish(ctx, row); err != nil {
			t.Fatalf("finish the row of %s: %v", tc.token, err)
		}
	}
	want := []string{notify.RoleTopicPrefix + string(held)}
	if got := publisher.topics(); !slices.Equal(got, want) {
		t.Fatalf("the notice engine published to %v, want only %v", got, want)
	}
	outputs.requireCount(t, "LEGION-944", 0)
	if posts := outputs.board.postsOn("LEGION-942"); len(posts) != 0 {
		t.Fatalf("the open retry fell back to its issue: %q", posts)
	}
	const noClaim = "a-topic-of-no-claim"
	if err := runner.publish(ctx, notify.RoleTopicPrefix+noClaim, "Unsupervised test topic", nil, "unowned-topic"); err != nil {
		t.Fatalf("publish to an unsupervised topic: %v", err)
	}
	want = append(want, notify.RoleTopicPrefix+noClaim)
	if got := publisher.topics(); !slices.Equal(got, want) {
		t.Fatalf("published to %v, want %v: %s and the retired %s record sessions another claim holds, so nothing goes to their roles", got, want, unheld, retired)
	}
}

func rolePublisherIssue(issue string) record.Issue {
	return record.Issue{Key: issue, Tree: issue, Project: "LEGION", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Title: "Held role publication", Rank: "U", Generation: 1, Phase: phase.Testing, Status: "testing"}
}

// A hook prompt uses the same session gate for a kept publish. It must not be
// stored for the claim that does not hold its session, even for a future turn.
func TestTheOutboxKeepsNothingForTheRoleOfAClaimThatDoesNotHoldItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true}, []supervise.Claim{
		{Token: mustClaimToken(t, "LEGION-941", claim.RoleTester), Tree: "LEGION-941", Issue: "LEGION-941", Role: claim.RoleTester, Session: "ses_941", State: supervise.StateReady},
		{Token: mustClaimToken(t, "LEGION-942", claim.RoleTester), Tree: "LEGION-942", Issue: "LEGION-942", Role: claim.RoleTester, Session: "ses_942", State: supervise.StateReady},
	}, "ses_942")
	held, unheld := mustClaimToken(t, "LEGION-941", claim.RoleTester), mustClaimToken(t, "LEGION-942", claim.RoleTester)

	hook := record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleTester, From: phase.Testing, To: phase.Implementing,
		Count: 1, Counts: map[string]int{"testing-implementing": 1}, Prompt: "Read the tester's thread before you write anything."}
	for _, issue := range []string{"LEGION-942", "LEGION-941"} {
		putOutboxIssue(t, runner.pool, runner.records, rolePublisherIssue(issue))
		row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, issue, hook, time.Now()))
		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("execute %s's hook prompt row = %v, want a wait until the role can take it", issue, err)
		}
		if _, found := outboxRowOf(t, runner.pool, row.ID); !found {
			t.Fatalf("hook prompt row %d for %s was removed before a take", row.ID, issue)
		}
	}
	publisher.mu.Lock()
	published := slices.Clone(publisher.publish)
	publisher.mu.Unlock()
	want := notify.RoleTopicPrefix + string(held)
	if len(published) != 1 {
		t.Fatalf("published %d messages, want 1, to %s: %s records a session another claim holds, so nothing goes to its role, kept or not: %+v",
			len(published), want, unheld, published)
	}
	for _, p := range published {
		if p.topic != want || !p.keep {
			t.Fatalf("published to %s (keep %v), want %s with keep: %s records a session another claim holds", p.topic, p.keep, want, unheld)
		}
	}
}

// A claim's fresh session leaves behind a session another claim holds, which opens the claim's
// role topic, since a claim recording no session holds what it records, and the Envoy listener
// still names that session as the role's holder while the other claim's process lives under it (as
// after a rollback). So the fresh session waits until the listener no longer does (supervise's
// mayForget, review round 16 of #4220): while it names the session the fresh session is refused and
// the claim's role messages are not published, and the gate writes its Warn once while two rows of
// the claim take turns. Starting with a queued claim lets the notice core try to publish, so the
// test observes the session gate rather than the issue fallback. Once the role has no holder the
// fresh session goes on, and each row reaches the fresh session that holds the role.
//
// The controls: mayForget admitting every leave opens the gate to the shared session; warning by
// row instead of by claim logs twice when two kinds of row take turns.
func TestAFreshSessionWaitsUntilTheListenerNoLongerNamesTheSharedSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const issue = "LEGION-942"
	contained := mustClaimToken(t, issue, claim.RoleImplementer)
	const shared, fresh = "ses_942", "ses_fresh"
	listener := &holderPublisher{}
	listener.holds(string(contained), shared)
	listener.holdBy(func() string {
		session, _, _ := listener.RoleHolder(ctx, string(contained))
		return session
	})
	var logs syncBuffer
	sup, _, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, roleHolder: listener.RoleHolder, log: slog.New(slog.NewJSONHandler(&logs, nil))},
		[]supervise.Claim{{Token: contained, Tree: issue, Issue: issue, Role: claim.RoleImplementer, Session: shared, State: supervise.StateQueued}},
		shared)
	runner.notices = listener
	rt := sup.deps.Runtime.(*fake.Runtime)
	at := runner.now()
	runner.now = func() time.Time { return at }
	runner.coreNow = runner.now
	m, ok := sup.Machine(contained)
	if !ok {
		t.Fatalf("no machine for %s", contained)
	}
	recorded := rolePublisherIssue(issue)
	recorded.Phase, recorded.Status = phase.Implementing, "in_progress"
	putOutboxIssue(t, runner.pool, runner.records, recorded)
	trees := runner.trees.(*store.Store)
	tables, err := trees.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatalf("read the pod records: %v", err)
	}
	runner.engine = workflow.New(runner.records, workflow.Config{Project: "LEGION", Pods: tables}, runner.log, workflowtest.Core)
	recordClaim := func() {
		t.Helper()
		if err := trees.PutClaim(ctx, m.Claim()); err != nil {
			t.Fatalf("record the claim for the workflow's wake: %v", err)
		}
	}
	recordClaim()
	// A second ordinary role message would wait behind the first instead of reaching the gate.
	rows := []record.OutboxRow{
		leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, issue, record.RoleMessage{
			Role: string(contained), Body: "CI settled at head",
		}, runner.now())),
		leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, issue, record.CapPrompt{
			Role: claim.RoleImplementer, Claim: contained, Body: "Read the results before you continue.",
		}, runner.now())),
	}
	executeWaiting := func(row record.OutboxRow) {
		t.Helper()
		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("execute row %d (%s) = %v, want a wait for the role's take", row.ID, row.Kind, err)
		}
	}

	asked := supervise.RequestFreshSession{Claim: contained, By: supervise.AskedByOperator}
	refused := m.Handle(ctx, asked)
	for range 2 {
		for _, row := range rows {
			executeWaiting(row)
		}
	}
	if attempts, sent := listener.snapshot(); attempts != 0 || !errors.Is(refused, supervise.ErrForgetWaitsForRole) {
		t.Fatalf("while %s holds the role, the fresh session = %v, listener got %d publishes (%+v); want a refusal and no publish", shared, refused, attempts, sent)
	}
	if !strings.Contains(refused.Error(), "legion claims stop") {
		t.Fatalf("the refused fresh session = %v, want it to name the stop that ends the process under %s", refused, shared)
	}
	if c := m.Claim(); c.State != supervise.StateQueued || c.Session != shared || c.Locator != nil {
		t.Fatalf("after the refused fresh session and notice attempts: state %s, session %q, locator %v; want the same processless claim", c.State, c.Session, c.Locator)
	}
	if starts := startRequestsOf(t, runner.pool, issue); len(starts) != 0 {
		t.Fatalf("while the claim records the shared session, queued starts = %+v, want none", starts)
	}
	if spawns, resumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")); spawns != 0 || resumes != 0 {
		t.Fatalf("while the claim records the shared session: %d spawns, %d resumes; want neither", spawns, resumes)
	}
	const warned = "outbox: not publishing to a claim that records a session it does not hold"
	if n := strings.Count(logs.String(), warned); n != 1 {
		t.Fatalf("the gate wrote its Warn %d times while two rows of %s took turns, want once", n, contained)
	}

	listener.free(string(contained))
	sup.deps.Conns.(*fake.Conns).Register(contained, fake.NewConn())
	if err := m.Handle(ctx, asked); err != nil {
		t.Fatalf("the fresh session once the listener names no holder of the role = %v, want it admitted", err)
	}
	m.Wait()
	if got := m.Claim().Session; got == shared {
		t.Fatalf("after the fresh session the claim records session %q, want it left behind", got)
	}
	if spawns, resumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")); spawns != 1 || resumes != 0 {
		t.Fatalf("launch of the fresh session: %d spawns, %d resumes; want one fresh spawn and no resume", spawns, resumes)
	}
	generation := m.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: contained, Generation: generation},
		supervise.RequestRegister{Claim: contained, Generation: generation, Session: fresh, SessionFile: "/sessions/" + fresh + ".jsonl"},
		supervise.RequestReady{Claim: contained, Generation: generation, Session: fresh},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for the fresh session: %v", ev, err)
		}
	}
	if c := m.Claim(); c.State != supervise.StateReady || c.Session != fresh {
		t.Fatalf("the replacement claim is %s on %q, want ready on %s", c.State, c.Session, fresh)
	}
	recordClaim()
	listener.holds(string(contained), fresh)
	for i, row := range rows {
		executeWaiting(row)
		attempts, delivered := listener.snapshot()
		if attempts != i+1 || len(delivered) != i+1 {
			t.Fatalf("row %d after the fresh session claimed the role: %d attempts, publishes %+v, want %d", row.ID, attempts, delivered, i+1)
		}
		p := delivered[i]
		key := fmt.Sprintf("legion-outbox:%d:%d", row.ID, row.CreatedAt.UnixMicro())
		if p.topic != notify.RoleTopicPrefix+string(contained) || p.holder != fresh || p.key != key {
			t.Fatalf("row %d was published as %+v, want the fresh holder of %s and key %s", row.ID, p, contained, key)
		}
		takePublishedNotice(t, runner, p, runner.now())
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("settle row %d after the fresh session's take: %v", row.ID, err)
		}
		if err := runner.finish(ctx, row); err != nil {
			t.Fatalf("finish row %d after its take: %v", row.ID, err)
		}
	}
	if _, delivered := listener.snapshot(); len(delivered) != len(rows) {
		t.Fatalf("got %+v after settlement, want one publish per row", delivered)
	}
	if n := outboxRows(t, runner.pool); n != 0 {
		t.Fatalf("after both takes %d outbox rows remain, want none", n)
	}
	if _, still := runner.unheldWarned.Load(contained); still {
		t.Fatalf("the gate still records a Warn for %s after its hold passed", contained)
	}
}

// R2 (f) of dispatch://INFRA-1585: the controller's role topic follows the deployment's controller
// mode (heldTopic, review round 15 of #4220). Under `controller: operator` the role is the
// operator's own controller's, so a launched controller claim an earlier boot retired
// (stopLaunchedController), whose session another claim holds, holds no controller notice back:
// it is published once the operator's registered session holds the role live. Under `controller:
// daemon` the launched claim is the project's controller, so a notice waits while that claim
// records a session it does not hold, logged as a wait rather than as a failure, and is published
// while it holds its own.
//
// The controls (the pull request records the runs): the code before this change, which publishes
// every one of them to the controller topic, notifications.legion.legion.controller; heldTopic
// holding the controller's role topic under either mode, which holds the notice under `controller:
// operator` too; and controllerNotice answering the gate's refusal as a plain failure, which fails
// the wait assertion.
func TestTheControllerRoleTopicIsHeldOnlyToTheDaemonsOwnController(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := claim.ControllerToken("legion")
	message := func(t *testing.T, runner *outbox) record.OutboxRow {
		t.Helper()
		return leasedOutboxRow(t, runner.pool, runner.records,
			mustOutboxRow(t, "LEGION-941", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	}
	publishAndTake := func(t *testing.T, runner *outbox, publisher *outboxPublisher) {
		t.Helper()
		row := message(t, runner)
		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the controller's notice = %v, want it published and waiting for its take", err)
		}
		if got, want := publisher.topics(), []string{controllerRoleTopic}; !slices.Equal(got, want) {
			t.Fatalf("published to %v, want %v", got, want)
		}
		takePublishedNotice(t, runner, publisher.delivered()[0], runner.now())
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("settle the notice after its take: %v", err)
		}
		if err := runner.finish(ctx, row); err != nil {
			t.Fatalf("finish the notice under its lease: %v", err)
		}
		if rows := outboxRows(t, runner.pool); rows != 0 || len(publisher.topics()) != 1 {
			t.Fatalf("after the take: %d rows and %d publications, want no row and the original publish alone", rows, len(publisher.topics()))
		}
	}
	t.Run("controller: operator, a retired launched claim not holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{controllerSession: "ses_operator"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateQueued},
		}, "ses_controller")
		publishAndTake(t, runner, publisher)
	})
	t.Run("controller: daemon, its claim not holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, controllerSession: "ses_controller"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateReady},
		}, "ses_controller")
		row := message(t, runner)
		err := runner.execute(ctx, row)
		if !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the controller notice = %v, want a wait while its claim does not hold its session", err)
		}
		if got := publisher.topics(); len(got) != 0 {
			t.Fatalf("published to %v while the daemon's controller claim records a session it does not hold", got)
		}
		if rows := outboxRows(t, runner.pool); rows != 1 {
			t.Fatalf("%d outbox rows, want the original notice still owed", rows)
		}
	})
	t.Run("controller: daemon, its claim holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, controllerSession: "ses_controller"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateReady},
		})
		publishAndTake(t, runner, publisher)
	})
}

// fakeRoleListener is the Envoy listener's role lookup (GET /v1/roles/<role>), as a forget asks it
// (supervise.Deps.RoleHolder) and as the outbox asks it before a controller notice
// (outboxNotices.RoleHolder): the session each role a test named (holds) is held by, live, and no
// holder for any other role. A test publisher embeds it for its role read.
type fakeRoleListener struct {
	mu      sync.Mutex
	holders map[string]string
}

// RoleHolder is the listener's answer for role, as a forget and the outbox's publisher ask it.
func (l *fakeRoleListener) RoleHolder(_ context.Context, role string) (string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if session, ok := l.holders[role]; ok {
		return session, notify.StateLive, nil
	}
	return "", "", nil
}

// holds makes session the live holder of role, as its claim on the listener does.
func (l *fakeRoleListener) holds(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holders == nil {
		l.holders = map[string]string{}
	}
	l.holders[role] = session
}

// free is the role claim reaper taking role's claim: the listener names no holder of it.
func (l *fakeRoleListener) free(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.holders, role)
}

// heldTopicsOptions is how heldTopicsRig builds its daemon: launched is `controller: daemon`,
// roleHolder the supervisor's listener lookup (nil asks none), log the outbox's (nil is quiet),
// and controllerSession the project's registered controller session, which the rig records in the
// outbox's store and names the controller role's live holder at its publisher ("" records none).
type heldTopicsOptions struct {
	launched          bool
	roleHolder        func(ctx context.Context, role string) (string, string, error)
	log               *slog.Logger
	controllerSession string
}

// heldTopicsRig is a supervisor with a machine for each of claims, in project legion at generation
// 1, and an outbox built as newOutbox builds it, as opts says. Each of taken is a session another
// claim, legion-943's implementer, recorded first.
func heldTopicsRig(t *testing.T, opts heldTopicsOptions, claims []supervise.Claim, taken ...string) (*supervisor, *outboxPublisher, *outbox) {
	t.Helper()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.RoleHolder = opts.roleHolder
	claimStore := sup.deps.Store.(*outboxClaimStore)
	holder := mustClaimToken(t, "LEGION-943", claim.RoleImplementer)
	for _, s := range taken {
		if _, err := claimStore.HoldSessions(ctx, "legion", holder, supervise.RecordedHolds(s, "")); err != nil {
			t.Fatalf("hold %s for %s, the claim that recorded it first: %v", s, holder, err)
		}
	}
	for _, c := range claims {
		c.Project, c.Generation, c.SessionFile = "legion", 1, "/sessions/"+c.Session+".jsonl"
		if _, _, err := createPinnedForTest(t, sup, ctx, c, ""); err != nil {
			t.Fatalf("create %s: %v", c.Token, err)
		}
	}
	publisher := &outboxPublisher{}
	// The runner always has a store and a tree store, as the daemon's outbox does. Of the executors
	// these tests run, only the controller notice reads the store, for the registered controller
	// (controllerHolds): a role message publishes to the claim its row names, and a hook prompt to
	// the claim its row names, else its role's own token (record.ClaimOrOwn), and neither reads a
	// claim from the record.
	pool, records := isolatedOutboxPool(t), record.Store(record.NewStore())
	if opts.controllerSession != "" {
		registerProjectControllerAs(t, pool.Config().ConnString(), "LEGION", opts.controllerSession)
		publisher.holds(legionController, opts.controllerSession)
	}
	runner := newOutbox(pool, records, &outboxDispatch{}, publisher, sup, outboxTreeStore(t, pool), nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil, "legion", "LEGION", t.TempDir(), "", nil, ownActs{}, opts.launched, cmp.Or(opts.log, quietLogger()))
	return sup, publisher, runner
}
