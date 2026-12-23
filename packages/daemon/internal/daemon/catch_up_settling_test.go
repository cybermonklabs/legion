package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

func (p *hookPublisher) PublishKept(_ context.Context, topic, message string, payload any, key string) (bool, string, error) {
	return false, "", p.publish(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true})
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
	rows, err := db.Query(context.Background(), `select id, kind, issue, payload from outbox
		where kind = $1 and issue = $2 and payload->>'kind' = 'catch-up' order by id`, string(record.OutboxKindNotice), root)
	if err != nil {
		t.Fatalf("read the catch-ups of %s: %v", root, err)
	}
	defer rows.Close()
	var held []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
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

	if err := runner.notice(ctx, leased, payload); err != nil {
		t.Fatalf("run the publishing catch-up: %v", err)
	}
	publisher.ranHook(t)

	var told int
	for _, published := range publisher.published() {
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
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 0 {
		t.Fatalf("kept after the publish = %s, want none: the publish forgets exactly what it named", keptRefs(left))
	}
}

// A catch-up whose receipt the architect's session never confirmed, and which a newer catch-up
// superseded while it was publishing, is queued again by nothing (reholdNotice's superseded
// branch): its copy would arrive after the fresh catch-up. What it named is handed over there, as a
// superseded catch-up's own ending hands it over (supersededKeptIn) — unclaimed, and named at once by
// a fresh catch-up while the root has an architect to tell. Left to the row's deletion, those
// decisions would wait unclaimed with nothing to name them while the architect worked the tree.
func TestAReceiptTimeoutOnASupersededCatchUpHandsOverWhatItNamed(t *testing.T) {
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

	// The root is re-admitted while the catch-up is publishing, which is what supersedes it
	// (catchUpSuperseded reads the root's generation against the catch-up's), and the listener then
	// reports that its architect's session never confirmed the receipt.
	publisher := &hookPublisher{
		answer: fmt.Errorf("publish notice: listener returned 504 Gateway Timeout: %w",
			notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses-other"}),
		hook: func() error {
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
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return now }, engine: wakeEngine(records, nil, func() time.Time { return now }), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	if err := runner.notice(ctx, leased, payload); err != nil {
		t.Fatalf("run the catch-up whose receipt timed out: %v", err)
	}
	publisher.ranHook(t)
	// The lane finishes the row its run returned nothing for, which releases whatever it still
	// claims.
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.FinishOutbox(ctx, tx, leased.ID, leased.LeaseToken)
	}); err != nil {
		t.Fatalf("finish the superseded catch-up: %v", err)
	}

	naming := catchUpsNaming(t, pool, "LEGION-1", leased.ID, ask)
	if named := namingRef(naming); named != 1 {
		t.Fatalf("the catch-ups left after the superseded receipt timeout name %s %d times: %v, want the hand-over's "+
			"fresh catch-up to name it once: a release never leaves a decision unclaimed while its root has an architect to tell",
			ask, named, naming)
	}
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 1 || left[0].ClaimedBy == 0 {
		t.Fatalf("kept after the hand-over = %s, want the decision claimed by the fresh catch-up", keptRefs(left))
	}
}

