package daemon

// Who is told of an update round a hold keeps past its bound (tellUpdateStalled): the issue's
// architect, whichever holder holds the round, and the controller's role topic gets nothing. The
// test drives the rig's real sweep to the round's bound, then runs the rows it wrote through the
// outbox's own executors, so what it reads is the topic each notice was published on.

import (
	"encoding/json"
	"maps"
	"slices"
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

// stallDelivery runs every notice and controller-notice row the sweep wrote through the outbox's
// own executors, each row leased as the outbox leases it: a notice is routed by the owner walk
// over the rig's machines (deliverNotice), and a controller notice is published to the
// controller's role topic (controllerNotice), whose live holder is the project's registered
// controller session, so a notice sent there would be seen. It answers the update-stalled notices
// published, by topic.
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
			if err := runner.execute(r.ctx, row); err != nil {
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

// toldOn holds told to one update-stalled notice, published on topic and on no other, and answers
// it.
func toldOn(t *testing.T, told map[string][]record.Notice, topic string) record.Notice {
	t.Helper()
	if len(told) != 1 || len(told[topic]) != 1 {
		t.Fatalf("the update-stalled notices were published on %v, want one, on %s alone", slices.Sorted(maps.Keys(told)), topic)
	}
	return told[topic][0]
}

// A round held past its bound by the operator's or the controller's suspension is told to the
// issue's architect alone, and the controller's role topic gets nothing: the architect decides what
// its tree does while the pod waits, asks a person to lift an operator's hold, and escalates a
// controller's hold to the controller. The notice names the held agent, its holder and who lifts
// the hold, and lists every claim the round asks.
//
// The negative control is the controller's role topic, whose live holder takes every controller
// notice the sweep writes, and which this test holds to none.
func TestPodUpdateTellsTheArchitectAloneOfTheControllersOrTheOperatorsHold(t *testing.T) {
	t.Parallel()
	implementer := holdName(t, claim.RoleImplementer)
	for _, tc := range []struct {
		by    supervise.SuspendSource
		words string
		// lift is what the notice tells the architect to do to have the hold lifted.
		lift string
	}{
		{by: supervise.SuspendedByOperator, words: "An operator suspended " + implementer + " (suspended). Only the operator can resume it.",
			lift: "To have this lifted, ask a person."},
		{by: supervise.SuspendedByController, words: "The controller suspended " + implementer + " (suspended). Only the controller can resume it.",
			lift: "ask the controller to resume it with the `legion` tool's `escalate`"},
	} {
		t.Run(string(tc.by), func(t *testing.T) {
			rig := heldRoundRig(t, tc.by)

			if rows := rig.rows(record.OutboxKindControllerNotice); len(rows) != 0 {
				t.Fatalf("the sweep wrote %d controller notices, want none: the issue's architect is told of its round", len(rows))
			}
			notice := toldOn(t, rig.stallDelivery(), architectTopic(t, podUpdateIssue))
			if notice.Role != claim.RoleArchitect {
				t.Errorf("the notice is of %q, want the architect, whose owner walk routes it", notice.Role)
			}
			for _, want := range []string{tc.words, tc.lift} {
				if !strings.Contains(notice.Reason, want) {
					t.Errorf("the architect's notice says %q, want it to say %q", notice.Reason, want)
				}
			}
			wantWaiting(t, record.ControllerNotice(notice),
				map[claim.Role]bool{claim.RoleArchitect: false, claim.RoleImplementer: false, claim.RoleTester: true})
		})
	}
}

// A round held past its bound by a suspension of the issue's own root architect is a round whose
// notice no session can take: the round asks the architect (roundAsks), its suspension is one of the
// round's holds (heldClaims), and the notice's owner walk ends at that architect, which takes no
// notice until the hold lifts. The sweep marks the round told when it queues the notice, so before,
// the row waited for the architect and nobody was told while the round stood. The notice is written
// on the issue instead, once, with the command that resumes the architect, and its row ends; the
// controller's role topic gets nothing.
//
// The trace runs the rig's real sweep to the bound, then the row through the outbox's own executor,
// as stallDelivery does, with no live holder on the architect's topic. The control is the round
// TestPodUpdateTellsTheArchitectAloneOfTheControllersOrTheOperatorsHold holds by the implementer's
// suspension, whose notice the ready architect takes.
func TestARoundItsRootArchitectsSuspensionHoldsIsWrittenOnTheIssue(t *testing.T) {
	t.Parallel()
	for _, by := range []supervise.SuspendSource{supervise.SuspendedByOperator, supervise.SuspendedByController} {
		t.Run(string(by), func(t *testing.T) {
			rig := newPodUpdateRig(t,
				podUpdateRole{role: claim.RoleArchitect, state: supervise.StateSuspended, session: true,
					contract: api.DaemonAPIVersion(), suspendedBy: by},
				readyWorker(claim.RoleImplementer),
				readyWorker(claim.RoleTester),
			)
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(claim.RoleArchitect, podUpdateRound)
			rig.awaitRound(claim.RoleImplementer, podUpdateRound)
			rig.awaitRound(claim.RoleTester, podUpdateRound)
			rig.signal(claim.RoleImplementer, "a1b2c3d")
			rig.signal(claim.RoleTester, "a1b2c3d")
			rig.clockAt(podUpdateBound)
			rig.tick()
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("at the bound ReplacePod was called %d times under the architect's %s suspension", len(calls), by)
			}
			if rows := rig.rows(record.OutboxKindControllerNotice); len(rows) != 0 {
				t.Fatalf("the sweep wrote %d controller notices, want none", len(rows))
			}

			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, podUpdateIssue))
			runner := noticeRunner(t, rig, publisher)
			stalled := 0
			for _, row := range rig.rows(record.OutboxKindNotice) {
				var notice record.Notice
				if err := json.Unmarshal(row.Payload, &notice); err != nil {
					t.Fatalf("decode notice row %d: %v", row.ID, err)
				}
				if notice.Kind != record.UpdateStalledNotice {
					continue
				}
				stalled++
				row.LeaseToken = leaseOutboxRow(t, rig.pool, row.ID)
				if err := runner.execute(rig.ctx, row); err != nil {
					t.Fatalf("run the update-stalled row %d: %v; want it written on the issue, since its architect's own suspension holds the round", row.ID, err)
				}
			}
			if stalled != 1 {
				t.Fatalf("the sweep wrote %d update-stalled notices, want one", stalled)
			}
			messages := podNoticeMessages(t, rig.pool, podUpdateIssue)
			if len(messages) != 1 {
				t.Fatalf("messages on %s = %q, want one", podUpdateIssue, messages)
			}
			architect := rig.tokens[claim.RoleArchitect]
			for _, want := range []string{"update-stalled notice", "suspended architect " + string(architect) + " (suspended)", "legion claims resume --claim " + string(architect)} {
				if !strings.Contains(messages[0], want) {
					t.Errorf("the message on the issue %q does not say %q", messages[0], want)
				}
			}
			if _, delivered := publisher.snapshot(); len(delivered) != 0 {
				t.Fatalf("the notice was published %+v, want nothing", delivered)
			}
		})
	}
}
