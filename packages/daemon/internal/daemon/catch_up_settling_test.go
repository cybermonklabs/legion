package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// hookPublisher is the listener with one operation run inside the publish: while the listener has
// the notice and has answered nothing, the hook runs to completion, which is where a lane meets
// the daemon — the publish is outside every transaction of the row's run. The publish is then
// given answer, nil for the delivery; a kept publish (PublishKept) is answered the same way and
// never kept. Its role read is fakeRoleListener's.
type hookPublisher struct {
	fakeRoleListener
	mu        sync.Mutex
	hook      func() error
	answer    error
	hookErr   error
	delivered []outboxPublish
}

func (p *hookPublisher) Publish(_ context.Context, topic, message string, payload any, key string) (string, error) {
	return "", p.publish(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)})
}

func (p *hookPublisher) PublishKeptNotice(_ context.Context, topic, message string, payload any, key string, _ time.Duration) (notify.Delivery, error) {
	return notify.Delivery{}, p.publish(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true})
}

func (p *hookPublisher) publish(published outboxPublish) error {
	p.mu.Lock()
	hook := p.hook
	p.hook = nil
	p.mu.Unlock()
	if hook != nil {
		if err := hook(); err != nil {
			p.mu.Lock()
			p.hookErr = err
			p.mu.Unlock()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.answer != nil {
		return p.answer
	}
	p.delivered = append(p.delivered, published)
	return nil
}

func (p *hookPublisher) published() []outboxPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]outboxPublish(nil), p.delivered...)
}

func (p *hookPublisher) ranHook(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hookErr != nil {
		t.Fatalf("the operation run inside the publish failed: %v", p.hookErr)
	}
	if p.hook != nil {
		t.Fatal("the operation armed for the publish never ran: the row published nothing")
	}
}

// keptCatchUp is the catch-up of root a launch's ready writes, naming every decision nobody
// claims and claiming them for its row (workflow.QueueCatchUp), for launch. No pacing holds it:
// the launch took its turn at the machine's gate, so the row is due at now.
func keptCatchUp(t *testing.T, pool *store.Pool, records record.Store, root string, launch uint64, now time.Time) {
	t.Helper()
	if err := queueKeptCatchUp(context.Background(), pool, records, root, launch, now); err != nil {
		t.Fatalf("queue the catch-up of %s for launch %d: %v", root, launch, err)
	}
}

// queueKeptCatchUp queues keptCatchUp's catch-up and answers its error rather than failing a test,
// for a caller that runs inside a row's run (lapsingCatchUp.drop).
func queueKeptCatchUp(ctx context.Context, pool *store.Pool, records record.Store, root string, launch uint64, now time.Time) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, root)
		if err != nil || stored == nil {
			return fmt.Errorf("read %s: %w", root, err)
		}
		return workflow.QueueCatchUp(ctx, tx, records, config.DesignGateRootIssues.Steps(), *stored, launch, "", now)
	})
}

// leaseCatchUp leases the one catch-up of root the outbox holds, as a lane does before it runs it
// (Store.ClaimRow, which writes the lease from the caller's clock), and returns it with its
// payload.
func leaseCatchUp(t *testing.T, pool *store.Pool, records record.Store, root string, now time.Time) (record.OutboxRow, record.Notice) {
	t.Helper()
	ctx := context.Background()
	rows := catchUpRows(t, pool, root)
	if len(rows) != 1 {
		t.Fatalf("%d catch-ups of %s in the outbox, want the one to lease", len(rows), root)
	}
	var leased record.OutboxRow
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		row, claimed, err := records.ClaimRow(ctx, tx, rows[0].ID, now, time.Minute)
		if err == nil && !claimed {
			return fmt.Errorf("outbox row %d was not claimed", rows[0].ID)
		}
		leased = row
		return err
	}); err != nil {
		t.Fatalf("lease the catch-up of %s: %v", root, err)
	}
	payload, err := record.DecodeOutboxPayload(leased)
	if err != nil {
		t.Fatalf("decode the catch-up of %s: %v", root, err)
	}
	notice, ok := payload.(record.Notice)
	if !ok || notice.CatchUp == nil {
		t.Fatalf("outbox row %d is %T, want a catch-up notice", leased.ID, payload)
	}
	return leased, notice
}