// A catch-up whose last copy's receipt the architect's session never confirmed has spent its
// re-holds (noticeReholdDelays), so no copy carries its claims on. Its architect still holds the
// launch the catch-up was written for, so no ready of a new launch is coming to name what the row's
// deletion would release. What it named is handed to a fresh catch-up of that launch instead
// (spentKeptIn): the decision waits in the outbox, claimed, and reaches the architect once it
// confirms a delivery. Left to the row's deletion, the decision would wait unclaimed with nothing
// to name it while the architect worked the tree.
func TestACatchUpWhoseReholdsAreSpentHandsOverWhatItNamed(t *testing.T) {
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
	// The catch-up is the last copy the re-hold queues: it has been queued again the most times a
	// notice is.
	if _, err := pool.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{resends}', to_jsonb($1::int))
		where payload->>'kind' = 'catch-up'`, len(noticeReholdDelays)); err != nil {
		t.Fatalf("make the catch-up its last copy: %v", err)
	}
	leased, payload := leaseCatchUp(t, pool, records, "LEGION-1", now)
	if payload.Resends != len(noticeReholdDelays) {
		t.Fatalf("the leased catch-up has been queued again %d times, want %d", payload.Resends, len(noticeReholdDelays))
	}

	publisher := &hookPublisher{answer: fmt.Errorf("publish notice: listener returned 504 Gateway Timeout: %w",
		notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses-architect"})}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return now }, engine: wakeEngine(records, nil, func() time.Time { return now }), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.notice(ctx, leased, payload); err != nil {
		t.Fatalf("run the catch-up whose last receipt timed out: %v", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.FinishOutbox(ctx, tx, leased.ID, leased.LeaseToken)
	}); err != nil {
		t.Fatalf("finish the spent catch-up: %v", err)
	}

	naming := catchUpsNaming(t, pool, "LEGION-1", leased.ID, ask)
	if named := namingRef(naming); named != 1 {
		t.Fatalf("the catch-ups left after the spent catch-up name %s %d times: %v, want a fresh catch-up of the architect's "+
			"launch to name it once: a decision whose catch-up gave up must not wait in the table with nothing to name it",
			ask, named, naming)
	}
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 1 || left[0].ClaimedBy == 0 {
		t.Fatalf("kept after the spent catch-up = %s, want the decision claimed by the fresh catch-up", keptRefs(left))
	}
}

// An earlier listener reports the spent copy's failed forward after the row has finished: its
// deletion released what it claimed, and no row is left to hand over from (spentKeptIn's claims of
// 0). What the tree is owed and nothing claims is named by a fresh catch-up while the root has an
// architect to hear it, and waits KEPT, with nothing written, while it has none — a lingering
// root's next start or ready names it.
func TestALateReportOfASpentCatchUpNamesWhatItsRowReleased(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lingers bool
		want    int
	}{
		{name: "the root hears", lingers: false, want: 1},
		{name: "the root lingers", lingers: true, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, tc.lingers)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			ask := "dispatch://LEGION-1/ask/ask-2"
			now := time.Now()
			keepDecision(t, pool, records, "LEGION-1", ask, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
			keptCatchUp(t, pool, records, "LEGION-1", 1, now)
			leased, payload := leaseCatchUp(t, pool, records, "LEGION-1", now)
			// The row's last copy finished on the listener's 202, and its deletion released what it
			// claimed; the listener reports the failed forward only after that.
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.FinishOutbox(ctx, tx, leased.ID, leased.LeaseToken)
			}); err != nil {
				t.Fatalf("finish the spent catch-up: %v", err)
			}
			payload.Resends = len(noticeReholdDelays)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
				notices: &hookPublisher{}, supervisor: sup, project: "legion", now: func() time.Time { return now },
				engine: wakeEngine(records, nil, func() time.Time { return now }), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
			reported := reportedNotice{issue: "LEGION-1", notice: payload, row: leased.ID, architect: token}
			if err := runner.reholdNotice(ctx, reported, notify.ReasonReceiptTimeout, "ses-architect"); err != nil {
				t.Fatalf("answer the late report of the spent copy: %v", err)
			}

			naming := catchUpsNaming(t, pool, "LEGION-1", leased.ID, ask)
			if named := namingRef(naming); named != tc.want {
				t.Fatalf("the catch-ups after the late report name %s %d times: %v, want %d", ask, named, naming, tc.want)
			}
			left := keptDecisions(t, pool, records, "LEGION-1")
			if len(left) != 1 {
				t.Fatalf("kept after the late report = %s, want the decision kept", keptRefs(left))
			}
			if claimed := left[0].ClaimedBy != 0; claimed != (tc.want == 1) {
				t.Fatalf("kept after the late report = %s, want it claimed only by a fresh catch-up of a root that hears", keptRefs(left))
			}
		})
	}
}

// A notice row's run that commits the notice's logical end apart from the row's physical finish
// leaves the row to that finish, and a finish that is lost runs the same row again under a new
// lease. That run finds the end committed (stillOwed) and finishes the row as an ended notice
// (finishEndedNotice), and it must leave exactly what the successful finish leaves: the claims on
// the decision and the approval the row named, every tree's catch-ups and owner-steps, and the
// marks. The re-hold of an own-lease receipt timeout on a tree whose architect stopped with it
// hands nothing over, and settle's plain finish deletes the row, which only releases its claims; a
// replay that hands them over instead writes a catch-up and an owner-step to a root that hears
// again, or a catch-up to the tree a named issue stands in now, which the successful finish never
// writes. A told key, and the re-holds that hand over in their own transaction (spent, superseded),
// are the cases a replay must already leave equal. A close-wait notice whose issue no longer
// verifies and a catch-up the listener refuses for the message itself end in the transaction of
// their finish, so a lost finish loses their end too and the replay ends the row again.
//
// Each case runs twice over one setup at one clock: once with its finish, once with its finish
// failing through the outbox's seam (failFinish) and the row run again. Both arms must leave the
// state the successful finish is pinned to (want) and the same durable state (keptSettlementState).
func TestAStoppedCatchUpsLostFinishLeavesWhatItsFinishLeaves(t *testing.T) {
	t.Parallel()
	stoppedUntold := []string{
		"the row: finished",
		"the row's logical end",
		"the row's re-hold mark",
		"decision " + lostFinishAsk + " on LEGION-3: kept, claimed by nobody",
		"approval of LEGION-1 at version 1 below 2: kept, claimed by nobody",
	}
	handedOver := []string{
		"the row: finished",
		"the row's logical end",
		"the row's re-hold mark",
		"decision " + lostFinishAsk + " on LEGION-3: kept, claimed by fresh catch-up 1 of LEGION-1",
		"approval of LEGION-1 at version 1 below 2: kept, claimed by fresh catch-up 1 of LEGION-1",
		"fresh catch-up 1 of LEGION-1 names the decision and the approval",
	}
	for _, tc := range []lostFinishCase{
		{name: "root_hears_again", path: stoppedTreeRehold, change: rootHearsAgain, want: stoppedUntold},
		{name: "moved_issue_tree_hears", path: stoppedTreeRehold, change: grandchildTreeHears, want: stoppedUntold},
		{name: "root_still_lingers", path: stoppedTreeRehold, want: stoppedUntold},
		{name: "told_key", path: stoppedTreeRehold, told: true, change: rootHearsAgain, want: []string{
			"the row: finished",
			"the row's logical end",
			"the row's re-hold mark",
			"the row's told mark",
			"decision " + lostFinishAsk + " on LEGION-3: told",
			"approval of LEGION-1 at version 1 below 2: told",
		}},
		{name: "spent_guard", path: spentCopyRehold,
			want: append(slices.Clone(handedOver), "owner-step of LEGION-1 for run default step 5 starts 1")},
		// The generation the re-hold supersedes the row by is past the seeded run's, so no
		// owner-step of it is owed.
		{name: "superseded_guard", path: supersededCatchUpRehold, want: handedOver},
		{name: "close_wait_drop", path: closeWaitDropped, want: []string{
			"the row: finished",
			"the row's logical end",
			"decision " + lostFinishAsk + " on LEGION-3: kept, claimed by the queued catch-up",
			"approval of LEGION-1 at version 1 below 2: kept, claimed by the queued catch-up",
			"the queued catch-up names the decision and the approval",
		}},
		{name: "message_self_refusal", path: messageRefusedItself, want: []string{
			"the row: finished",
			"the row's logical end",
			"decision " + lostFinishAsk + " on LEGION-3: kept, claimed by nobody",
			"approval of LEGION-1 at version 1 below 2: kept, claimed by nobody",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Now().UTC().Truncate(time.Microsecond)
			finished := runLostFinishArm(t, tc, base, false)
			if left := finished.left(t); !slices.Equal(left, tc.want) {
				extra, missing := linesApart(left, tc.want)
				t.Errorf("the successful finish of row %d left what it is pinned not to leave:\n%s\nand did not leave what it is pinned to:\n%s",
					finished.row.ID, extra, missing)
			}
			lost := runLostFinishArm(t, tc, base, true)
			if left := lost.left(t); !slices.Equal(left, tc.want) {
				extra, missing := linesApart(left, tc.want)
				t.Errorf("the replay of row %d after its lost finish left what its successful finish does not:\n%s\nand did not leave what it does:\n%s",
					lost.row.ID, extra, missing)
			}
			if replayed, finish := keptSettlementState(t, lost.pool), keptSettlementState(t, finished.pool); replayed != finish {
				t.Errorf("the replay after the lost finish left a durable state other than the successful finish's:\nreplay:\n%s\nsuccessful finish:\n%s",
					replayed, finish)
			}
		})
	}
}

// lostFinishAsk is the person's decision every case keeps, on the grandchild LEGION-3 so that
// moved_issue_tree_hears can move its issue to a tree of its own, and lostFinishApproval the
// approval LEGION-1's re-admission kept. The catch-up of LEGION-1 claims both.
const lostFinishAsk = "dispatch://LEGION-3/ask/ask-lost-finish"

var lostFinishApproval = record.KeptApproval{Step: record.DesignStepSpec, Approved: 1, Latest: 2}

var errLostFinish = errors.New("the finish's transaction never ran")

// lostFinishPath is how the first run of a case's row ends.
type lostFinishPath int

const (
	// stoppedTreeRehold: the catch-up's receipt times out while its tree starts to linger with its
	// architect failed, so the re-hold ends the notice and hands nothing over.
	stoppedTreeRehold lostFinishPath = iota
	// spentCopyRehold: the catch-up is its last copy, so the re-hold hands its claims over and ends it.
	spentCopyRehold
	// supersededCatchUpRehold: the root moves to a later generation while the catch-up publishes, so
	// the re-hold hands its claims over and ends it.
	supersededCatchUpRehold
	// closeWaitDropped: a close-wait-standing notice of LEGION-2, which is not in verifying.
	closeWaitDropped
	// messageRefusedItself: the listener refuses the catch-up's message itself.
	messageRefusedItself
)

// reholds is whether the path's re-hold commits the notice's logical end before settle's plain
// finish of the row (reholdNotice), so the replay observes that end.
func (p lostFinishPath) reholds() bool { return p <= supersededCatchUpRehold }

// lostFinishCase is one case: the path of the row's first run, whether its key was told before
// it, the change made before the replay (and after the successful finish), and the state the
// successful finish leaves (lostFinishArm.left).
type lostFinishCase struct {
	name   string
	path   lostFinishPath
	told   bool
	change func(*testing.T, *lostFinishArm)
	want   []string
}

// lostFinishArm is one arm of a case: noticeTree with LEGION-1 at the owner's acceptance and the
// run of that acceptance open, lostFinishAsk and lostFinishApproval claimed by the catch-up of
// LEGION-1 (queued), the case's row as its first run leased it, and a runner whose finish of that
// row fails once where lose is set (finishOnce).
type lostFinishArm struct {
	pool      *store.Pool
	records   record.Store
	clock     *heldClock
	publisher *hookPublisher
	runner    *outbox
	queued    int64
	row       record.OutboxRow
	lose      bool
	failed    int
	finishes  int
}

func (a *lostFinishArm) finishOnce(row record.OutboxRow) error {
	if row.ID != a.row.ID {
		return nil
	}
	a.finishes++
	if a.lose && a.failed == 0 {
		a.failed++
		return errLostFinish
	}
	return nil
}

func newLostFinishArm(t *testing.T, tc lostFinishCase, base time.Time, lose bool) *lostFinishArm {
	t.Helper()
	ctx := context.Background()
	a := &lostFinishArm{pool: isolatedOutboxPool(t), records: record.NewStore(), clock: &heldClock{at: base}, lose: lose}
	root := noticeTree(t, a.pool, a.records, false)
	root.Phase, root.Status = phase.Accepting, "needs_review"
	putOutboxIssue(t, a.pool, a.records, root)
	seedAcceptanceRun(t, a.pool, root.Key, "default", 1, mustClaimToken(t, root.Key, claim.RoleArchitect), record.RunOpen, base.Add(-time.Hour))
	keepDecision(t, a.pool, a.records, "LEGION-3", lostFinishAsk, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	if err := store.Transact(ctx, a.pool, func(ctx context.Context, tx pgx.Tx) error {
		return a.records.KeepReadmittedApproval(ctx, tx, root.Key, lostFinishApproval)
	}); err != nil {
		t.Fatalf("setup: keep the approval of %s: %v", root.Key, err)
	}
	keptCatchUp(t, a.pool, a.records, root.Key, 1, base)
	if tc.path == spentCopyRehold {
		if _, err := a.pool.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{resends}', to_jsonb($1::int))
			where payload->>'kind' = 'catch-up'`, len(noticeReholdDelays)); err != nil {
			t.Fatalf("setup: make the catch-up its last copy: %v", err)
		}
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := supervise.StateWorking
	if tc.path == stoppedTreeRehold {
		architect = supervise.StateFailed
	}
	architectClaim(t, sup, root.Key, architect)
	receiptTimeout := fmt.Errorf("publish notice: listener returned 504 Gateway Timeout: %w",
		notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses-architect"})
	switch tc.path {
	case stoppedTreeRehold:
		a.publisher = &hookPublisher{answer: receiptTimeout, hook: func() error {
			return rewriteIssue(ctx, a.pool, a.records, root.Key, func(issue *record.Issue) {
				until := base.Add(time.Hour)
				issue.Status, issue.LingerUntil = "done", &until
			})
		}}
	case spentCopyRehold:
		a.publisher = &hookPublisher{answer: receiptTimeout}
	case supersededCatchUpRehold:
		a.publisher = &hookPublisher{answer: receiptTimeout, hook: func() error {
			return rewriteIssue(ctx, a.pool, a.records, root.Key, func(issue *record.Issue) { issue.Generation = 2 })
		}}
	case closeWaitDropped:
		a.publisher = &hookPublisher{}
	case messageRefusedItself:
		a.publisher = &hookPublisher{answer: fmt.Errorf("publish notice: listener returned 413 Request Entity Too Large: %w",
			notify.ErrMessageRefused{Status: 413, Message: "too large to publish whole"})}
	}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(a.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Clock: a.clock.Now}, quietLogger(), workflowtest.Core)
	a.runner = &outbox{log: quietLogger(), pool: a.pool, dispatchProject: "LEGION", records: a.records, notices: a.publisher,
		supervisor: sup, project: "legion", now: a.clock.Now, engine: engine, gatedSteps: steps, failFinish: a.finishOnce}

	if tc.path == closeWaitDropped {
		rows := catchUpRows(t, a.pool, root.Key)
		if len(rows) != 1 {
			t.Fatalf("setup: %d catch-ups of %s, want the one the ready wrote", len(rows), root.Key)
		}
		a.queued = rows[0].ID
		a.row = claimedRow(t, a.runner, enqueueNoticeRow(t, a.pool, a.records, "LEGION-2", standingNotice, base))
	} else {
		a.row, _ = leaseCatchUp(t, a.pool, a.records, root.Key, base)
		a.queued = a.row.ID
	}
	if left := keptDecisions(t, a.pool, a.records, root.Key); len(left) != 1 || left[0].ClaimedBy != a.queued {
		t.Fatalf("setup: kept = %s, want %s claimed by the catch-up, row %d", keptRefs(left), lostFinishAsk, a.queued)
	}
	if approval, kept := readKeptApproval(t, a.pool, root.Key); !kept || approval.claimedBy != a.queued {
		t.Fatalf("setup: the approval of %s = %+v (kept %t), want it claimed by the catch-up, row %d", root.Key, approval, kept, a.queued)
	}
	if tc.told {
		if err := store.Transact(ctx, a.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := a.records.MarkProcessed(ctx, tx, record.KeptToldSource, record.OutboxKey(a.row.ID))
			return err
		}); err != nil {
			t.Fatalf("setup: mark the key of row %d told: %v", a.row.ID, err)
		}
	}
	return a
}

