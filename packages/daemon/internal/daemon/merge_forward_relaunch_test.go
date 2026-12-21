package daemon

// A merge forward asked of a role stays that role's work until it lands, whatever ends the role's
// claim on the way. The workflow hears no fact of two of those ends: an operator's stop and the
// agent's report of its own exit each retire the claim (supervise's stop and exit), and a row of
// the ask queued for a retired claim ends undelivered (deliverHeld). So the ask is sent again at
// the ready of the role's next launch, a launch later than the one a row of it was last delivered
// to (record.MergeForward.SentLaunch). These tests end the implementer's claim by each cause through
// its supervise machine, as the daemon does, and relaunch it through the operator's retry.
//
// The ready sends nothing while a row of the ask is still queued, and leaves the ask to that row.
// The row's executor decides its end from reads made before the end lands, and the role can be
// relaunched, and the new launch come ready, in between. The last tests drive each such order and
// hold that the new launch is told the ask once all the same.

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// owedAskHead is the head of the pull request these tests hold an ask of.
const owedAskHead = "sha-1"

// newOwedAskRig is freshSessionRig's issue moved on into testing while the implementer's session
// of its first launch still runs: its pull request #86 is open at owedAskHead onto main, and the
// record holds the implementer's ask, made in testing, to merge main forward onto it, so the
// tester is held. The ask's row was delivered to that launch, which the record keeps, and left the
// outbox, as a delivered row does.
func newOwedAskRig(t *testing.T) *freshSessionRig {
	t.Helper()
	rig := newFreshSessionRig(t)
	rig.issue.Phase, rig.issue.Status = phase.Testing, "testing"
	asked := &record.MergeForward{Head: owedAskHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
		Why: record.ConflictCheckNotGreen, AskedAt: time.Now(), SentLaunch: rig.machine.Claim().Generation}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		// Name the pull request on the still-open implementation run before testing ends it.
		// An ended run keeps the pull request it named while it was open.
		if err := rig.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: rig.issue.Key,
			Repo: "acme/widgets", Number: 86, Branch: "legion/" + rig.issue.Key, HeadSHA: owedAskHead, HeadUpdatedAt: time.Now(),
			Failing: []string{}, CheckRuns: []record.AttemptRun{}, Base: "main", MergeForward: asked}); err != nil {
			return err
		}
		_, err := seedIssueAt(ctx, tx, rig.records, rig.issue, phase.Testing)
		return err
	}); err != nil {
		t.Fatalf("move %s into testing with the implementer's ask: %v", rig.issue.Key, err)
	}
	return rig
}

// owedAsk is the implementer's ask of owedAskHead on #86 in testing, as the act queues it.
var owedAsk = record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: owedAskHead, Base: "main",
	Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}

// wokenByTheAsk is mergeForwardRunner's LEGION-208 in testing with the implementer's ask of
// owedAskHead owed and its row queued, the implementer's claim as an idle release left it, and the
// workflow behind the supervisor, so each ready is applied as it is by the daemon. The ask's
// first attempt woke the implementer and Envoy kept the notice because no session held the role.
func wokenByTheAsk(t *testing.T) (*outbox, *store.Pool, *holderPublisher, *supervise.Machine) {
	t.Helper()
	publisher := &holderPublisher{}
	asked := &record.MergeForward{Head: owedAskHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
		Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, asked)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	publisher.setAbsent(notify.RoleTopicPrefix + string(token))
	machine := recordedReleasedClaim(t, runner, claim.RoleImplementer)
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	// The listener resolves the role to the session the claim records, as it does once that
	// session claimed its role.
	publisher.holdBy(func() string { return machine.View().Claim.Session })
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", owedAsk, time.Now().Add(-time.Minute)))
	drainAt(t, runner, 0, "the ask's first attempt")
	machine.Wait()
	if held := machine.Claim(); held.Released() || held.Generation < 2 {
		t.Fatalf("after the ask's first attempt the implementer is %s at launch %d, want it woken into a new launch", held.State, held.Generation)
	}
	return runner, pool, publisher, machine
}

// comesUp drives machine's current launch through its shim's hello and its agent's registration,
// and its ready too where ready is set.
func comesUp(t *testing.T, machine *supervise.Machine, ready bool) {
	t.Helper()
	if err := launchComesUp(machine, ready); err != nil {
		t.Fatal(err)
	}
}

// launchComesUp is comesUp's body, which answers what failed rather than failing the test, for an
// act that runs where the test may not stop: inside an executor's run, or on a goroutine of its
// own.
func launchComesUp(machine *supervise.Machine, ready bool) error {
	c := machine.Claim()
	events := []supervise.Event{
		supervise.StreamHello{Claim: c.Token, Generation: c.Generation},
		supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: c.Session, SessionFile: c.SessionFile},
	}
	if ready {
		events = append(events, supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: c.Session})
	}
	for _, ev := range events {
		if err := machine.Handle(context.Background(), ev); err != nil {
			return fmt.Errorf("bring up the %s's launch %d: handle %T: %w", c.Role, c.Generation, ev, err)
		}
	}
	machine.Wait()
	return nil
}

// relaunched is the operator's retry of machine's claim, which failed or retired, and its new
// launch brought up through its ready (launchComesUp), so the ready is applied as the daemon
// applies it.
func relaunched(machine *supervise.Machine) error {
	ended := machine.Claim()
	if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: ended.Token, By: supervise.SuspendedByOperator}); err != nil {
		return fmt.Errorf("the operator's retry of the %s: %w", ended.Role, err)
	}
	machine.Wait()
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Generation <= ended.Generation {
		return fmt.Errorf("after the retry the %s is %s at launch %d, want it launching past launch %d", ended.Role, got.State,
			got.Generation, ended.Generation)
	}
	return launchComesUp(machine, true)
}

// askToldOnce fails the test unless ask's role was told ask once in all, the outbox holds no
// merge-forward row of LEGION-208 any more, and the record's ask keeps launch as the one it was
// told to.
func askToldOnce(t *testing.T, pool *store.Pool, publisher *holderPublisher, ask record.MergeForwardMessage, launch uint64) {
	t.Helper()
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].message != ask.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) {
		t.Errorf("the %s was told %d messages (%+v), want the ask once, at its launch %d", ask.Role, len(delivered), delivered, launch)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); rows != 0 {
		t.Errorf("the outbox holds %d merge-forward rows of LEGION-208, want none: no second ask", rows)
	}
	if sent := recordedSentLaunch(t, pool); sent != launch {
		t.Errorf("the record's ask was sent at launch %d, want launch %d, the one it was told to", sent, launch)
	}
}

