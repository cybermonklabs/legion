package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldRoundRig is a round over the rig's issue, a tree root, whose implementer suspendedBy holds
// suspended, beside a tester that answers and the issue's own architect, ready. The round is
// carried to its bound and swept there once.
func heldRoundRig(t *testing.T, suspendedBy supervise.SuspendSource) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleArchitect, state: supervise.StateReady, session: true, inPod: true,
			contract: api.DaemonAPIVersion()},
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true,
			contract: api.DaemonAPIVersion(), suspendedBy: suspendedBy},
		readyWorker(claim.RoleTester),
	)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleArchitect, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.clockAt(podUpdateBound)
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at the bound %s ReplacePod was called %d times under a %s suspension", podUpdateBound, len(calls), suspendedBy)
	}
	wantNoRefusedNotice(t, rig)
	return rig
}

func (r *podUpdateRig) stallDelivery() map[string][]record.Notice {
	r.t.Helper()
	registerProjectControllerAs(r.t, r.pool.Config().ConnString(), podUpdateProject, "ses_controller")
	listener := &holderPublisher{}
	listener.holds(legionController, "ses_controller")
	runner := &outbox{log: quietLogger(), pool: r.pool, records: r.records, notices: listener, supervisor: r.sup,
		project: podUpdateProject, dispatchProject: "LEGION", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	for _, kind := range []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice} {
		for _, row := range r.rows(kind) {
			row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
			if err := runner.execute(r.ctx, row); err != nil &&
				!(kind == record.OutboxKindControllerNotice && errors.Is(err, errRetiredControllerNoticeSettled)) {
				r.t.Fatalf("run the %s row %d: %v", kind, row.ID, err)
			}
		}
	}
	_, delivered := listener.snapshot()
	byTopic := map[string][]record.Notice{}
	for _, published := range delivered {
		if notice, ok := published.payload.(record.Notice); ok && notice.Kind == record.UpdateStalledNotice {
			byTopic[published.topic] = append(byTopic[published.topic], notice)
		}
	}
	return byTopic
}

func TestPodUpdateSettlesTheControllerCopyUnsentForAnOperatorOrControllerHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		by    supervise.SuspendSource
		words string
	}{
		{by: supervise.SuspendedByOperator, words: "An operator suspended implementer (suspended). Only the operator can resume it."},
		{by: supervise.SuspendedByController, words: "The controller suspended implementer (suspended). The controller can resume it."},
	} {
		t.Run(string(tc.by), func(t *testing.T) {
			rig := heldRoundRig(t, tc.by)

			if rows := rig.rows(record.OutboxKindNotice); len(rows) != 0 {
				t.Fatalf("the sweep wrote %d architect notices, want none: the round's one hold is the %s's", len(rows), tc.by)
			}
			rows := rig.rows(record.OutboxKindControllerNotice)
			if len(rows) != 1 {
				t.Fatalf("the sweep wrote %d controller rows, want the held round recorded once", len(rows))
			}
			payload, err := record.DecodeOutboxPayload(rows[0])
			notice, ok := payload.(record.ControllerNotice)
			if err != nil || !ok || !strings.Contains(notice.Reason, tc.words) {
				t.Fatalf("held round payload = %+v, %v; want it to name %q", payload, err, tc.words)
			}
			wantWaiting(t, notice, map[claim.Role]bool{claim.RoleArchitect: false, claim.RoleImplementer: false, claim.RoleTester: true})
			if delivered := rig.stallDelivery(); len(delivered) != 0 {
				t.Fatalf("held round copies published = %+v; want none", delivered)
			}
		})
	}
}