// runLostFinishArm runs a case's row through notice and settle. Where lose is set, its finish
// fails once, the case's change is made, the lease lapses on the arm's clock and the same row runs
// again under a new lease; otherwise its finish succeeds and the change is made after it.
func runLostFinishArm(t *testing.T, tc lostFinishCase, base time.Time, lose bool) *lostFinishArm {
	t.Helper()
	ctx := context.Background()
	a := newLostFinishArm(t, tc, base, lose)
	first := a.runner.notice(ctx, a.row, a.payloadOf(t, a.row))
	if tc.path == stoppedTreeRehold || tc.path == supersededCatchUpRehold {
		a.publisher.ranHook(t)
	}
	switch {
	case tc.path.reholds() && first != nil:
		t.Fatalf("setup: the first run of row %d = %v, want nil: its re-hold ends the notice and leaves the row to settle's finish", a.row.ID, first)
	case tc.path == closeWaitDropped && !endsLocally(first):
		t.Fatalf("setup: the first run of row %d = %v, want the close-wait notice dropped as a local end (noticeEndedLocally)", a.row.ID, first)
	case tc.path == messageRefusedItself && !messageRefused(a.row.Kind, first):
		t.Fatalf("setup: the first run of row %d = %v, want the listener's refusal of the message itself", a.row.ID, first)
	}
	a.runner.settle(ctx, a.row, first)
	if !lose {
		if a.finishes != 1 || outboxRowStands(t, a.pool, a.row.ID) {
			t.Fatalf("setup: the finish of row %d ran %d times and left it standing %t, want one finish that deletes it",
				a.row.ID, a.finishes, outboxRowStands(t, a.pool, a.row.ID))
		}
		if tc.change != nil {
			tc.change(t, a)
		}
		return a
	}
	if a.failed != 1 || a.finishes != 1 {
		t.Fatalf("the seam failed %d of the %d finishes of row %d, want its one finish failed", a.failed, a.finishes, a.row.ID)
	}
	if !outboxRowStands(t, a.pool, a.row.ID) {
		t.Fatalf("row %d is gone after its failed finish, want it standing for its replay", a.row.ID)
	}
	if ended := a.ended(t); tc.path.reholds() && !ended {
		t.Fatalf("row %d's logical end is not recorded after its failed finish, want the end its re-hold committed", a.row.ID)
	} else if !tc.path.reholds() {
		t.Logf("row %d's logical end recorded beside its failed finish: %t", a.row.ID, ended)
	}
	if tc.change != nil {
		tc.change(t, a)
	}
	a.clock.advance(2 * time.Minute)
	replayed := claimedRow(t, a.runner, a.row.ID)
	if replayed.LeaseToken == a.row.LeaseToken {
		t.Fatalf("row %d leased again under its first lease %q, want a new one", a.row.ID, replayed.LeaseToken)
	}
	listener := a.publisher
	if tc.path != messageRefusedItself {
		listener = &hookPublisher{}
		a.runner.notices = listener
	}
	again := a.runner.notice(ctx, replayed, a.payloadOf(t, replayed))
	if tc.path.reholds() {
		if !errors.Is(again, record.ErrNoticeEnded) || endsLocally(again) {
			t.Errorf("the replay of row %d = %v, want the bare record.ErrNoticeEnded of a row that observed its end, not noticeEndedLocally",
				replayed.ID, again)
		}
	} else {
		t.Logf("the replay of row %d = %v", replayed.ID, again)
	}
	if published := listener.published(); tc.path != messageRefusedItself && len(published) != 0 {
		t.Errorf("the replay of row %d published %+v, want nothing", replayed.ID, published)
	}
	a.runner.settle(ctx, replayed, again)
	if a.failed != 1 || a.finishes != 2 {
		t.Errorf("the seam failed %d of the %d finishes of row %d, want the first of two failed and the replay's finish reaching it",
			a.failed, a.finishes, a.row.ID)
	}
	return a
}