// recordedSentLaunch is the launch the record's ask of LEGION-208 keeps as the one it was told to
// (record.MergeForward.SentLaunch), 0 for none.
func recordedSentLaunch(t *testing.T, pool *store.Pool) uint64 {
	t.Helper()
	var sent uint64
	if err := pool.QueryRow(context.Background(), `select coalesce((merge_forward->>'sentLaunch')::bigint, 0) from pull_requests where issue = 'LEGION-208'`).
		Scan(&sent); err != nil {
		t.Fatalf("read the record's ask: %v", err)
	}
	return sent
}

// The ask's own row wakes the released implementer. Its new launch takes the retained copy.
func TestAnAskWhoseRowWakesItsRoleIsToldOnce(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := wokenByTheAsk(t)
	comesUp(t, machine, true)
	publisher.setAbsent()
	drainAt(t, runner, 10*time.Minute, "the woken session now holds the role but has not taken the notice")
	takeWokenAsk(t, runner, publisher, owedAsk, machine.Claim(), mergeForwardRowID(t, pool))
	drainAt(t, runner, 20*time.Minute, "a later attempt")
	if _, sent := publisher.snapshot(); len(sent) != 0 || outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward) != 0 {
		t.Fatalf("after its take: publishes %+v, want only the original kept copy and no ask row", sent)
	}
}

// takeWokenAsk checks and takes the one retained ask for the woken launch.
func takeWokenAsk(t *testing.T, runner *outbox, publisher *holderPublisher, ask record.MergeForwardMessage, held supervise.Claim, id int64) outboxPublish {
	t.Helper()
	topic := notify.RoleTopicPrefix + string(held.Token)
	var kept []outboxPublish
	for _, p := range publisher.keptCopies() {
		if p.topic == topic {
			kept = append(kept, p)
		}
	}
	if len(kept) != 1 || kept[0].key != record.OutboxKey(id) ||
		kept[0].message != ask.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) {
		t.Fatalf("Envoy kept %+v for %s, want the original ask under row %d's key", kept, held.Token, id)
	}
	_, sent := publisher.snapshot()
	for _, p := range sent {
		if p.topic == topic {
			t.Fatalf("before the receipt: stored %+v, want no second publish to %s", p, held.Token)
		}
	}
	if before := recordedSentLaunch(t, runner.pool); before != 0 {
		t.Fatalf("the 202 already credited launch %d; want no credit without a take", before)
	}
	reportNoticeTakenBy(t, runner, kept[0], held, runner.now())
	runNoticeRuntime(t, runner)
	if launch := recordedSentLaunch(t, runner.pool); launch != held.Generation {
		t.Fatalf("the receipt credited launch %d, want woken launch %d", launch, held.Generation)
	}
	return kept[0]
}

func reportNoticeTakenBy(t *testing.T, runner *outbox, published outboxPublish, held supervise.Claim, at time.Time) {
	t.Helper()
	if held.Session == "" || published.topic != notify.RoleTopicPrefix+string(held.Token) ||
		(published.holder != "" && published.holder != held.Session) {
		t.Fatalf("launch %d of %s (%q) cannot take %+v", held.Generation, held.Token, held.Session, published)
	}
	fact := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: string(held.Token), Session: held.Session, Key: published.key, At: at}
	if _, err := intake.ApplyFact(t.Context(), runner.pool, "envoy", "take/"+published.key, fact, noticeReports{r: runner}); err != nil {
		t.Fatalf("apply launch %d's take of %s: %v", held.Generation, published.key, err)
	}
}

// mergeForwardRowID reads the only queued merge-forward row, even when other lanes have work.
func mergeForwardRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `select id from outbox where issue = 'LEGION-208' and kind = $1`,
		string(record.OutboxKindMergeForward)).Scan(&id); err != nil {
		t.Fatalf("read the queued merge-forward row: %v", err)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); rows != 1 {
		t.Fatalf("the outbox holds %d merge-forward rows, want row %d alone", rows, id)
	}
	return id
}

// A registered launch can take a copy stored for its session before it comes ready.
// The take credits that launch, so its ready sends nothing more.
func TestTheReadyOfTheLaunchAnAskWasDeliveredToSendsNothing(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	id := mergeForwardRowID(t, pool)
	failed := machine.Claim()
	if err := machine.Handle(t.Context(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatal(err)
	}
	machine.Wait()
	comesUp(t, machine, false)
	live := machine.Claim()
	if live.State != supervise.StateRegistered || live.Generation != 2 || live.Session == "" {
		t.Fatalf("the implementer is %s at launch %d/%q, want registered launch 2 before ready", live.State, live.Generation, live.Session)
	}
	drainAt(t, runner, 0, "store the ask for the registered launch before ready")
	attempts, sent := publisher.snapshot()
	if attempts != 1 || len(sent) != 1 || sent[0].topic != notify.RoleTopicPrefix+string(live.Token) ||
		sent[0].key != record.OutboxKey(id) || sent[0].holder != live.Session || !sent[0].keep {
		t.Fatalf("stored %+v, want one copy for %q under row %d's key", sent, live.Session, id)
	}
	if credit := recordedSentLaunch(t, pool); credit != 0 || mergeForwardRowID(t, pool) != id {
		t.Fatalf("storage credited launch %d or replaced row %d before the take", credit, id)
	}
	reportNoticeTakenBy(t, runner, sent[0], live, runner.now())
	runNoticeRuntime(t, runner)
	askToldOnce(t, pool, publisher, owedAsk, live.Generation)
	if err := machine.Handle(t.Context(), supervise.RequestReady{Claim: live.Token, Generation: live.Generation, Session: live.Session}); err != nil {
		t.Fatalf("the implementer's ready: %v", err)
	}
	machine.Wait()
	drainAt(t, runner, 20*time.Minute, "a later attempt")
	askToldOnce(t, pool, publisher, owedAsk, live.Generation)
	if attempts, _ := publisher.snapshot(); attempts != 1 {
		t.Fatalf("ready and take produced %d publish attempts, want one", attempts)
	}
}

// When a listener acknowledges storage without naming the holder, the ask still waits for
// its receipt. The daemon credits the registered launch it read at publish, so that launch's
// ready does not send a second ask, whether it came before or after the receipt.
func TestAnAskDeliveredWhileTheListenerNamesNoHolderIsToldItsLaunchOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		readyFirst bool
	}{
		{"the launch is ready before the delivery", true},
		{"the launch comes ready after the delivery", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
			failed := machine.Claim()
			if err := machine.Handle(t.Context(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.SuspendedByOperator}); err != nil {
				t.Fatal(err)
			}
			machine.Wait()
			comesUp(t, machine, tc.readyFirst)
			live := machine.Claim()
			if live.Generation != 2 || live.Session == "" {
				t.Fatalf("the implementer is at launch %d with session %q, want launch 2 with a registered session", live.Generation, live.Session)
			}
			id := mergeForwardRowID(t, pool)
			publisher.holdBy(func() string { return "" })
			drainAt(t, runner, 0, "the listener stores the ask without naming its holder")
			_, delivered := publisher.snapshot()
			if len(delivered) != 1 || delivered[0].key != record.OutboxKey(id) || delivered[0].holder != "" ||
				delivered[0].topic != notify.RoleTopicPrefix+string(live.Token) || !delivered[0].keep {
				t.Fatalf("stored %+v, want the one ask under row %d's key with no holder named", delivered, id)
			}
			if before := recordedSentLaunch(t, pool); before != 0 || mergeForwardRowID(t, pool) != id {
				t.Fatalf("storage credited launch %d or replaced row %d before its take", before, id)
			}
			// This older report names the role and publish key, but not the taking session.
			sessionsTakeDelivered(t, runner, delivered, runner.now())
			if sent := recordedSentLaunch(t, pool); sent != live.Generation {
				t.Fatalf("the take of the unnamed publish credited launch %d, want %d", sent, live.Generation)
			}
			if !tc.readyFirst {
				if err := machine.Handle(t.Context(), supervise.RequestReady{Claim: live.Token, Generation: live.Generation, Session: live.Session}); err != nil {
					t.Fatalf("the implementer's ready: %v", err)
				}
				machine.Wait()
			}
			drainAt(t, runner, 20*time.Minute, "a later attempt")
			drainAt(t, runner, 30*time.Minute, "the attempt after it")
			askToldOnce(t, pool, publisher, owedAsk, live.Generation)
			if attempts, _ := publisher.snapshot(); attempts != 1 {
				t.Fatalf("ready and take produced %d attempts, want one", attempts)
			}
		})
	}
}

