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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAReleasedConflictNoticeCannotWakeThroughTheClosedDesignGate(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	runner.gatedSteps = config.DesignGateRootIssues.Steps()
	outputs := captureNoticeOutputs(t, runner)
	machine := recordedReleasedClaim(t, runner, claim.RoleTester)
	token := machine.Claim().Token
	topic := notify.RoleTopicPrefix + string(token)
	publisher.setAbsent(topic)
	approved := 3
	gate := record.DesignGate{Issue: issue, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 4, ApprovedVersion: &approved}
	putOutboxGate(t, pool, runner.records, gate)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	rows := roleMessageRows(t, pool, issue)
	if len(rows) != 1 {
		t.Fatalf("the confirmed conflict queued %+v, want one notice", rows)
	}
	id := rows[0].ID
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
	testwait.Returns(t, "the tester's machine's decisions in flight to end", machine.Wait)
	if woken := machine.Claim(); woken.Released() || woken.Generation < 2 || !supervise.Unregistered(woken.State) {
		t.Fatalf("once the gate opened the tester is %s at launch %d, want a new launch waiting to register", woken.State, woken.Generation)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("once the gate opened: %d publish attempts before the woken launch registered, want none", attempts)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	comesUp(t, machine, true)
	if rows := roleMessageRows(t, pool, issue); len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("the woken launch's ready left %+v, want the original row %d", rows, id)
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
	requireConflictLaunchCredit(t, runner, live.Generation)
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

func TestTheDirectPublishCreditsItsEarlierLaunchAcrossASameSessionRelaunch(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool, id := queueConflictForRelaunch(t, publisher)
	token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the tester has no claim machine")
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	first := machine.Claim()
	firstKey := rowKey(t, pool, id)
	var taken time.Time
	runner.notices = &afterKeptStore{holderPublisher: publisher, then: func() {
		taken = time.Now().UTC()
		relaunchConflictRecipient(t, machine)
	}}
	drainAt(t, runner, 0, "store the conflict notice and relaunch before returning its 200")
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
	requireConflictLaunchCredit(t, runner, first.Generation)
	drainAt(t, runner, 2*time.Minute, "publish any ask still owed to the newer launch")
	_, sent = publisher.snapshot()
	if len(sent) != 2 || sent[0].key == sent[1].key {
		t.Fatalf("publications %+v; want one distinct ask for each launch, not credit for the wrong generation", sent)
	}
	rows := roleMessageRows(t, pool, "LEGION-208")
	if len(rows) != 1 || sent[1].key != rowKey(t, pool, rows[0].ID) {
		t.Fatalf("newer launch's publish key = %q, queued rows = %+v", sent[1].key, rows)
	}
	sessionsTakeDelivered(t, runner, sent[1:], runner.now())
	requireConflictLaunchCredit(t, runner, second.Generation)
}

func requireConflictLaunchCredit(t *testing.T, runner *outbox, launch uint64) {
	t.Helper()
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := runner.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 86)
		if err != nil {
			return err
		}
		if pr == nil || pr.ConflictNotice == nil || !pr.ConflictNotice.Delivered || pr.ConflictNotice.SentLaunch != launch {
			t.Fatalf("recorded conflict = %+v, want delivery credited to launch %d", pr, launch)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func queueConflictForRelaunch(t *testing.T, publisher *holderPublisher) (*outbox, *supervisor, *store.Pool, int64) {
	t.Helper()
	runner, sup, pool, id, _ := queueConflictNoticeOn(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	return runner, sup, pool, id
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