func (a *lostFinishArm) payloadOf(t *testing.T, row record.OutboxRow) record.Notice {
	t.Helper()
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode outbox row %d: %v", row.ID, err)
	}
	notice, ok := payload.(record.Notice)
	if !ok {
		t.Fatalf("outbox row %d is %T, want a notice", row.ID, payload)
	}
	return notice
}

func (a *lostFinishArm) ended(t *testing.T) bool {
	t.Helper()
	var ended bool
	if err := a.pool.QueryRow(context.Background(), `select exists(select 1 from processed_events where source = $1 and event_id = $2)`,
		record.NoticeEndedSource, record.OutboxKey(a.row.ID)).Scan(&ended); err != nil {
		t.Fatalf("read the logical end of row %d: %v", a.row.ID, err)
	}
	return ended
}

// left is what the arm left, one line each: the case's row, the marks of its key, the claim on
// lostFinishAsk and on lostFinishApproval or their telling, each catch-up of LEGION-1 and of LEGION-3
// but the row with what it names, and each owner-step of LEGION-1 with its run. A claim names the
// row that holds it as its line names that row.
func (a *lostFinishArm) left(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	key := record.OutboxKey(a.row.ID)
	left := []string{"the row: finished"}
	if outboxRowStands(t, a.pool, a.row.ID) {
		left[0] = "the row: stands"
	}
	var reheld, told bool
	if err := a.pool.QueryRow(ctx, `select exists(select 1 from processed_events where source = $1 and event_id = $2),
		exists(select 1 from processed_events where source = $3 and event_id = $4)`,
		reholdMarks, reholdMark(key, a.payloadOf(t, a.row).Resends), record.KeptToldSource, key).Scan(&reheld, &told); err != nil {
		t.Fatalf("read the marks of row %d: %v", a.row.ID, err)
	}
	for _, mark := range []struct {
		set  bool
		line string
	}{{a.ended(t), "the row's logical end"}, {reheld, "the row's re-hold mark"}, {told, "the row's told mark"}} {
		if mark.set {
			left = append(left, mark.line)
		}
	}

	labels := map[int64]string{a.row.ID: "the row"}
	var catchUps []string
	for _, issue := range []string{"LEGION-1", "LEGION-3"} {
		fresh := 0
		for _, held := range catchUpRows(t, a.pool, issue) {
			if held.ID == a.row.ID {
				continue
			}
			label := "the queued catch-up"
			if held.ID != a.queued {
				fresh++
				label = fmt.Sprintf("fresh catch-up %d of %s", fresh, issue)
			}
			labels[held.ID] = label
			catchUps = append(catchUps, label+" names "+keptNamed(a.payloadOf(t, held).CatchUp.Kept))
		}
	}
	claimant := func(row int64) string {
		if row == 0 {
			return "nobody"
		}
		if label, ok := labels[row]; ok {
			return label
		}
		return fmt.Sprintf("outbox row %d", row)
	}
	var claimedBy int64
	switch err := a.pool.QueryRow(ctx, `select coalesce(claimed_by, 0) from parked_decisions where issue = 'LEGION-3' and ref = $1`,
		lostFinishAsk).Scan(&claimedBy); {
	case errors.Is(err, pgx.ErrNoRows):
		left = append(left, "decision "+lostFinishAsk+" on LEGION-3: told")
	case err != nil:
		t.Fatalf("read the decision %s: %v", lostFinishAsk, err)
	default:
		left = append(left, fmt.Sprintf("decision %s on LEGION-3: kept, claimed by %s", lostFinishAsk, claimant(claimedBy)))
	}
	if approval, kept := readKeptApproval(t, a.pool, "LEGION-1"); kept {
		left = append(left, fmt.Sprintf("approval of LEGION-1 at version %d below %d: kept, claimed by %s",
			approval.approved, approval.latest, claimant(approval.claimedBy)))
	} else {
		left = append(left, fmt.Sprintf("approval of LEGION-1 at version %d below %d: told", lostFinishApproval.Approved, lostFinishApproval.Latest))
	}
	left = append(left, catchUps...)

	rows, err := a.pool.Query(ctx, `select id, kind, issue, payload from outbox where kind = $1 and issue = 'LEGION-1'
		and payload->>'kind' = $2 order by id`, string(record.OutboxKindNotice), string(record.OwnerStepNotice))
	if err != nil {
		t.Fatalf("read the owner-steps of LEGION-1: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan an owner-step of LEGION-1: %v", err)
		}
		step := a.payloadOf(t, row).OwnerStep
		if step == nil {
			t.Fatalf("owner-step row %d of LEGION-1 names no run", row.ID)
		}
		left = append(left, fmt.Sprintf("owner-step of LEGION-1 for run %v %v %v starts %v", step.Task, step.Kind, step.Place, step.Starts))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the owner-steps of LEGION-1: %v", err)
	}
	return left
}