// A queued start makes a role with no claim eligible for a kept copy. The ask remains owed
// under its original key until the first launch takes it. Ready itself neither credits that
// launch nor sends a second copy.
func TestAnAskToARoleWithNoClaimYetWaitsForItsLaunch(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	publisher := &holderPublisher{}
	asked := implementersAsk()
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, &asked)
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	publisher.setAbsent(notify.RoleTopicPrefix + string(token))
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	outputs := captureNoticeOutputs(t, runner)
	// Leave the named start queued until the fixture brings up its launch.
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, record.SuperviseRequest{
		Op: "start", Claim: token, Tree: issue, Role: claim.RoleImplementer, Generation: 1, Task: "start the implementer",
	}, time.Now().Add(time.Hour)))
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, owedAsk, time.Now().Add(-time.Minute)))
	id := mergeForwardRowID(t, pool)
	drainAt(t, runner, 0, "the ask's attempt while only the implementer's start is queued")
	kept := publisher.keptCopies()
	if attempts, stored := publisher.snapshot(); attempts != 1 || len(stored) != 0 || len(kept) != 1 ||
		kept[0].key != record.OutboxKey(id) || runner.supervisedClaim(token).State != "" {
		t.Fatalf("before a claim exists: %d attempts, stored %+v, kept %+v; want one unclaimed keep for row %d", attempts, stored, kept, id)
	}

	machine := launchedClaimAs(t, sup, issue, issue, claim.RoleImplementer, "ses-implementer", token)
	machine.Wait()
	live := machine.Claim()
	if live.Generation != 1 || live.State != supervise.StateReady || mergeForwardRowID(t, pool) != id {
		t.Fatalf("after the first launch comes ready: %s at %d or row %d replaced", live.State, live.Generation, id)
	}
	publisher.setAbsent()
	publisher.holdBy(func() string { return live.Session })
	drainAt(t, runner, 10*time.Minute, "the first launch holds the role but has not taken the keep")
	takeWokenAsk(t, runner, publisher, owedAsk, live, id)
	drainAt(t, runner, 20*time.Minute, "a later pass after launch 1's take")
	if attempts, _ := publisher.snapshot(); attempts != 1 || outboxRowsOfKind(t, pool, issue, record.OutboxKindMergeForward) != 0 {
		t.Fatalf("after the first launch's take: %d attempts or a merge-forward row still owed; want one keep and no ask row", attempts)
	}
	outputs.requireCount(t, issue, 0)
}

// A launch that resumes the session an earlier launch was told the ask in can be told the ask a
// second time. The second ask names the same head, and its delivery changes nothing the daemon
// holds: after the second row of the ask reaches the launch the first reached, the record's ask is
// as the first left it, and the outbox holds no row more.
func TestASecondAskOfTheSameHeadChangesNothingTheDaemonHolds(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := wokenByTheAsk(t)
	comesUp(t, machine, true)
	publisher.setAbsent()
	drainAt(t, runner, 10*time.Minute, "the attempt that delivers the first ask")
	firstPublish := takeWokenAsk(t, runner, publisher, owedAsk, machine.Claim(), mergeForwardRowID(t, pool))
	recorded := func() record.PullRequest {
		t.Helper()
		var pr *record.PullRequest
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) (err error) {
			pr, err = runner.records.PullRequestOnBranch(ctx, tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
			return err
		}); err != nil || pr == nil {
			t.Fatalf("read the pull request of LEGION-208: %+v, %v", pr, err)
		}
		return *pr
	}
	first, rows := recorded(), outboxRows(t, pool)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", owedAsk, time.Now()))
	drainAt(t, runner, 20*time.Minute, "the attempt that delivers the second ask")
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || firstPublish.message != delivered[0].message || firstPublish.key == delivered[0].key {
		t.Fatalf("the retained and fresh asks are %+v and %+v, want the same ask across two distinct keys", firstPublish, delivered)
	}
	sessionsTakeDelivered(t, runner, delivered, runner.now())
	if second := recorded(); !reflect.DeepEqual(second.MergeForward, first.MergeForward) {
		t.Errorf("after the second ask the record's ask is %+v, want it as the first ask left it, %+v", second.MergeForward, first.MergeForward)
	}
	if left := outboxRows(t, pool); left != rows {
		t.Errorf("after the second ask the outbox holds %d rows of LEGION-208, want %d, as after the first", left, rows)
	}
	if first.MergeForward == nil || first.MergeForward.SentLaunch != machine.Claim().Generation {
		t.Errorf("the first ask left the record's ask %+v, want it told launch %d", first.MergeForward, machine.Claim().Generation)
	}
}

