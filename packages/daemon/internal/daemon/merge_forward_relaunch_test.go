package daemon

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

const owedAskHead = "sha-1"

func newOwedAskRig(t *testing.T) *freshSessionRig {
	t.Helper()
	rig := newFreshSessionRig(t, nil)
	rig.issue.Phase, rig.issue.Status = phase.Testing, "testing"
	asked := &record.MergeForward{Head: owedAskHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
		Why: record.ConflictCheckNotGreen, AskedAt: time.Now(), SentLaunch: rig.machine.Claim().Generation}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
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

var owedAsk = record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: owedAskHead, Base: "main",
	Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}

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
	publisher.holdBy(func() string { return machine.View().Claim.Session })
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", owedAsk, time.Now().Add(-time.Minute)))
	drainAt(t, runner, 0, "the ask's first attempt")
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	if held := machine.Claim(); held.Released() || held.Generation < 2 {
		t.Fatalf("after the ask's first attempt the implementer is %s at launch %d, want it woken into a new launch", held.State, held.Generation)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("the ask's first attempt made %d publishes, want none before the woken launch registers", attempts)
	}
	return runner, pool, publisher, machine
}

func takeStoredAsk(t *testing.T, runner *outbox, publisher *holderPublisher, ask record.MergeForwardMessage, held supervise.Claim, id int64) outboxPublish {
	t.Helper()
	topic := notify.RoleTopicPrefix + string(held.Token)
	want := ask.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false)
	var stored []outboxPublish
	_, sent := publisher.snapshot()
	for _, p := range sent {
		if p.topic == topic {
			stored = append(stored, p)
		}
	}
	if len(stored) != 1 || stored[0].key != rowKey(t, runner.pool, id) || stored[0].message != want ||
		held.Session == "" || stored[0].holder != held.Session || !stored[0].keep {
		t.Fatalf("Envoy stored %+v on %s, want the ask once under row %d's key for launch %d's session %q",
			stored, held.Token, id, held.Generation, held.Session)
	}
	for _, p := range publisher.keptCopies() {
		if p.topic == topic {
			t.Fatalf("Envoy kept %+v for a later holder of %s, want no copy published before the launch registered", p, held.Token)
		}
	}
	if before := recordedSentLaunch(t, runner.pool); before != 0 || mergeForwardRowID(t, runner.pool) != id {
		t.Fatalf("storage credited launch %d or replaced row %d before the take", before, id)
	}
	reportNoticeTakenBy(t, runner, stored[0], held, runner.now())
	runNoticeRuntime(t, runner)
	if launch := recordedSentLaunch(t, runner.pool); launch != held.Generation {
		t.Fatalf("the take credited launch %d, want launch %d, the one the ask was stored for", launch, held.Generation)
	}
	return stored[0]
}

func comesUp(t *testing.T, machine *supervise.Machine, ready bool) {
	t.Helper()
	if err := launchComesUp(t, machine, ready); err != nil {
		t.Fatal(err)
	}
}

func launchComesUp(t *testing.T, machine *supervise.Machine, ready bool) error {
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
	return decisionsEnded(t, machine)
}

func decisionsEnded(t *testing.T, machine *supervise.Machine) error {
	bound := testwait.Context(t)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		machine.Wait()
	}()
	select {
	case <-ended:
		return nil
	case <-bound.Done():
		return fmt.Errorf("gave up waiting for the machine's decisions in flight to end: %w", bound.Err())
	}
}

func relaunched(t *testing.T, machine *supervise.Machine) error {
	ended := machine.Claim()
	if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: ended.Token, By: supervise.SuspendedByOperator}); err != nil {
		return fmt.Errorf("the operator's retry of the %s: %w", ended.Role, err)
	}
	if err := decisionsEnded(t, machine); err != nil {
		return err
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Generation <= ended.Generation {
		return fmt.Errorf("after the retry the %s is %s at launch %d, want it launching past launch %d", ended.Role, got.State,
			got.Generation, ended.Generation)
	}
	return launchComesUp(t, machine, true)
}

