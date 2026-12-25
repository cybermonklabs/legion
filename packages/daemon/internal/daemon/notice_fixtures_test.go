package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func architectClaimOn(t *testing.T, sup *supervisor, issue string, state supervise.ClaimState, session string) {
	t.Helper()
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect, State: state, Session: session,
	}, ""); err != nil {
		t.Fatalf("create the architect claim of %s: %v", issue, err)
	}
}

func architectTopicToken(t *testing.T, issue string) claim.Token {
	t.Helper()
	return mustClaimToken(t, issue, claim.RoleArchitect)
}

func confirmedAnswer(reason, holder string) error {
	return fmt.Errorf(`publish notice: listener returned 504 Gateway Timeout: {"reason":%q,"holder":%q}: %w`, reason, holder,
		notify.ErrNotDelivered{Reason: reason, Holder: holder})
}

func noticeRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatalf("read the notice row: %v", err)
	}
	return id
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

func comesUp(t *testing.T, machine *supervise.Machine, ready bool) {
	t.Helper()
	c := machine.Claim()
	events := []supervise.Event{
		supervise.StreamHello{Claim: c.Token, Generation: c.Generation},
		supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: c.Session, SessionFile: c.SessionFile},
	}
	if ready {
		events = append(events, supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: c.Session})
	}
	for _, event := range events {
		if err := machine.Handle(t.Context(), event); err != nil {
			t.Fatalf("bring up the %s's launch %d: handle %T: %v", c.Role, c.Generation, event, err)
		}
	}
	testwait.Returns(t, "the claim to complete registration", machine.Wait)
}

type noReaderRig struct {
	pool    *store.Pool
	records record.Store
	runner  *outbox
	clock   time.Time
	notice  record.Notice
	row     int64
}

func newNoReaderRig(t *testing.T, lingers bool, publisher outboxNotices) *noReaderRig {
	t.Helper()
	ctx := context.Background()
	rig := &noReaderRig{pool: isolatedOutboxPool(t), records: record.NewStore(), clock: time.Now().UTC().Truncate(time.Microsecond)}
	noticeTree(t, rig.pool, rig.records, lingers)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_arch")
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return rig.clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return rig.clock }}
	st, err := testpg.OpenStore(ctx, rig.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	reason := "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."
	rig.notice = record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}
	architect := mustOutboxRow(t, "LEGION-1", rig.notice, rig.clock)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", store.IdleReleaseDecline{At: rig.clock, Role: claim.RoleArchitect,
		Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
			Evidence:  []string{"architect: the shim refused workspace-work in a response frame"},
			Architect: store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload}}}); err != nil || !told {
		t.Fatalf("record the read of pod-a = %t, %v; want its architect notice queued", told, err)
	}
	rig.row = rig.observed(t).Architect.OutboxID
	if err := rig.pool.QueryRow(ctx, `select max(next_at) from outbox where issue = 'LEGION-1'`).Scan(&rig.clock); err != nil {
		t.Fatalf("read when the notice is due: %v", err)
	}
	rig.clock = rig.clock.UTC()
	return rig
}

func (rig *noReaderRig) observed(t *testing.T) store.NoReaderObservation {
	t.Helper()
	return noReaderObservation(t, rig.pool)
}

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

func (rig *noReaderRig) wantOutcome(t *testing.T, when, outcome string, delivered time.Time) {
	t.Helper()
	got, at := rig.architectOutcome(t)
	if got != outcome || (at == nil) != delivered.IsZero() || (at != nil && !at.Equal(delivered)) {
		t.Fatalf("%s: architect_outcome = %q, architect_delivered_at = %v; want %q, delivered at %v", when, got, at, outcome, delivered)
	}
}