// implementersAsk is the record's ask of owedAskHead to the implementer, made in testing, as the
// act writes it.
func implementersAsk() record.MergeForward {
	return record.MergeForward{Head: owedAskHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
		Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
}

// failedWithTheAsk is mergeForwardRunnerAt's LEGION-208 standing in at, its pull request #86 open
// at owedAskHead with asked as the record's merge forward, the claim of ask's role as a failure of
// its first launch left it, the workflow behind the supervisor as wokenByTheAsk has it, and ask's
// row queued. The listener takes every publish.
func failedWithTheAsk(t *testing.T, at phase.Phase, asked record.MergeForward, ask record.MergeForwardMessage) (*outbox, *store.Pool, *holderPublisher, *supervise.Machine) {
	t.Helper()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, at, workflow.PhaseStatus(at), record.PullRequestOpen, &asked)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	token := mustClaimToken(t, "LEGION-208", ask.Role)
	machine, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: ask.Role, Generation: 1, ServingGeneration: 1, State: supervise.StateFailed,
		Failure: "launch failures ran out", Session: "ses-" + string(ask.Role), SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the failed %s's claim: %v", ask.Role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	publisher.holdBy(func() string { return machine.View().Claim.Session })
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, time.Now().Add(-time.Minute)))
	return runner, pool, publisher, machine
}

// The row carries the launch after the one last told. A row for launch 3 cannot publish to
// launch 2; it can end at the delivery bound without changing the credit for launch 2. If only
// launch 1 was told, launch 2 can take the row and gets credit only after that take.
func TestAnAskRowSentPastTheLaunchLastToldTellsOnlyALaterLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sent uint64
		want int
	}{
		{name: "the live launch was told before", sent: 2},
		{name: "the role was relaunched since", sent: 1, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked, rowAsk := implementersAsk(), owedAsk
			asked.SentLaunch, rowAsk.SentLaunch = tc.sent, tc.sent+1
			runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, asked, rowAsk)
			id := mergeForwardRowID(t, pool)
			outputs := captureNoticeOutputs(t, runner)
			if err := relaunched(machine); err != nil {
				t.Fatal(err)
			}
			live := machine.Claim()
			if live.Generation != 2 || live.Session == "" {
				t.Fatalf("the implementer is at launch %d with session %q, want launch 2 with a registered session", live.Generation, live.Session)
			}

			drainAt(t, runner, 0, "the ask row sent past the launch last told")

			attempts, delivered := publisher.snapshot()
			if attempts != tc.want || len(delivered) != tc.want {
				t.Fatalf("launch 2 had %d publish attempts and %d stored copies, want %d of each", attempts, len(delivered), tc.want)
			}
			if before := recordedSentLaunch(t, pool); before != tc.sent || mergeForwardRowID(t, pool) != id {
				t.Fatalf("before a take or the bound, credited launch %d (was %d) or replaced row %d", before, tc.sent, id)
			}
			outputs.requireCount(t, "LEGION-208", 0)
			if tc.want == 1 {
				if p := delivered[0]; p.holder != live.Session || p.topic != notify.RoleTopicPrefix+string(live.Token) ||
					p.key != record.OutboxKey(id) || !p.keep {
					t.Fatalf("stored %+v, want the original row %d for launch 2's session %q", p, id, live.Session)
				}
				sessionsTakeDelivered(t, runner, delivered, runner.now())
				drainAt(t, runner, 2*time.Minute, "a later attempt after launch 2's take")
				askToldOnce(t, pool, publisher, rowAsk, live.Generation)
				outputs.requireCount(t, "LEGION-208", 0)
			} else {
				drainAt(t, runner, noticeBound+time.Minute, "launch 3 never came before the bound")
				outputs.requireCount(t, "LEGION-208", 1)
				// The last unsendable publish can produce the fallback and still return its
				// wait. Run settlement again after that backoff, with no new delivery window.
				drainAt(t, runner, noticeBound+2*time.Minute, "settle the original ask after its fallback")
				outputs.requireCount(t, "LEGION-208", 1)
				if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); rows != 0 {
					t.Errorf("after the bound the outbox holds %d merge-forward rows, want none", rows)
				}
				if sent := recordedSentLaunch(t, pool); sent != live.Generation {
					t.Errorf("the record's ask was told launch %d, want it unchanged at launch %d", sent, live.Generation)
				}
			}
			if attempts, _ := publisher.snapshot(); attempts != tc.want {
				t.Fatalf("there were %d role publish attempts in all, want %d", attempts, tc.want)
			}
		})
	}
}

// relaunchBeforeTheEnd runs the row failedWithTheAsk queued with the operator's retry of the failed
// claim, and the ready of its new launch, made between the executor's read that ends the row and
// that end (beforeUndeliveredEnd), after between where it is set; then it runs what is still due.
// It fails the test unless that came in between once, and the ready left the row queued and wrote
// no second one: the ready left the ask to the row.
func relaunchBeforeTheEnd(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, machine *supervise.Machine, between func() error) {
	t.Helper()
	outputs := captureNoticeOutputs(t, runner)
	came := 0
	runner.beforeUndeliveredEnd = func(record.OutboxRow) {
		if came++; came > 1 {
			return
		}
		if between != nil {
			if err := between(); err != nil {
				t.Error(err)
				return
			}
		}
		if err := relaunched(machine); err != nil {
			t.Error(err)
			return
		}
		if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); rows != 1 {
			t.Errorf("after the ready of launch %d the outbox holds %d merge-forward rows of LEGION-208, want the one row still queued",
				machine.Claim().Generation, rows)
		}
	}
	drainAt(t, runner, 0, "the attempt that reads the row's end")
	if came != 1 {
		t.Fatalf("the executor read the row's end %d times, want once: the relaunch came between nothing", came)
	}
	if between == nil {
		outputs.requireCount(t, "LEGION-208", 1)
	} else {
		outputs.requireCount(t, "LEGION-208", 0)
	}
	drainAt(t, runner, 10*time.Minute, "a later attempt")
	// Storage does not finish the ask or credit the launch. Use the actual publish's take.
	// The ready hook still had to leave the pending row alone.
	_, sent := publisher.snapshot()
	sessionsTakeDelivered(t, runner, sent, runner.now())
}

// The implementer, asked to merge the base forward while the issue stays in testing, has failed
// when the ask's row runs: the executor reads the claim failed, and before the row ends the
// operator's retry relaunches the implementer and the new launch comes ready while the row is
// still queued, so that ready sends nothing. The end reads the claim again under the fact lock,
// where it holds a live launch the ask was not told, so the ask is sent to that launch, which is
// told it once. An end decided on the first read would leave the new launch told nothing.
func TestAnAskWhoseFailedClaimIsRetriedBeforeItsRowEndsReachesTheNewLaunch(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	relaunchBeforeTheEnd(t, runner, pool, publisher, machine, nil)
	askToldOnce(t, pool, publisher, owedAsk, machine.Claim().Generation)
}