func askToldOnce(t *testing.T, pool *store.Pool, publisher *holderPublisher, ask record.MergeForwardMessage, launch uint64) {
	t.Helper()
	want := ask.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false)
	if ask.Role == claim.RoleMerger && ask.Phase == phase.Merging {
		want = supervise.MergingTask(want, "LEGION-208", false)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].message != want {
		t.Errorf("the %s was told %d messages (%+v), want the ask once, at its launch %d", ask.Role, len(delivered), delivered, launch)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward); rows != 0 {
		t.Errorf("the outbox holds %d merge-forward rows of LEGION-208, want none: no second ask", rows)
	}
	if sent := recordedSentLaunch(t, pool); sent != launch {
		t.Errorf("the record's ask was sent at launch %d, want launch %d, the one it was told to", sent, launch)
	}
}

func recordedSentLaunch(t *testing.T, pool *store.Pool) uint64 {
	t.Helper()
	var sent uint64
	if err := pool.QueryRow(context.Background(), `select coalesce((merge_forward->>'sentLaunch')::bigint, 0) from pull_requests where issue = 'LEGION-208'`).
		Scan(&sent); err != nil {
		t.Fatalf("read the record's ask: %v", err)
	}
	return sent
}

func TestAnAskWhoseRowWakesItsRoleIsToldOnce(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := wokenByTheAsk(t)
	id := mergeForwardRowID(t, pool)
	comesUp(t, machine, true)
	publisher.setAbsent()
	drainAt(t, runner, 10*time.Minute, "the attempt once the woken session holds the role")
	takeStoredAsk(t, runner, publisher, owedAsk, machine.Claim(), id)
	drainAt(t, runner, 20*time.Minute, "a later attempt")
	askToldOnce(t, pool, publisher, owedAsk, machine.Claim().Generation)
}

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
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, record.SuperviseRequest{
		Op: "start", Claim: token, Tree: issue, Role: claim.RoleImplementer, Generation: 1, Task: "start the implementer",
	}, time.Now().Add(time.Hour)))
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, owedAsk, time.Now().Add(-time.Minute)))
	id := mergeForwardRowID(t, pool)
	drainAt(t, runner, 0, "the ask's attempt while only the implementer's start is queued")
	if attempts, _ := publisher.snapshot(); attempts != 0 || mergeForwardRowID(t, pool) != id || runner.supervisedClaim(token).State != "" {
		t.Fatalf("before a claim exists: %d publish attempts, or row %d replaced, or a claim made; want the ask owed with nothing published", attempts, id)
	}
	outputs.requireCount(t, issue, 0)

	machine := launchedClaimAs(t, sup, issue, issue, claim.RoleImplementer, "ses-implementer", token)
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	live := machine.Claim()
	if live.Generation != 1 || live.State != supervise.StateReady || mergeForwardRowID(t, pool) != id {
		t.Fatalf("after the first launch comes ready: %s at %d or row %d replaced", live.State, live.Generation, id)
	}
	publisher.setAbsent()
	publisher.holdBy(func() string { return live.Session })
	drainAt(t, runner, 10*time.Minute, "the attempt once the first launch holds the role")
	takeStoredAsk(t, runner, publisher, owedAsk, live, id)
	drainAt(t, runner, 20*time.Minute, "a later pass after launch 1's take")
	if attempts, _ := publisher.snapshot(); attempts != 1 {
		t.Fatalf("after the first launch's take: %d publish attempts, want the one stored ask", attempts)
	}
	askToldOnce(t, pool, publisher, owedAsk, live.Generation)
	outputs.requireCount(t, issue, 0)
}