// keptNamed is what a catch-up's record of its claims names, in the words of lostFinishArm.left.
func keptNamed(kept *record.KeptDecisions) string {
	var named []string
	if kept != nil {
		for _, decision := range kept.Decisions {
			if decision.Ref == lostFinishAsk {
				named = append(named, "the decision")
			} else {
				named = append(named, "the decision "+decision.Ref)
			}
		}
		switch {
		case kept.Approved == lostFinishApproval.Approved && kept.Latest == lostFinishApproval.Latest:
			named = append(named, "the approval")
		case kept.Approved > 0:
			named = append(named, fmt.Sprintf("the approval at version %d below %d", kept.Approved, kept.Latest))
		}
	}
	if len(named) == 0 {
		return "nothing kept"
	}
	return strings.Join(named, " and ")
}

// linesApart is each line of got that want lacks, and each line of want that got lacks, one per
// line, "(none)" where there is none.
func linesApart(got, want []string) (extra, missing string) {
	apart := func(of, from []string) string {
		var lines []string
		for _, line := range of {
			if !slices.Contains(from, line) {
				lines = append(lines, line)
			}
		}
		if len(lines) == 0 {
			return "(none)"
		}
		return strings.Join(lines, "\n")
	}
	return apart(got, want), apart(want, got)
}