// retriedIntoAFreshSession is the operator's retry of machine's failed claim into launch 2, whose
// resume of the session the claim records the runtime refuses (runtime.ErrSessionFileMissing), so
// launch 2 forgets that session and starts a fresh one in the same launch (supervise's startFresh).
// It fails the test unless launch 2 is launching with no session recorded.
func retriedIntoAFreshSession(t *testing.T, runner *outbox, machine *supervise.Machine) {
	t.Helper()
	failed := machine.Claim()
	runner.supervisor.deps.Runtime.(*fake.Runtime).ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session",
		failed.Token, runtime.ErrSessionFileMissing)})
	if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("the operator's retry of the %s: %v", failed.Role, err)
	}
	machine.Wait()
	if launching := machine.Claim(); launching.State != supervise.StateLaunching || launching.Generation != 2 || launching.Session != "" {
		t.Fatalf("after the retry the %s is %s at launch %d recording session %q, want launch 2 launching a fresh session",
			failed.Role, launching.State, launching.Generation, launching.Session)
	}
}

// freshSessionTold brings machine's launch 2 up on fresh, a session its claim never recorded,
// which registers and comes ready; runs the row's attempts while the session of launch 1 still
// holds the role, then once fresh holds it; and answers how many times fresh was told want.
func freshSessionTold(t *testing.T, runner *outbox, publisher *holderPublisher, machine *supervise.Machine, fresh, want string) int {
	t.Helper()
	token := machine.Claim().Token
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: 2},
		supervise.RequestRegister{Claim: token, Generation: 2, Session: fresh, SessionFile: t.TempDir() + "/fresh.jsonl"},
		supervise.RequestReady{Claim: token, Generation: 2, Session: fresh},
	} {
		if err := machine.Handle(context.Background(), ev); err != nil {
			t.Fatalf("bring up the %s's launch 2: handle %T: %v", machine.Claim().Role, ev, err)
		}
	}
	machine.Wait()
	drainAt(t, runner, 10*time.Minute, "an attempt while the old session still holds the role")
	if _, sent := publisher.snapshot(); len(sent) != 0 {
		t.Fatalf("Envoy still names the previous session: got %+v, want no stored copy", sent)
	}
	publisher.holdBy(func() string { return fresh })
	publisher.holds(string(token), fresh)
	drainAt(t, runner, 20*time.Minute, "an attempt once the fresh session holds the role")
	drainAt(t, runner, 30*time.Minute, "a later attempt")
	_, delivered := publisher.snapshot()
	told := 0
	for _, published := range delivered {
		if published.message == want && published.holder == fresh {
			told++
			takePublishedNotice(t, runner, published, runner.now())
		}
	}
	if told != 0 {
		drainAt(t, runner, 30*time.Minute, "the fresh session's take")
	}
	return told
}

// The ask's row runs while the implementer's launch 2 is still coming up and the listener still
// names the session of launch 1 as the role's holder: that session's process died, and its clean
// stop at the listener has not landed (the daemon's stop of a session is asynchronous and may
// fail, leaving the registration until it expires). Launch 2 cannot resume that session and starts
// a fresh one in the same launch (supervise's startFresh), which registers and comes ready, and
// claims the role only later. A copy stored for the old session tells launch 2 nothing, so the
// fresh session is told the ask once, by the row, once it holds the role, and the record keeps
// launch 2 as the one told. Crediting launch 2 with the copy the old session took would leave the
// fresh session told nothing.
func TestAnAskReachesTheFreshSessionOfTheLaunchWhileTheOldSessionHoldsTheRole(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	publisher.holdBy(func() string { return "ses-implementer" })
	publisher.holds(string(machine.Claim().Token), "ses-implementer")
	retriedIntoAFreshSession(t, runner, machine)
	drainAt(t, runner, 0, "the ask's attempt while launch 2 comes up")
	want := owedAsk.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false)
	if told := freshSessionTold(t, runner, publisher, machine, "ses-fresh-implementer", want); told != 1 {
		_, delivered := publisher.snapshot()
		t.Errorf("the fresh session of launch 2 was told the ask %d times (every delivery: %+v), want once", told, delivered)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); rows != 0 {
		t.Errorf("the outbox holds %d merge-forward rows of LEGION-208, want none", rows)
	}
	if sent := recordedSentLaunch(t, pool); sent != 2 {
		t.Errorf("the record's ask was told launch %d, want launch 2", sent)
	}
}

// A merge-queue removal is the merger's to read, and is delivered as a merge forward's message is
// (deliverHeld): its row runs while the merger's launch 2 is still coming up and the listener still
// names the session of launch 1 as the role's holder. Launch 2 cannot resume that session and
// starts a fresh one in the same launch, which registers and comes ready, and claims the role only
// later. A copy stored for the old session tells launch 2 nothing, so the row waits, and the fresh
// session is told the removal once it holds the role. A row that ended on the copy the old session
// took would leave the merger never told that its pull request left the merge queue.
func TestARemovalReachesTheFreshSessionOfTheMergersLaunchWhileTheOldSessionHoldsTheRole(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Merging, workflow.PhaseStatus(phase.Merging), record.PullRequestOpen, nil)
	token := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	machine, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1, State: supervise.StateFailed,
		Failure: "deaths with work outstanding ran out", Session: "ses-merger", SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the failed merger's claim: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	removal := record.MergeQueueRemoval{Number: 86, Head: "sha-1"}
	publisher.holdBy(func() string { return "ses-merger" })
	publisher.holds(string(token), "ses-merger")
	retriedIntoAFreshSession(t, runner, machine)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", removal, time.Now().Add(-time.Minute)))
	drainAt(t, runner, 0, "the removal's attempt while launch 2 comes up")
	if told := freshSessionTold(t, runner, publisher, machine, "ses-fresh-merger", removal.Message("LEGION-208", "acme/widgets")); told != 1 {
		_, delivered := publisher.snapshot()
		t.Errorf("the fresh session of the merger's launch 2 was told the removal %d times (every delivery: %+v), want once", told, delivered)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeQueueRemoval); rows != 0 {
		t.Errorf("the outbox holds %d merge-queue removal rows of LEGION-208, want none", rows)
	}
}

