package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func recoverySerializationFixture(t *testing.T, controller bool, wrap func(record.Store) record.Store) (*store.Pool, *workflowRuntime, supervise.Claim, supervise.Claim) {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	// The claims stand in different trees. Same-tree serialization could hide
	// a missing project-wide serializer.
	a := noticeTree(t, pool, records, false)
	b := a
	b.Key, b.Tree = "LEGION-4", "LEGION-4"
	if err := store.TransactScoped(ctx, pool, "seed a second recovery tree", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, b, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if controller {
		registerProjectController(t, pool, "LEGION")
	}
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	seed := func(issue record.Issue) supervise.Claim {
		return seedSpentProviderRecovery(t, pool, st, supervise.Claim{Token: mustClaimToken(t, issue.Key, claim.RoleImplementer),
			Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, Generation: 1,
			ProviderErrorRun: record.ProviderErrorThreshold}, false)
	}
	logger := quietLogger()
	scoped := record.Store(projectRecords{Store: records, project: "LEGION", log: logger})
	if wrap != nil {
		scoped = wrap(scoped)
	}
	engine := workflow.New(scoped, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, logger, workflowtest.Core)
	return pool, &workflowRuntime{pool: pool, bootStore: st, records: scoped, engine: engine,
		admission: admit.New(scoped, engine, 1, "LEGION", logger), dispatchProject: "LEGION", log: logger}, seed(a), seed(b)
}

func committedProviderNotices(t *testing.T, pool *store.Pool) (architect, controller, receipts int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select
		(select count(*) from outbox where kind = 'notice' and payload->>'kind' = 'provider-errors'),
		(select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'provider-errors'),
		(select count(*) from recoveries where recovery = 'provider-errors' and told_at is not null)`).Scan(&architect, &controller, &receipts); err != nil {
		t.Fatal(err)
	}
	return architect, controller, receipts
}

func TestProviderOutageReceiptNeedsAnInsertedControllerRow(t *testing.T) {
	t.Parallel()
	pool, w, c, _ := recoverySerializationFixture(t, true, nil)
	ctx := t.Context()
	send := func(issue record.Issue) error {
		return store.TransactScoped(ctx, pool, "send a scoped outage notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			return w.providerRecoveryNotice(ctx, tx, issue, c, "the provider refused six turns", w.engine.Now())
		})
	}
	foreign := record.Issue{Key: "OTHER-49", Tree: "OTHER-49", Project: "LEGION"}
	if err := send(foreign); !errors.Is(err, claim.ErrKeyOfAnotherProject) {
		a, b, told := committedProviderNotices(t, pool)
		t.Fatalf("foreign controller enqueue = %v, want wrong-project refusal; %d architect rows, %d controller rows, %d receipts", err, a, b, told)
	}
	if a, b, told := committedProviderNotices(t, pool); a != 0 || b != 0 || told != 0 {
		t.Fatalf("foreign controller enqueue wrote %d architect rows, %d controller rows, %d receipts; want none", a, b, told)
	}
	if err := send(record.Issue{Key: c.Issue, Tree: c.Tree, Project: "LEGION"}); err != nil {
		t.Fatal(err)
	}
	if a, b, told := committedProviderNotices(t, pool); a != 1 || b != 1 || told != 1 {
		t.Fatalf("ordinary controller enqueue wrote %d architect rows, %d controller rows, %d receipts; want one of each", a, b, told)
	}
}

func TestProviderRefusedRecoveryWaitsForAControllerOnNextRun(t *testing.T) {
	t.Parallel()
	pool, w, c, _ := recoverySerializationFixture(t, false, nil)
	ctx := t.Context()
	ended := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.TransactScoped(ctx, pool, "seed the refused final recovery before a clean turn", treelock.ForClaims(string(c.Token)),
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update recoveries set ended_at = $2, outcome = 'refused'
				where claim = $1 and recovery = 'provider-errors'`, string(c.Token), ended)
			return err
		}); err != nil {
		t.Fatal(err)
	}
	c.CleanTurnAt = ended.Add(time.Microsecond)
	c.ProviderErrorAt = ended.Add(2 * time.Microsecond)
	decide := func() {
		t.Helper()
		if err := w.bootStore.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := store.TransactScoped(ctx, pool, "decide the provider notice after the clean turn", treelock.ForIssueIfRecorded(c.Issue),
			func(ctx context.Context, tx pgx.Tx) error {
				return w.decideProviderRecovery(ctx, tx, c, "a new run of provider errors")
			}); err != nil {
			t.Fatal(err)
		}
	}
	mark := func() string {
		t.Helper()
		var outcome string
		if err := pool.QueryRow(ctx, `select outcome from recoveries where claim = $1 and recovery = 'provider-errors'`, string(c.Token)).Scan(&outcome); err != nil {
			t.Fatal(err)
		}
		return outcome
	}
	decide()
	if a, b, told := committedProviderNotices(t, pool); a != 0 || b != 0 || told != 0 || mark() != "refused" {
		t.Fatalf("without a controller, DueAsToday wrote %d architect notices, %d controller notices, %d receipts and mark %s; want no notice or spend", a, b, told, mark())
	}
	registerProjectController(t, pool, "LEGION")
	c.ProviderErrorRun++
	c.ProviderErrorAt = c.ProviderErrorAt.Add(time.Microsecond)
	decide()
	if a, b, told := committedProviderNotices(t, pool); a != 1 || b != 1 || told != 1 || mark() != "spent" {
		t.Fatalf("after registration, DueAsToday wrote %d architect notices, %d controller notices, %d receipts and mark %s; want one of each and spent", a, b, told, mark())
	}
}

