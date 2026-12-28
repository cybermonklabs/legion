package daemon

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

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

func keptCatchUp(t *testing.T, pool *store.Pool, records record.Store, root string, launch uint64, now time.Time) {
	t.Helper()
	if err := queueKeptCatchUp(context.Background(), pool, records, root, launch, now); err != nil {
		t.Fatalf("queue the catch-up of %s for launch %d: %v", root, launch, err)
	}
}

func queueKeptCatchUp(ctx context.Context, pool *store.Pool, records record.Store, root string, launch uint64, now time.Time) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, root)
		if err != nil || stored == nil {
			return fmt.Errorf("read %s: %w", root, err)
		}
		return workflow.QueueCatchUp(ctx, tx, records, config.DesignGateRootIssues.Steps(), *stored, launch, "", now)
	})
}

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

func namingRef(naming map[int64]bool) int {
	var named int
	for _, names := range naming {
		if names {
			named++
		}
	}
	return named
}

const catchUpApprovalText = "A person approved version 2 of the primary document"

func keepCatchUpApproval(t *testing.T, pool *store.Pool, records record.Store, issue string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.KeepReadmittedApproval(ctx, tx, issue, record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 3})
	}); err != nil {
		t.Fatalf("keep the readmitted approval of %s: %v", issue, err)
	}
}

func catchUpApprovalEngine(records record.Store, now time.Time) *workflow.Engine {
	return workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)
}

func TestAStaleStartHandsItsReadmittedApprovalToTheRunningArchitect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted,
		Generation: 2, Status: "in_progress", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	putOutboxIssue(t, pool, records, root)
	now := time.Now()
	engine := catchUpApprovalEngine(records, now)
	keepCatchUpApproval(t, pool, records, root.Key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		task, kept, err := engine.ReadmittedApprovalTask(ctx, tx, root)
		if err != nil {
			return err
		}
		if kept == nil || kept.Approved != 2 || kept.Latest != 3 {
			return fmt.Errorf("the old start is about to name %+v, want the approval of version 2 of 3", kept)
		}
		return engine.EnqueueNaming(ctx, tx, root.Key, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree,
			Role: claim.RoleArchitect, Generation: root.Generation, Task: task, Kept: kept}, kept, now)
	}); err != nil {
		t.Fatalf("queue the stale start: %v", err)
	}
	var stale record.OutboxRow
	if err := pool.QueryRow(ctx, "select id, kind, issue, payload from outbox where kind = 'supervise'").
		Scan(&stale.ID, &stale.Kind, &stale.Issue, &stale.Payload); err != nil {
		t.Fatalf("read the stale start: %v", err)
	}
	if got, found := readKeptApproval(t, pool, root.Key); !found || got.claimedBy != stale.ID {
		t.Fatalf("approval before readmission = %+v, %t; want it claimed by start %d", got, found, stale.ID)
	}

	root.Generation++
	readmitOutboxRoot(t, pool, records, root)
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "generation-3-ready",
		intake.ClaimReady{Issue: root.Key, Role: claim.RoleArchitect, Launch: 1}, engine); err != nil {
		t.Fatalf("apply generation 3's architect ready: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: func() time.Time { return now },
		engine: engine, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.execute(ctx, stale); err != nil {
		t.Fatalf("run the stale start: %v", err)
	}
	naming := catchUpsNaming(t, pool, root.Key, stale.ID, catchUpApprovalText)
	if named := namingRef(naming); named != 1 {
		t.Fatalf("catch-ups after the stale start = %v, want one naming the approval", naming)
	}
	if got, found := readKeptApproval(t, pool, root.Key); !found || !naming[got.claimedBy] {
		t.Fatalf("approval after the stale start = %+v, %t; want it claimed by the catch-up that names it", got, found)
	}
}

func TestAReadyLeavesTheCatchUpThatIsPublishingWhatItNamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	const ask = catchUpApprovalText
	now := time.Now()
	keepCatchUpApproval(t, pool, records, "LEGION-1")
	keptCatchUp(t, pool, records, "LEGION-1", 1, now)
	leased, payload := leaseCatchUp(t, pool, records, "LEGION-1", now)
	if payload.CatchUp.Kept == nil || !strings.Contains(payload.CatchUp.Decided, ask) {
		t.Fatalf("the leased catch-up = %+v, want it to name %s", payload.CatchUp, ask)
	}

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
		supervisor: sup, project: "legion", now: func() time.Time { return now }, gatedSteps: config.DesignGateRootIssues.Steps(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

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
	if left, kept := readKeptApproval(t, pool, "LEGION-1"); kept {
		t.Fatalf("approval after the publish = %+v, want none", left)
	}
}

func TestAReceiptTimeoutOnASupersededCatchUpHandsOverWhatItNamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	const ask = catchUpApprovalText
	now := time.Now()
	keepCatchUpApproval(t, pool, records, "LEGION-1")
	keptCatchUp(t, pool, records, "LEGION-1", 1, now)
	leased, payload := leaseCatchUp(t, pool, records, "LEGION-1", now)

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
		supervisor: sup, project: "legion", now: func() time.Time { return now }, gatedSteps: config.DesignGateRootIssues.Steps(),
		engine: catchUpApprovalEngine(records, now), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	if err := runner.notice(ctx, leased, payload); err != nil {
		t.Fatalf("run the catch-up whose receipt timed out: %v", err)
	}
	publisher.ranHook(t)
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
	if left, kept := readKeptApproval(t, pool, "LEGION-1"); !kept || left.claimedBy == 0 {
		t.Fatalf("approval after the hand-over = %+v, %t; want it claimed by the fresh catch-up", left, kept)
	}
}

