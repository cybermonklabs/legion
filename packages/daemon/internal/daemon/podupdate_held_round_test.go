package daemon

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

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
		project: podUpdateProject, dispatchProject: "LEGION", now: time.Now, alerts: noTopicAlerts(r.t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	for _, kind := range []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice} {
		for _, row := range r.rows(kind) {
			row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
			if err := runner.execute(r.ctx, row); err != nil && !errors.Is(err, wait.ErrWaiting) {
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

func toldOn(t *testing.T, told map[string][]record.Notice, topic string) record.Notice {
	t.Helper()
	if len(told) != 1 || len(told[topic]) != 1 {
		t.Fatalf("the update-stalled notices were published on %v, want one, on %s alone", slices.Sorted(maps.Keys(told)), topic)
	}
	return told[topic][0]
}

func TestPodUpdateTellsTheArchitectAloneOfTheControllersOrTheOperatorsHold(t *testing.T) {
	t.Parallel()
	implementer := holdName(t, claim.RoleImplementer)
	for _, tc := range []struct {
		by    supervise.SuspendSource
		words string
		lift  string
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
			outputs := captureNoticeOutputs(t, runner)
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
			messages := outputs.requireCount(t, podUpdateIssue, 1)
			architect := rig.tokens[claim.RoleArchitect]
			for _, want := range []string{string(record.UpdateStalledNotice), "suspended architect " + string(architect) + " (suspended)",
				"legion claims resume --claim " + string(architect)} {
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