// The merger was asked to merge the base forward in merging, and the architect moved the issue
// back to accepting, where that ask is owed to nobody, before the ask's row ran; the merger's
// claim has failed. The row's attempt reads that the workflow no longer delivers it. Before the
// row ends, the issue stands in merging again, where the ask is owed once more: the test seeds the
// issue there (seedIssueAt) rather than moving it through the engine, and a move
// through the engine would send nothing for this claim, since a failed claim reads as launch 0 at
// the move (askMergerAtEntry). The operator's retry relaunches the merger, whose new launch comes
// ready while the row is still queued and sends nothing. The end reads the ask's owing again
// under the fact lock, so the merger's new launch is told the ask once.
func TestAMergersAskOwedAgainBeforeItsRowEndsReachesItsNewLaunch(t *testing.T) {
	t.Parallel()
	ask := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: owedAskHead, Base: "main",
		Phase: phase.Merging, PullRequest: 86, Why: record.ConflictMergeNext}
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Accepting, record.MergeForward{Head: owedAskHead, Base: "main",
		Role: claim.RoleMerger, Phase: phase.Merging, Why: record.ConflictMergeNext, AskedAt: time.Now()}, ask)
	relaunchBeforeTheEnd(t, runner, pool, publisher, machine, func() error {
		return store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := runner.records.Issue(ctx, tx, "LEGION-208")
			if err != nil || issue == nil {
				return fmt.Errorf("read LEGION-208 to move it into merging: %+v, %w", issue, err)
			}
			issue.Status = workflow.PhaseStatus(phase.Merging)
			_, err = seedIssueAt(ctx, tx, runner.records, *issue, phase.Merging)
			return err
		})
	})
	askToldOnce(t, pool, publisher, ask, machine.Claim().Generation)
}

// endHeld runs before once, at the first issue read after the named ask's transaction acquired
// the fact lock, finished its leased row, and read the launch (endMergeForwardAsk).
type endHeld struct {
	record.Store
	id     int64
	before func()
	ending pgx.Tx
}

func (s *endHeld) run() {
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
}

func (s *endHeld) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	if id == s.id && s.before != nil {
		s.ending = tx
	}
	return s.Store.FinishLeasedOutbox(ctx, tx, id, leaseToken)
}

func (s *endHeld) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if s.ending != nil && tx == s.ending {
		s.ending = nil
		s.run()
	}
	return s.Store.Issue(ctx, tx, key)
}