func TestASecondAskOfTheSameHeadChangesNothingTheDaemonHolds(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := wokenByTheAsk(t)
	comesUp(t, machine, true)
	publisher.setAbsent()
	drainAt(t, runner, 10*time.Minute, "the attempt that delivers the first ask")
	firstPublish := takeStoredAsk(t, runner, publisher, owedAsk, machine.Claim(), mergeForwardRowID(t, pool))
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
	secondKey := rowKey(t, pool, mergeForwardRowID(t, pool))
	drainAt(t, runner, 20*time.Minute, "the attempt that delivers the second ask")
	_, delivered := publisher.snapshot()
	if len(delivered) != 2 || delivered[0].key != firstPublish.key || delivered[1].key != secondKey ||
		delivered[1].message != firstPublish.message || delivered[1].key == firstPublish.key {
		t.Fatalf("the implementer was told %+v, want the ask of %+v again under the second row's key", delivered, firstPublish)
	}
	sessionsTakeDelivered(t, runner, delivered[1:], runner.now())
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

func implementersAsk() record.MergeForward {
	return record.MergeForward{Head: owedAskHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
		Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
}

func failedWithTheAsk(t *testing.T, at phase.Phase, asked record.MergeForward, ask record.MergeForwardMessage) (*outbox, *store.Pool, *holderPublisher, *supervise.Machine) {
	t.Helper()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, at, workflow.PhaseStatus(at), record.PullRequestOpen, &asked)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	token := mustClaimToken(t, "LEGION-208", ask.Role)
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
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
			wantKey := rowKey(t, pool, id)
			outputs := captureNoticeOutputs(t, runner)
			if err := relaunched(t, machine); err != nil {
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
					p.key != wantKey || !p.keep {
					t.Fatalf("stored %+v, want the original row %d for launch 2's session %q", p, id, live.Session)
				}
				sessionsTakeDelivered(t, runner, delivered, runner.now())
				drainAt(t, runner, 2*time.Minute, "a later attempt after launch 2's take")
				askToldOnce(t, pool, publisher, rowAsk, live.Generation)
				outputs.requireCount(t, "LEGION-208", 0)
			} else {
				drainAt(t, runner, noticeBound+time.Minute, "launch 3 never came before the bound")
				outputs.requireCount(t, "LEGION-208", 1)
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
		if err := relaunched(t, machine); err != nil {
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
	_, sent := publisher.snapshot()
	sessionsTakeDelivered(t, runner, sent, runner.now())
}

func TestAnAskWhoseFailedClaimIsRetriedBeforeItsRowEndsReachesTheNewLaunch(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	relaunchBeforeTheEnd(t, runner, pool, publisher, machine, nil)
	askToldOnce(t, pool, publisher, owedAsk, machine.Claim().Generation)
}

func retriedIntoAFreshSession(t *testing.T, runner *outbox, machine *supervise.Machine) {
	t.Helper()
	failed := machine.Claim()
	runner.supervisor.deps.Runtime.(*fake.Runtime).ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session",
		failed.Token, runtime.ErrSessionFileMissing)})
	if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("the operator's retry of the %s: %v", failed.Role, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if launching := machine.Claim(); launching.State != supervise.StateLaunching || launching.Generation != 2 || launching.Session != "" {
		t.Fatalf("after the retry the %s is %s at launch %d recording session %q, want launch 2 launching a fresh session",
			failed.Role, launching.State, launching.Generation, launching.Session)
	}
}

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
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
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

func TestARemovalReachesTheFreshSessionOfTheMergersLaunchWhileTheOldSessionHoldsTheRole(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Merging, workflow.PhaseStatus(phase.Merging), record.PullRequestOpen, nil)
	token := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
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
	if told := freshSessionTold(t, runner, publisher, machine, "ses-fresh-merger", supervise.MergingTask(removal.Message("LEGION-208", "acme/widgets"), "LEGION-208", false)); told != 1 {
		_, delivered := publisher.snapshot()
		t.Errorf("the fresh session of the merger's launch 2 was told the removal %d times (every delivery: %+v), want once", told, delivered)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeQueueRemoval); rows != 0 {
		t.Errorf("the outbox holds %d merge-queue removal rows of LEGION-208, want none", rows)
	}
}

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