// catchUpRows is every catch-up notice of root the outbox holds, oldest first, read through db: a
// pool, or a transaction that reads its own writes.
func catchUpRows(t *testing.T, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, root string) []record.OutboxRow {
	t.Helper()
	rows, err := db.Query(context.Background(), `select id, kind, issue, payload, created_at from outbox
		where kind = $1 and issue = $2 and payload->>'kind' = 'catch-up' order by id`, string(record.OutboxKindNotice), root)
	if err != nil {
		t.Fatalf("read the catch-ups of %s: %v", root, err)
	}
	defer rows.Close()
	var held []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt); err != nil {
			t.Fatalf("scan a catch-up of %s: %v", root, err)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the catch-ups of %s: %v", root, err)
	}
	return held
}

// catchUpsNaming is, for each catch-up of root in the outbox other than row, whether its task
// names ref, by row id.
func catchUpsNaming(t *testing.T, pool *store.Pool, root string, row int64, ref string) map[int64]bool {
	t.Helper()
	naming := map[int64]bool{}
	for _, held := range catchUpRows(t, pool, root) {
		if held.ID == row {
			continue
		}
		payload, err := record.DecodeOutboxPayload(held)
		if err != nil {
			t.Fatalf("decode the catch-up %d of %s: %v", held.ID, root, err)
		}
		notice := payload.(record.Notice)
		naming[held.ID] = strings.Contains(notice.CatchUp.Decided, ref)
	}
	return naming
}

// namingRef is how many of the catch-ups catchUpsNaming read name the decision.
func namingRef(naming map[int64]bool) int {
	var named int
	for _, names := range naming {
		if names {
			named++
		}
	}
	return named
}

// keepDecision keeps one person's decision on issue, as the one rule for a decision nobody in its
// tree hears keeps it (record.RelayParkedDecision).
func keepDecision(t *testing.T, pool *store.Pool, records record.Store, issue, ref string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: issue, Ref: ref,
			Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at})
	}); err != nil {
		t.Fatalf("keep the decision %s: %v", ref, err)
	}
}

// A ready's drop of the root's queued catch-ups (Store.DropCatchUps) leaves the one catch-up that
// is publishing what it named: the drop would release its decisions and the fresh catch-up, written
// in the same transaction, would name them again, telling the architect that already has the
// publish in its hands a person's decision twice. A catch-up carrying kept decisions while a row of
// its telling holds a claim is left for its own ending to settle — here the publish, which forgets
// exactly what it named — and the fresh catch-up names only what nobody claims.
func TestAReadyLeavesTheCatchUpThatIsPublishingWhatItNamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	ask := "dispatch://LEGION-1/ask/ask-1"
	now := time.Now()
	keepDecision(t, pool, records, "LEGION-1", ask, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, pool, records, "LEGION-1", 1, now)
	leased, payload := leaseCatchUp(t, pool, records, "LEGION-1", now)
	if payload.CatchUp.Kept == nil || !strings.Contains(payload.CatchUp.Decided, ask) {
		t.Fatalf("the leased catch-up = %+v, want it to name %s", payload.CatchUp, ask)
	}

	// The architect's next ready, while that catch-up is publishing: it drops the root's queued
	// catch-ups and writes a fresh one in the same transaction.
	publisher := &hookPublisher{hook: func() error {
		return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := records.Issue(ctx, tx, "LEGION-1")
			if err != nil {
				return err
			}
			return workflow.QueueCatchUp(ctx, tx, records, config.DesignGateRootIssues.Steps(), *stored, 2, "", now)
		})
	}}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return now }, engine: wakeEngine(records, nil, func() time.Time { return now }), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	if err := runner.notice(ctx, leased, payload); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("run the publishing catch-up: %v", err)
	}
	publisher.ranHook(t)

	var told int
	publishes := publisher.published()
	for _, published := range publishes {
		if strings.Contains(published.payload.(record.Notice).CatchUp.Decided, ask) {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("the publish told %s %d times, want once: the row the architect has in its hands names it", ask, told)
	}
	if naming := catchUpsNaming(t, pool, "LEGION-1", leased.ID, ask); len(naming) != 1 || namingRef(naming) != 0 {
		t.Fatalf("the catch-ups left beside the publishing row name %s: %v, want the one fresh catch-up to name nothing of it: "+
			"a decision the architect has already been told is not told again", ask, naming)
	}
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 1 || left[0].ClaimedBy != leased.ID {
		t.Fatalf("before the take, kept = %+v; want the decision still claimed by the actual publish", left)
	}
	role := string(mustClaimToken(t, "LEGION-1", claim.RoleArchitect))
	key := capturedNoticeKeyForRow(t, publishes, leased, notify.RoleTopicPrefix+role)
	applyNoticeRuntimeReport(t, runner, intake.NoticeReportTaken, role, key)
	toldFault := errors.New("commit of the telling did not happen")
	runner.records = &failOneNoticeTold{Store: records, fault: toldFault}
	if err := runner.notice(ctx, leased, payload); !errors.Is(err, toldFault) {
		t.Fatalf("settle with the store refusing one write = %v, want the injected refusal", err)
	}
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 1 || left[0].ClaimedBy != leased.ID {
		t.Fatalf("a refused write left %+v; want the same row still claiming the decision", left)
	}
	if err := runner.notice(ctx, leased, payload); err != nil {
		t.Fatalf("settle the kept decision after the actual publish's receipt: %v", err)
	}
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 0 {
		t.Fatalf("kept after the publish = %s, want none: the publish forgets exactly what it named", keptRefs(left))
	}
	if publishes := publisher.published(); len(publishes) != 1 {
		t.Fatalf("%d publishes after retrying the failed telling write, want just the one Envoy took", len(publishes))
	}
}