// factLockWaitedOn is whether a backend of pool's database waits for an advisory lock now: the
// fact lock is the one such lock the rig's facts and its outbox take.
func factLockWaitedOn(pool *store.Pool) bool {
	var waiting int
	err := pool.QueryRow(context.Background(), `select count(*) from pg_locks
		where locktype = 'advisory' and not granted
		  and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting)
	return err == nil && waiting > 0
}

// The implementer's claim has failed when the ask's row runs, and is still failed at every read
// of the executor's, the last of them under the fact lock that holds the row's end. After those
// reads and before the end commits, the operator's retry relaunches the implementer, and the new
// launch's ready waits for the lock; applied once the end has committed, the ready finds no row of
// the ask queued and sends the ask itself, so the new launch is told it once. A ready that read the
// row before its end landed would leave the ask to a row that never reached the launch.
func TestAReadyThatComesWhileAnAsksRowEndsAtAFailedClaimSendsTheAsk(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	oldID := mergeForwardRowID(t, pool)
	outputs := captureNoticeOutputs(t, runner)
	held := &endHeld{Store: runner.records, id: oldID}
	runner.records = held
	readied := make(chan error, 1)
	bound := testwait.Bounded(t, 30*time.Second, time.Second)
	held.before = func() {
		go func() { readied <- relaunched(machine) }()
		if !testwait.Holds(bound, 10*time.Millisecond, func() bool { return len(readied) > 0 || factLockWaitedOn(pool) }) || len(readied) != 0 {
			t.Errorf("the new launch's ready did not wait on the fact lock before row %d's transaction committed", oldID)
		}
	}
	drainAt(t, runner, 0, "the attempt that ends the row at the failed claim")
	if held.before != nil {
		t.Fatalf("the row's end ran nothing between its reads and its commit: the relaunch came between nothing")
	}
	select {
	case err := <-readied:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(bound):
		t.Fatalf("the relaunch had not come ready %s after the row's end", bound)
	}
	outputs.requireCount(t, "LEGION-208", 1)
	id := mergeForwardRowID(t, pool)
	live := machine.Claim()
	if id == oldID || live.Generation != 2 || live.Session == "" || recordedSentLaunch(t, pool) != 0 {
		t.Fatalf("after ready: row %d, launch %d/%q; want a new ask for launch 2 and no credit for the failed claim", id, live.Generation, live.Session)
	}
	drainAt(t, runner, 10*time.Minute, "the attempt after the new launch's ready")
	attempts, sent := publisher.snapshot()
	if attempts != 1 || len(sent) != 1 || sent[0].key != record.OutboxKey(id) ||
		sent[0].topic != notify.RoleTopicPrefix+string(live.Token) || sent[0].holder != live.Session || !sent[0].keep {
		t.Fatalf("stored %+v, want one ask for launch 2 under new row %d's key", sent, id)
	}
	if recordedSentLaunch(t, pool) != 0 || mergeForwardRowID(t, pool) != id {
		t.Fatalf("storage credited the ask or replaced row %d before launch 2's take", id)
	}
	sessionsTakeDelivered(t, runner, sent, runner.now())
	drainAt(t, runner, 20*time.Minute, "a later pass after launch 2's take")
	askToldOnce(t, pool, publisher, owedAsk, live.Generation)
	if attempts, _ := publisher.snapshot(); attempts != 1 {
		t.Fatalf("the failed claim and its replacement made %d role publish attempts, want one", attempts)
	}
	outputs.requireCount(t, "LEGION-208", 1)
}

// endedAndRetried is an operator's stop of machine's live claim, which retires it, and the
// operator's retry, which relaunches it; with ready, the new launch is brought up through its
// ready too.
func endedAndRetried(machine *supervise.Machine, ready bool) error {
	told := machine.Claim()
	if err := machine.Handle(context.Background(), supervise.RequestStop{Claim: told.Token, By: supervise.SuspendedByOperator}); err != nil {
		return fmt.Errorf("the operator's stop of the %s's launch %d: %w", told.Role, told.Generation, err)
	}
	machine.Wait()
	if !ready {
		if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: told.Token, By: supervise.SuspendedByOperator}); err != nil {
			return fmt.Errorf("the operator's retry of the %s: %w", told.Role, err)
		}
		machine.Wait()
		return nil
	}
	return relaunched(machine)
}

// toldAtTwoLaunches fails the test unless the implementer was told the ask twice in all, once at
// each of its launches the publish of the ask's first row straddled, the outbox holds no
// merge-forward row of LEGION-208 any more, and the record's ask keeps the later launch.
func toldAtTwoLaunches(t *testing.T, pool *store.Pool, publisher *holderPublisher, first, second uint64) {
	t.Helper()
	_, delivered := publisher.snapshot()
	want := owedAsk.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false)
	if len(delivered) != 2 || delivered[0].message != want || delivered[1].message != want {
		t.Errorf("the implementer was told %d messages (%+v), want the ask once at its launch %d and once at its launch %d",
			len(delivered), delivered, first, second)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); rows != 0 {
		t.Errorf("the outbox holds %d merge-forward rows of LEGION-208, want none", rows)
	}
	if sent := recordedSentLaunch(t, pool); sent != second {
		t.Errorf("the record's ask was told launch %d, want launch %d", sent, second)
	}
}

// The operator stops launch 2 and starts launch 3 between Envoy storing the ask and returning
// its answer. Launch 2's take settles first, before launch 3 registers or comes ready. It must
// credit launch 2 only, so launch 3 still gets its own ask.
func TestAnAskDeliveredAsItsLaunchEndsIsSentToTheNextLaunch(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	if err := relaunched(machine); err != nil {
		t.Fatal(err)
	}
	first := machine.Claim()
	firstID := mergeForwardRowID(t, pool)
	var ended error
	var taken time.Time
	runner.notices = &afterKeptStore{holderPublisher: publisher, then: func() {
		taken = time.Now().UTC()
		ended = endedAndRetried(machine, false)
	}}
	drainAt(t, runner, 0, "store the ask and end launch 2 before returning the answer")
	if ended != nil {
		t.Fatal(ended)
	}
	second := machine.Claim()
	if first.Generation != 2 || first.Session == "" || taken.IsZero() ||
		second.Generation != 3 || second.State != supervise.StateLaunching || second.Session != first.Session {
		t.Fatalf("take at %s, launch %d/%q then %s at launch %d/%q; want the successor still launching on the same session",
			taken, first.Generation, first.Session, second.State, second.Generation, second.Session)
	}
	topic := notify.RoleTopicPrefix + string(first.Token)
	attempts, sent := publisher.snapshot()
	if attempts != 1 || len(sent) != 1 || sent[0].topic != topic || sent[0].key != record.OutboxKey(firstID) ||
		sent[0].holder != first.Session || !sent[0].keep {
		t.Fatalf("stored %+v, want one ask for launch 2 under row %d's key", sent, firstID)
	}
	if credit := recordedSentLaunch(t, pool); credit != 0 || mergeForwardRowID(t, pool) != firstID {
		t.Fatalf("storage credited launch %d or replaced row %d before the take", credit, firstID)
	}
	reportNoticeTakenBy(t, runner, sent[0], first, taken)
	drainAt(t, runner, time.Minute, "settle launch 2's take before launch 3 comes ready")
	if credit := recordedSentLaunch(t, pool); credit != first.Generation {
		t.Fatalf("the delayed take credited launch %d, want launch %d", credit, first.Generation)
	}
	if _, found := outboxRowOf(t, pool, firstID); found {
		t.Fatalf("the first ask row %d still stands after its take", firstID)
	}

	comesUp(t, machine, true)
	second = machine.Claim()
	secondID := mergeForwardRowID(t, pool)
	drainAt(t, runner, 2*time.Minute, "store the ask after launch 3's ready")
	attempts, sent = publisher.snapshot()
	if attempts != 2 || len(sent) != 2 || sent[1].topic != topic || sent[1].key != record.OutboxKey(secondID) ||
		sent[1].holder != second.Session || !sent[1].keep {
		t.Fatalf("stored %+v, want the ask once under each of row %d and row %d's keys", sent, firstID, secondID)
	}
	if second.Generation != 3 || recordedSentLaunch(t, pool) != first.Generation || mergeForwardRowID(t, pool) != secondID {
		t.Fatalf("launch 3's stored ask row %d was replaced or credited before its take", secondID)
	}
	sessionsTakeDelivered(t, runner, sent[1:], runner.now())
	drainAt(t, runner, 3*time.Minute, "a later pass after both takes")
	toldAtTwoLaunches(t, pool, publisher, first.Generation, second.Generation)
	if attempts, _ := publisher.snapshot(); attempts != 2 {
		t.Fatalf("there were %d role publish attempts, want one for each launch", attempts)
	}
}

// Launch 3 becomes ready after Envoy stored the ask for launch 2 but before the publish
// returns. Its ready leaves the original row alone. The delayed take credits launch 2
// even when the session is reused, and settlement sends the still-owed ask to launch 3.
func TestAnAskDeliveredWhileItsRoleIsRelaunchedIsSentToTheNewLaunch(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	if err := relaunched(machine); err != nil {
		t.Fatal(err)
	}
	first := machine.Claim()
	firstID := mergeForwardRowID(t, pool)
	var ended error
	var taken time.Time
	runner.notices = &afterKeptStore{holderPublisher: publisher, then: func() {
		taken = time.Now().UTC()
		if ended = endedAndRetried(machine, true); ended == nil && mergeForwardRowID(t, pool) != firstID {
			ended = fmt.Errorf("ready replaced merge-forward row %d before its take", firstID)
		}
	}}
	drainAt(t, runner, 0, "store the ask before the ready of its successor")
	if ended != nil {
		t.Fatal(ended)
	}
	second := machine.Claim()
	if taken.IsZero() || first.Generation != 2 || second.Generation != 3 || first.Session == "" || second.Session != first.Session {
		t.Fatalf("take at %s, launch %d/%q then %d/%q; want launch 3 to reuse launch 2's session", taken, first.Generation, first.Session, second.Generation, second.Session)
	}
	want := owedAsk.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false)
	topic := notify.RoleTopicPrefix + string(first.Token)
	attempts, sent := publisher.snapshot()
	if attempts != 1 || len(sent) != 1 || sent[0].key != record.OutboxKey(firstID) ||
		sent[0].topic != topic || sent[0].holder != first.Session || sent[0].message != want || !sent[0].keep {
		t.Fatalf("stored %+v after launch 3's ready, want one ask under row %d's key for launch 2", sent, firstID)
	}
	if credit := recordedSentLaunch(t, pool); credit != 0 || mergeForwardRowID(t, pool) != firstID {
		t.Fatalf("before launch 2's take is applied, credit is %d or row %d was replaced", credit, firstID)
	}
	reportNoticeTakenBy(t, runner, sent[0], first, taken)
	drainAt(t, runner, time.Minute, "apply launch 2's delayed take after launch 3 is ready")
	if credit := recordedSentLaunch(t, pool); credit != first.Generation {
		t.Fatalf("the delayed take credited launch %d, want launch %d", credit, first.Generation)
	}
	secondID := mergeForwardRowID(t, pool)
	if secondID == firstID {
		t.Fatalf("the original ask row %d remains after its take", firstID)
	}
	drainAt(t, runner, 2*time.Minute, "store the ask still owed to launch 3")
	attempts, sent = publisher.snapshot()
	if attempts != 2 || len(sent) != 2 || sent[1].key != record.OutboxKey(secondID) ||
		sent[1].topic != topic || sent[1].holder != second.Session || sent[1].message != want || !sent[1].keep {
		t.Fatalf("stored %+v, want the same ask once under new row %d's key for launch 3", sent, secondID)
	}
	if credit := recordedSentLaunch(t, pool); credit != first.Generation {
		t.Fatalf("storing launch 3's ask changed the credit to %d, want launch %d until its take", credit, first.Generation)
	}
	sessionsTakeDelivered(t, runner, sent[1:], runner.now())
	drainAt(t, runner, 3*time.Minute, "a later pass after both takes")
	toldAtTwoLaunches(t, pool, publisher, first.Generation, second.Generation)
	if attempts, _ := publisher.snapshot(); attempts != 2 {
		t.Fatalf("there were %d role publish attempts, want one for each launch", attempts)
	}
}

// An operator's stop of the implementer, asked to merge the base forward while the issue stays in
// testing, retires its claim: the stop moves no issue, the merge stays owed to the implementer and
// the tester stays held. The operator's retry relaunches the implementer, and the ready of that
// launch sends the ask once.
func TestAnAskOwedToAStoppedClaimIsSentAgainAtItsRelaunch(t *testing.T) {
	t.Parallel()
	rig := newOwedAskRig(t)
	if recorder := rig.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.implementer)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	rig.relaunchSendsTheOwedAskOnce("the operator's stop")
}

// The implementer, asked to merge the base forward while the issue stays in testing, reports its
// own exit, which retires its claim: the merge stays owed to the implementer and the tester stays
// held. The operator's retry relaunches the implementer, and the ready of that launch sends the
// ask once.
func TestAnAskOwedToAClaimThatExitedIsSentAgainAtItsRelaunch(t *testing.T) {
	t.Parallel()
	rig := newOwedAskRig(t)
	rig.must(supervise.RequestExit{Claim: rig.implementer, Generation: rig.machine.Claim().Generation, Session: oldSession,
		Reason: "the agent ended its session"})
	rig.relaunchSendsTheOwedAskOnce("the implementer's exit")
}

// relaunchSendsTheOwedAskOnce is what follows an end of the implementer's claim, named by ended,
// while the ask is owed: the claim is retired and the end queued no ask, the issue is still in
// testing and the tester still held; then the operator's retry relaunches the implementer, the
// ready of its new launch queues the ask once, carrying that launch, and leaves the record's ask
// told the launch before until the row's delivery, and the tester is still held.
func (r *freshSessionRig) relaunchSendsTheOwedAskOnce(ended string) {
	r.t.Helper()
	retired := r.machine.Claim()
	if retired.State != supervise.StateRetired {
		r.t.Fatalf("after %s the implementer is %s, want retired", ended, retired.State)
	}
	if current, from := r.recordedPhase(); current != phase.Testing || from != "" {
		r.t.Fatalf("after %s the issue is in %s held from %q, want testing and not held", ended, current, from)
	}
	if asks := r.queuedMergeForwards(); len(asks) != 0 {
		r.t.Fatalf("after %s the outbox holds the merge-forward messages %+v, want none", ended, asks)
	}
	r.testerHeld("after " + ended)
	told := r.recordedAsk().SentLaunch

	if recorder := r.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(r.implementer)+"/retry", nil); recorder.Code != http.StatusOK &&
		recorder.Code != http.StatusAccepted {
		r.t.Fatalf("the operator's retry of the implementer = %d, want 200 or 202; body %s", recorder.Code, recorder.Body)
	}
	r.machine.Wait()
	if got := r.machine.Claim(); got.State != supervise.StateLaunching || got.Generation <= retired.Generation {
		r.t.Fatalf("after the retry the implementer is %s at launch %d, want it launching past launch %d", got.State, got.Generation, retired.Generation)
	}
	r.register(oldSession, oldSessionFile)
	launch := r.machine.Claim().Generation

	want := []record.MergeForwardMessage{{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: owedAskHead, Base: "main",
		Phase: phase.Testing, Repo: "acme/widgets", PullRequest: 86, Why: record.ConflictCheckNotGreen, SentLaunch: launch}}
	if asks := r.queuedMergeForwards(); !reflect.DeepEqual(asks, want) {
		r.t.Errorf("after the ready of the implementer's launch %d the outbox holds the merge-forward messages %+v, want %+v", launch, asks, want)
	}
	if asked := r.recordedAsk(); asked.SentLaunch != told {
		r.t.Errorf("after the ready of the implementer's launch %d the record's ask is %+v, want it still told launch %d: the row's delivery records launch %d",
			launch, asked, told, launch)
	}
	r.testerHeld("after the relaunch")
}

// queuedMergeForwards is every merge-forward message the outbox holds for the rig's issue, oldest
// first, each as the outbox decodes it.
func (r *freshSessionRig) queuedMergeForwards() []record.MergeForwardMessage {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select id, kind, issue, payload from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindMergeForward), r.issue.Key)
	if err != nil {
		r.t.Fatalf("read the merge-forward rows: %v", err)
	}
	defer rows.Close()
	var messages []record.MergeForwardMessage
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			r.t.Fatalf("scan a merge-forward row: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Fatalf("decode merge-forward row %d: %v", row.ID, err)
		}
		messages = append(messages, payload.(record.MergeForwardMessage))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the merge-forward rows: %v", err)
	}
	return messages
}

// recordedAsk is the merge forward the record holds for the rig's issue's pull request.
func (r *freshSessionRig) recordedAsk() record.MergeForward {
	r.t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		pr, err = r.records.PullRequestOnBranch(ctx, tx, r.issue.Key, claim.IssueBranch(r.issue.Key))
		return err
	}); err != nil {
		r.t.Fatalf("read the pull request of %s: %v", r.issue.Key, err)
	}
	if pr == nil || pr.MergeForward == nil {
		r.t.Fatalf("the record holds the pull request %+v of %s, want one holding a merge forward", pr, r.issue.Key)
	}
	return *pr.MergeForward
}

// testerHeld fails the test unless the merge of owedAskHead is still owed where the issue stands,
// at when: the tester's hold is still one the executor delivers (workflow.MergeForwardAt, the rule
// it reads at each attempt of a row), and the record's ask has neither landed nor been withdrawn.
func (r *freshSessionRig) testerHeld(when string) {
	r.t.Helper()
	var left string
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		_, _, left, err = workflow.MergeForwardAt(ctx, r.records, tx, r.runner.deployment, r.issue.Key, record.MergeForwardMessage{PullRequest: 86, Role: claim.RoleTester, Step: record.MergeForwardHold, Head: owedAskHead})
		return err
	}); err != nil {
		r.t.Fatalf("read the rule of the tester's hold: %v", err)
	}
	if left != "" {
		r.t.Errorf("%s the tester's hold of %s is no longer delivered (%s), want the tester held", when, owedAskHead, left)
	}
	if asked := r.recordedAsk(); asked.Landed != "" || asked.Withdrawn || asked.Asked() != claim.RoleImplementer {
		r.t.Errorf("%s the record's ask is %+v, want the implementer's, neither landed nor withdrawn", when, asked)
	}
}