// rewriteIssue writes key's record with change made to it and where it stands kept
// (recordtest.WriteIssue).
func rewriteIssue(ctx context.Context, pool *store.Pool, records record.Store, key string, change func(*record.Issue)) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("%s is not recorded", key)
		}
		change(stored)
		return recordtest.WriteIssue(ctx, tx, records, *stored)
	})
}

// rootHearsAgain has LEGION-1 hear again at its generation: no longer lingering, at the owner's
// acceptance in the workflow, where the seeded run is open and no owner-step of it is queued or
// told (workflow's ArchitectHears, owedOwnersStep).
func rootHearsAgain(t *testing.T, a *lostFinishArm) {
	t.Helper()
	if err := rewriteIssue(context.Background(), a.pool, a.records, "LEGION-1", func(issue *record.Issue) {
		issue.Status, issue.LingerUntil = "needs_review", nil
	}); err != nil {
		t.Fatalf("have LEGION-1 hear again: %v", err)
	}
}

// grandchildTreeHears moves LEGION-3, the issue lostFinishAsk was decided on, to a tree of its own
// whose root hears, while LEGION-1 still lingers.
func grandchildTreeHears(t *testing.T, a *lostFinishArm) {
	t.Helper()
	if err := rewriteIssue(context.Background(), a.pool, a.records, "LEGION-3", func(issue *record.Issue) {
		issue.Tree, issue.Parent = "LEGION-3", nil
	}); err != nil {
		t.Fatalf("move LEGION-3 to a tree of its own: %v", err)
	}
}