func factLockWaitedOn(pool *store.Pool) bool {
	if pool.FactGateWaiting() > 0 {
		return true
	}
	var waiting int
	err := pool.QueryRow(context.Background(), `select count(*) from pg_locks
		where locktype = 'advisory' and not granted
		  and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting)
	return err == nil && waiting > 0
}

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
		go func() { readied <- relaunched(t, machine) }()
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
	wantKey := rowKey(t, pool, id)
	live := machine.Claim()
	if id == oldID || live.Generation != 2 || live.Session == "" || recordedSentLaunch(t, pool) != 0 {
		t.Fatalf("after ready: row %d, launch %d/%q; want a new ask for launch 2 and no credit for the failed claim", id, live.Generation, live.Session)
	}
	drainAt(t, runner, 10*time.Minute, "the attempt after the new launch's ready")
	attempts, sent := publisher.snapshot()
	if attempts != 1 || len(sent) != 1 || sent[0].key != wantKey ||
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

func endedAndRetried(t *testing.T, machine *supervise.Machine, ready bool) error {
	told := machine.Claim()
	if err := machine.Handle(context.Background(), supervise.RequestStop{Claim: told.Token, By: supervise.SuspendedByOperator}); err != nil {
		return fmt.Errorf("the operator's stop of the %s's launch %d: %w", told.Role, told.Generation, err)
	}
	if err := decisionsEnded(t, machine); err != nil {
		return err
	}
	if !ready {
		if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: told.Token, By: supervise.SuspendedByOperator}); err != nil {
			return fmt.Errorf("the operator's retry of the %s: %w", told.Role, err)
		}
		return decisionsEnded(t, machine)
	}
	return relaunched(t, machine)
}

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

func TestAnAskDeliveredAsItsLaunchEndsIsSentToTheNextLaunch(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	if err := relaunched(t, machine); err != nil {
		t.Fatal(err)
	}
	first := machine.Claim()
	firstID := mergeForwardRowID(t, pool)
	firstKey := rowKey(t, pool, firstID)
	var ended error
	var taken time.Time
	runner.notices = &afterKeptStore{holderPublisher: publisher, then: func() {
		taken = time.Now().UTC()
		ended = endedAndRetried(t, machine, false)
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
	if attempts != 1 || len(sent) != 1 || sent[0].topic != topic || sent[0].key != firstKey ||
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
	secondKey := rowKey(t, pool, secondID)
	drainAt(t, runner, 2*time.Minute, "store the ask after launch 3's ready")
	attempts, sent = publisher.snapshot()
	if attempts != 2 || len(sent) != 2 || sent[1].topic != topic || sent[1].key != secondKey ||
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

func TestAnAskDeliveredWhileItsRoleIsRelaunchedIsSentToTheNewLaunch(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	if err := relaunched(t, machine); err != nil {
		t.Fatal(err)
	}
	first := machine.Claim()
	firstID := mergeForwardRowID(t, pool)
	firstKey := rowKey(t, pool, firstID)
	var ended error
	var taken time.Time
	runner.notices = &afterKeptStore{holderPublisher: publisher, then: func() {
		taken = time.Now().UTC()
		if ended = endedAndRetried(t, machine, true); ended == nil && mergeForwardRowID(t, pool) != firstID {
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
	if attempts != 1 || len(sent) != 1 || sent[0].key != firstKey ||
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
	secondKey := rowKey(t, pool, secondID)
	if secondID == firstID {
		t.Fatalf("the original ask row %d remains after its take", firstID)
	}
	drainAt(t, runner, 2*time.Minute, "store the ask still owed to launch 3")
	attempts, sent = publisher.snapshot()
	if attempts != 2 || len(sent) != 2 || sent[1].key != secondKey ||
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

func TestAnAskOwedToAStoppedClaimIsSentAgainAtItsRelaunch(t *testing.T) {
	t.Parallel()
	rig := newOwedAskRig(t)
	if recorder := rig.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.implementer)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	rig.relaunchSendsTheOwedAskOnce("the operator's stop")
}

func TestAnAskOwedToAClaimThatExitedIsSentAgainAtItsRelaunch(t *testing.T) {
	t.Parallel()
	rig := newOwedAskRig(t)
	rig.must(supervise.RequestExit{Claim: rig.implementer, Generation: rig.machine.Claim().Generation, Session: oldSession,
		Reason: "the agent ended its session"})
	rig.relaunchSendsTheOwedAskOnce("the implementer's exit")
}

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
	testwait.Returns(r.t, "the implementer's machine's decisions in flight to end", r.machine.Wait)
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

func (r *freshSessionRig) testerHeld(when string) {
	r.t.Helper()
	var left string
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		_, _, left, err = workflow.MergeForwardAt(ctx, r.records, tx, r.issue.Key, record.MergeForwardMessage{PullRequest: 86, Role: claim.RoleTester, Step: record.MergeForwardHold, Head: owedAskHead})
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