// Hold the first real controller-row insert before committing it. The second
// decision starts outside the serializer, so it need not acquire the first
// transaction's locks in order to signal that it started.
type heldProviderNoticeInsert struct {
	record.Store
	inserted          chan struct{}
	commit            chan struct{}
	insertOnce        sync.Once
	unserializedReads atomic.Int32
	bothReadUnfenced  chan struct{}
}

func (s *heldProviderNoticeInsert) EnqueueID(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (int64, error) {
	id, err := s.Store.EnqueueID(ctx, tx, row)
	if err != nil || id <= 0 || row.Kind != record.OutboxKindControllerNotice {
		return id, err
	}
	first := false
	s.insertOnce.Do(func() {
		first = true
		close(s.inserted)
	})
	if first {
		select {
		case <-s.commit:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return id, err
}

func (s *heldProviderNoticeInsert) ProviderOutageTold(ctx context.Context, tx pgx.Tx, project string, except claim.Token) (bool, error) {
	told, err := s.Store.ProviderOutageTold(ctx, tx, project, except)
	if err != nil {
		return false, err
	}
	if h := treelock.HeldOf(ctx); h == nil || !h.Mark() {
		// The negative control moves this read before the serializer. Only
		// those unfenced reads rendezvous; a real serialized read never waits.
		if s.unserializedReads.Add(1) == 2 {
			close(s.bothReadUnfenced)
		}
		select {
		case <-s.bothReadUnfenced:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return told, nil
}

func TestConcurrentProviderOutageNoticesQueueOnce(t *testing.T) {
	t.Parallel()
	hold := &heldProviderNoticeInsert{inserted: make(chan struct{}), commit: make(chan struct{}), bothReadUnfenced: make(chan struct{})}
	pool, w, a, b := recoverySerializationFixture(t, true, func(db record.Store) record.Store {
		hold.Store = db
		return hold
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 2)
	start := func(c supervise.Claim) chan struct{} {
		started := make(chan struct{})
		go func() {
			close(started)
			done <- w.runProviderRecoveryDecision(ctx, c, "the provider refused six turns")
		}()
		return started
	}
	<-start(a)
	<-start(b)
	select {
	case <-hold.inserted:
	case err := <-done:
		t.Fatalf("first decision ended before it inserted its controller row: %v", err)
	case <-ctx.Done():
		t.Fatal("first decision did not insert its controller row")
	}
	close(hold.commit)
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("concurrent provider decisions did not both return")
		}
	}
	if gotA, gotC, told := committedProviderNotices(t, pool); gotA != 2 || gotC != 1 || told != 1 {
		t.Fatalf("concurrent outage wrote %d architect rows, %d controller rows, %d receipts; want 2, 1, 1", gotA, gotC, told)
	}
}