func TestACatchUpWhoseReholdsAreSpentHandsOverWhatItNamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	const ask = catchUpApprovalText
	now := time.Now()
	keepCatchUpApproval(t, pool, records, "LEGION-1")
	keptCatchUp(t, pool, records, "LEGION-1", 1, now)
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
		supervisor: sup, project: "legion", now: func() time.Time { return now }, gatedSteps: config.DesignGateRootIssues.Steps(),
		engine: catchUpApprovalEngine(records, now), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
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
	if left, kept := readKeptApproval(t, pool, "LEGION-1"); !kept || left.claimedBy == 0 {
		t.Fatalf("approval after the spent catch-up = %+v, %t; want it claimed by the fresh catch-up", left, kept)
	}
}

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
			const ask = catchUpApprovalText
			now := time.Now()
			keepCatchUpApproval(t, pool, records, "LEGION-1")
			keptCatchUp(t, pool, records, "LEGION-1", 1, now)
			leased, payload := leaseCatchUp(t, pool, records, "LEGION-1", now)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.FinishOutbox(ctx, tx, leased.ID, leased.LeaseToken)
			}); err != nil {
				t.Fatalf("finish the spent catch-up: %v", err)
			}
			payload.Resends = len(noticeReholdDelays)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
				notices: &hookPublisher{}, supervisor: sup, project: "legion", now: func() time.Time { return now },
				gatedSteps: config.DesignGateRootIssues.Steps(), engine: catchUpApprovalEngine(records, now),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
			reported := reportedNotice{issue: "LEGION-1", notice: payload, key: record.OutboxKey(leased.ID), architect: token}
			if err := runner.reholdNotice(ctx, reported, notify.ReasonReceiptTimeout, "ses-architect"); err != nil {
				t.Fatalf("answer the late report of the spent copy: %v", err)
			}

			naming := catchUpsNaming(t, pool, "LEGION-1", leased.ID, ask)
			if named := namingRef(naming); named != tc.want {
				t.Fatalf("the catch-ups after the late report name %s %d times: %v, want %d", ask, named, naming, tc.want)
			}
			left, kept := readKeptApproval(t, pool, "LEGION-1")
			if !kept || (left.claimedBy != 0) != (tc.want == 1) {
				t.Fatalf("approval after the late report = %+v, %t; want it kept and claimed only by a fresh catch-up of a root that hears", left, kept)
			}
		})
	}
}
