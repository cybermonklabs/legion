package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A closed design gate holds the wake of a released role, and so every publish that could wake it:
// the ask's row publishes nothing, the role stays released, and the row stays owed. Once the gate
// opens, the row wakes the role and still publishes nothing until the woken launch registers. That
// launch is told the original ask once, under the row's key, and its take credits it.
func TestAReleasedMergeForwardNoticeCannotWakeThroughTheClosedDesignGate(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	publisher := &holderPublisher{}
	asked := implementersAsk()
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, &asked)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	runner.gatedSteps = config.DesignGateRootIssues.Steps()
	outputs := captureNoticeOutputs(t, runner)
	machine := recordedReleasedClaim(t, runner, claim.RoleImplementer)
	token := machine.Claim().Token
	topic := notify.RoleTopicPrefix + string(token)
	publisher.setAbsent(topic)
	approved := 3
	gate := record.DesignGate{Issue: issue, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 4, ApprovedVersion: &approved}
	putOutboxGate(t, pool, runner.records, gate)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, owedAsk, time.Now()))
	id := noticeRowID(t, pool)
	wantKey := rowKey(t, pool, id)
	drainAt(t, runner, 0, "the ask while its tree's gate is closed")
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Errorf("the closed gate allowed %d publish attempts; a kept copy can wake a released agent", attempts)
	}
	if !machine.Claim().Released() {
		t.Fatal("the closed gate allowed the worker to resume")
	}
	if _, found := outboxRowOf(t, pool, id); !found {
		t.Fatal("the closed gate dropped the original ask rather than holding it")
	}
	approved = 4
	putOutboxGate(t, pool, runner.records, gate)
	drainAt(t, runner, 2*time.Minute, "the ask after the gate opens")
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	if woken := machine.Claim(); woken.Released() || woken.Generation < 2 || !supervise.Unregistered(woken.State) {
		t.Fatalf("once the gate opened the implementer is %s at launch %d, want a new launch waiting to register", woken.State, woken.Generation)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("once the gate opened: %d publish attempts before the woken launch registered, want none", attempts)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	comesUp(t, machine, true)
	if mergeForwardRowID(t, pool) != id {
		t.Fatalf("the woken launch's ready replaced row %d, want it left to the row", id)
	}
	publisher.setAbsent()
	publisher.holdBy(func() string { return machine.View().Claim.Session })
	drainAt(t, runner, 10*time.Minute, "the ask once the woken launch holds the role")
	live := machine.Claim()
	attempts, stored := publisher.snapshot()
	if attempts != 1 || len(stored) != 1 || stored[0].topic != topic || stored[0].key != wantKey ||
		live.Session == "" || stored[0].holder != live.Session || !stored[0].keep || len(publisher.keptCopies()) != 0 {
		t.Fatalf("stored %+v after %d attempts, want the original ask once under row %d's key for launch %d's session %q",
			stored, attempts, id, live.Generation, live.Session)
	}
	sessionsTakeDelivered(t, runner, stored, runner.now())
	if _, found := outboxRowOf(t, pool, id); found {
		t.Fatalf("row %d still stands after launch %d's take", id, live.Generation)
	}
	if credited := recordedSentLaunch(t, pool); credited != live.Generation {
		t.Fatalf("the take credited launch %d, want launch %d", credited, live.Generation)
	}
	outputs.requireCount(t, issue, 0)
}

func TestTheNoticeRoleWakeWaitsForTheIntakeFactLock(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, false)
	r.runner.engine = workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
	ctx := t.Context()
	lock, err := r.pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if err := testpg.TakeExclusive(ctx, lock); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	err = r.runner.roleMessageWake(short, token, "the notice's wake")
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("local wake while intake holds its project barrier = %v; want the wake blocked until its context ends", err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.roleMessageWake(ctx, token, "the notice's wake"); err != nil {
		t.Fatalf("the wake did not complete once the project barrier was free: %v", err)
	}
}

// A direct 200 names a session, not its generation. Lose neither identity when the process in
// that same session restarts after Envoy accepted a frame but before the HTTP answer arrives.
func TestTheDirectPublishCreditsItsEarlierLaunchAcrossASameSessionRelaunch(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	if err := relaunched(t, machine); err != nil {
		t.Fatal(err)
	}
	first := machine.Claim()
	firstKey := rowKey(t, pool, mergeForwardRowID(t, pool))
	var taken time.Time
	var ended error
	runner.notices = &afterKeptStore{holderPublisher: publisher, then: func() {
		taken = time.Now().UTC()
		ended = endedAndRetried(t, machine, true)
	}}
	drainAt(t, runner, 0, "store the ask and relaunch before returning its 200")
	if ended != nil {
		t.Fatal(ended)
	}
	second := machine.Claim()
	if taken.IsZero() || second.Generation <= first.Generation || second.Session != first.Session {
		t.Fatalf("fixture: took=%s, first launch=%d/%s and second=%d/%s; want a take followed by a newer launch of the same session",
			taken, first.Generation, first.Session, second.Generation, second.Session)
	}
	_, sent := publisher.snapshot()
	if len(sent) != 1 || sent[0].key != firstKey || sent[0].holder != first.Session {
		t.Fatalf("Envoy stored %+v, want one publish for the earlier launch", sent)
	}
	fact := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: string(first.Token), Session: first.Session, Key: sent[0].key, At: taken}
	if _, err := intake.ApplyFact(t.Context(), pool, "envoy", "take-of-the-old-launch", fact, noticeReports{r: runner}); err != nil {
		t.Fatal(err)
	}
	drainAt(t, runner, time.Minute, "the earlier launch's take")
	drainAt(t, runner, 2*time.Minute, "publish any ask still owed to the newer launch")
	_, sent = publisher.snapshot()
	if len(sent) != 2 || sent[0].key == sent[1].key {
		t.Fatalf("publications %+v; want one distinct ask for each launch, not credit for the wrong generation", sent)
	}
	if secondKey := rowKey(t, pool, mergeForwardRowID(t, pool)); sent[1].key != secondKey {
		t.Fatalf("newer launch's publish key = %q, want %q for the queued row", sent[1].key, secondKey)
	}
	sessionsTakeDelivered(t, runner, sent[1:], runner.now())
	toldAtTwoLaunches(t, pool, publisher, first.Generation, second.Generation)
}

type afterKeptStore struct {
	*holderPublisher
	then func()
}

func (p *afterKeptStore) PublishKeptNotice(ctx context.Context, topic, message string, payload any, key string, window notify.NoticeWindow) (notify.Delivery, error) {
	delivery, err := p.holderPublisher.PublishKeptNotice(ctx, topic, message, payload, key, window)
	if err == nil && !delivery.Kept && p.then != nil {
		then := p.then
		p.then = nil
		then()
	}
	return delivery, err
}
