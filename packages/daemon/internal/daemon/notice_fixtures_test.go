package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// architectClaimOn creates issue's architect claim in state, registered as session.
func architectClaimOn(t *testing.T, sup *supervisor, issue string, state supervise.ClaimState, session string) {
	t.Helper()
	if _, _, err := sup.Create(context.Background(), supervise.Claim{
		Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect, State: state, Session: session,
	}, ""); err != nil {
		t.Fatalf("create the architect claim of %s: %v", issue, err)
	}
}

// architectTopicToken is issue's architect claim token.
func architectTopicToken(t *testing.T, issue string) claim.Token {
	t.Helper()
	return mustClaimToken(t, issue, claim.RoleArchitect)
}

// queuedNotices is every queued notice row, as "<kind> on <issue>" with its payload.
func queuedNotices(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select issue, payload::text from outbox where kind = 'notice' order by id")
	if err != nil {
		t.Fatalf("read notice rows: %v", err)
	}
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var issue, payload string
		if err := rows.Scan(&issue, &payload); err != nil {
			t.Fatalf("scan notice row: %v", err)
		}
		got = append(got, issue+" "+payload)
	}
	return got
}

// confirmedAnswer is the error notify.HTTPPublisher returns for the 504 of a listener that
// confirms a role message before it answers (packages/envoy/cmd/listener/confirmed.go), naming
// reason and the holder it forwarded to.
func confirmedAnswer(reason, holder string) error {
	return fmt.Errorf(`publish notice: listener returned 504 Gateway Timeout: {"reason":%q,"holder":%q}: %w`, reason, holder,
		notify.ErrNotDelivered{Reason: reason, Holder: holder})
}

// noticeRowID is the id of the one outbox row queued so far.
func noticeRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatalf("read the notice row: %v", err)
	}
	return id
}

// noReaderRig is LEGION-1's pod pod-a, recorded as a read that no path can make with its two
// notices queued, as the workspace check records it (store.IdleReleaseDecline.NoReader), and a
// runner over it at the rig's clock whose architect claim works on session ses_arch.
type noReaderRig struct {
	pool    *store.Pool
	records record.Store
	runner  *outbox
	clock   time.Time
	// notice is the architect's notice as the store queued it, and row its outbox row, the one the
	// record names.
	notice record.Notice
	row    int64
}

// newNoReaderRig is the rig over publisher, in a tree that lingers where lingers says so.
func newNoReaderRig(t *testing.T, lingers bool, publisher outboxNotices) *noReaderRig {
	t.Helper()
	ctx := context.Background()
	rig := &noReaderRig{pool: isolatedOutboxPool(t), records: record.NewStore(), clock: time.Now().UTC().Truncate(time.Microsecond)}
	noticeTree(t, rig.pool, rig.records, lingers)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_arch")
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return rig.clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return rig.clock }}
	st, err := store.Open(ctx, rig.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	reason := "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."
	rig.notice = record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}
	architect := mustOutboxRow(t, "LEGION-1", rig.notice, rig.clock)
	controller := mustOutboxRow(t, "LEGION-1", record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}, rig.clock)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", store.IdleReleaseDecline{At: rig.clock, Role: claim.RoleArchitect,
		Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
			Evidence:   []string{"architect: the shim refused workspace-work in a response frame"},
			Architect:  store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload},
			Controller: store.IdleReleaseRow{Kind: string(controller.Kind), Payload: controller.Payload}}}); err != nil || !told {
		t.Fatalf("record the read of pod-a = %t, %v; want its two notices queued", told, err)
	}
	rig.row = rig.observed(t).Architect.OutboxID
	// The store queues the two rows due at its own moment (now()), which is after the clock was
	// read, so the runner's clock starts there and the rows are due at its first run.
	if err := rig.pool.QueryRow(ctx, `select max(next_at) from outbox where issue = 'LEGION-1'`).Scan(&rig.clock); err != nil {
		t.Fatalf("read when the two rows are due: %v", err)
	}
	rig.clock = rig.clock.UTC()
	return rig
}

// observed is the one record of the read of pod-a, as the routes read it (noReaderObservation).
func (rig *noReaderRig) observed(t *testing.T) store.NoReaderObservation {
	t.Helper()
	return noReaderObservation(t, rig.pool)
}

// architectOutcome is the architect's end of the record as workspace_no_reader_observations holds
// it: architect_outcome, "" where it is NULL, and architect_delivered_at, nil where it is NULL.
func (rig *noReaderRig) architectOutcome(t *testing.T) (string, *time.Time) {
	t.Helper()
	var outcome *string
	var delivered *time.Time
	if err := rig.pool.QueryRow(context.Background(), `select architect_outcome, architect_delivered_at
		from workspace_no_reader_observations where architect_outbox_id = $1`, rig.row).Scan(&outcome, &delivered); err != nil {
		t.Fatalf("read the architect's end of the record: %v", err)
	}
	if outcome == nil {
		return "", delivered
	}
	return *outcome, delivered
}

// wantOutcome fails the test unless the architect's end of the record is outcome, delivered at
// delivered, or with no moment where delivered is zero.
func (rig *noReaderRig) wantOutcome(t *testing.T, when, outcome string, delivered time.Time) {
	t.Helper()
	got, at := rig.architectOutcome(t)
	if got != outcome || (at == nil) != delivered.IsZero() || (at != nil && !at.Equal(delivered)) {
		t.Fatalf("%s: architect_outcome = %q, architect_delivered_at = %v; want %q, delivered at %v", when, got, at, outcome, delivered)
	}
}

// The end of a notice of a pod no path can read takes the fact lock, so its transaction counts as
// a facts acquisition of the pool, never an outbox one, whatever class the caller's context named.
func TestTheNoReaderNoticeEndThatTakesTheFactLockCountsAsFacts(t *testing.T) {
	t.Parallel()
	rig := newNoReaderRig(t, false, &holderPublisher{})
	before := rig.pool.PG().ClassCounts()
	ctx := pg.Track(context.Background(), pg.ClassOutbox)
	row := record.OutboxRow{ID: rig.row, Issue: "LEGION-1"}
	if err := rig.runner.noReaderNoticeEnded(ctx, row, rig.notice, store.NoReaderArchitect, "not delivered"); err != nil {
		t.Fatal(err)
	}
	after := rig.pool.PG().ClassCounts()
	facts := after[pg.ClassFacts].Wait.Count - before[pg.ClassFacts].Wait.Count
	outbox := after[pg.ClassOutbox].Wait.Count - before[pg.ClassOutbox].Wait.Count
	if facts != 1 || outbox != 0 {
		t.Fatalf("notice end acquisitions: facts=%d outbox=%d, want 1 and 0", facts, outbox)
	}
	rig.wantOutcome(t, "notice end", "not delivered", time.Time{})
}