type failOneNoticeTold struct {
	record.Store
	fault error
}

func (s *failOneNoticeTold) MarkProcessed(ctx context.Context, tx pgx.Tx, source, event string) (bool, error) {
	if source == record.KeptToldSource && s.fault != nil {
		err := s.fault
		s.fault = nil
		return false, err
	}
	return s.Store.MarkProcessed(ctx, tx, source, event)
}

// A catch-up that could have been stored, even if the tree restarts while it is publishing, is
// kept under the same row until the bound. Its failure must not strand the kept decision or cause
// a second telling. A later natural start can still name the decision.
func TestAnUntakenCatchUpReleasesItsDecisionAfterOneIssueMessageAndAlert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	ask := "dispatch://LEGION-1/ask/ask-2"
	now := time.Now()
	keepDecision(t, pool, records, "LEGION-1", ask, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, pool, records, "LEGION-1", 1, now)
	leased, payload := leaseCatchUp(t, pool, records, "LEGION-1", now)

	// The root is re-admitted while the catch-up is publishing. The listener may have stored
	// the notice before the HTTP reply was lost.
	var attempts int
	publisher := &hookPublisher{
		answer: notify.ErrAnswerLost,
		hook: func() error {
			attempts++
			return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Issue(ctx, tx, "LEGION-1")
				if err != nil {
					return err
				}
				stored.Generation = 2
				return recordtest.WriteIssue(ctx, tx, records, *stored)
			})
		},
	}
	board := &postingDispatch{t: t}
	topic := &pubsubStandin{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return now }, engine: wakeEngine(records, nil, func() time.Time { return now }),
		dispatch: board, alerts: alertRouteTo(t, &syncBuffer{}, topic), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	if err := runner.notice(ctx, leased, payload); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the lost HTTP reply = %v; want the original row waiting for Envoy", err)
	}
	publisher.ranHook(t)
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 1 || left[0].ClaimedBy != leased.ID {
		t.Fatalf("while waiting for a take: kept %+v, want the decision claimed by row %d", left, leased.ID)
	}
	publisher.answer = nil
	now = now.Add(noticeBound + time.Second)
	if err := runner.runRow(ctx, leased); err != nil {
		t.Fatalf("run the untaken catch-up at its original bound: %v", err)
	}
	_, alerts := topic.state()
	if attempts != 1 || len(publisher.published()) != 0 || board.postsTo("LEGION-1") != 1 || len(alerts) != 1 || outboxRows(t, pool) != 1 {
		t.Fatalf("expired catch-up: %d first attempts, %d further publishes, %d posts, %d alerts, %d rows; want one, zero, one, one and only the successor row",
			attempts, len(publisher.published()), board.postsTo("LEGION-1"), len(alerts), outboxRows(t, pool))
	}
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 1 || left[0].Ref != ask || left[0].ClaimedBy == 0 || left[0].ClaimedBy == leased.ID {
		t.Fatalf("after the fallback: kept %+v, want %s claimed by its successor only", left, ask)
	}
}
