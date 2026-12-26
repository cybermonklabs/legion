package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type unheardEnding struct {
	name    string
	lingers bool
	claims  func(r *unheardRig) []supervise.Claim
	issue   string
	asTold  func(record.Notice) record.Notice
	answer  func(r *unheardRig)
	run     func(r *unheardRig, row record.OutboxRow, told record.Notice)
	diskToo bool
}

func rootWorking(r *unheardRig) []supervise.Claim {
	return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking)}
}

func rootRefusing(err error) func(r *unheardRig) {
	return func(r *unheardRig) { r.listener.refuse(architectTopic(r.t, "LEGION-1"), err) }
}

func rootUnheld(r *unheardRig) {
	topic := architectTopic(r.t, "LEGION-1")
	r.listener.refuse(topic, unheardNoHolder(topic))
}

func unheardEndings() []unheardEnding {
	return []unheardEnding{
		{name: "an owner the finished tree stopped", lingers: true, issue: "LEGION-1",
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateQueued)}
			}, answer: rootUnheld, diskToo: true},
		{name: "a root architect that failed", issue: "LEGION-2",
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateFailed)}
			}, answer: rootUnheld, diskToo: true},
		{name: "no architect for the issue", issue: "LEGION-9"},
		{name: "a holder that does not take the delivery mode", issue: "LEGION-2",
			claims: rootWorking, answer: rootRefusing(notify.ErrRefusedByHolder{Holder: "ses_architect_legion-1"})},
		{name: "a forward the listener's NATS grant denies", issue: "LEGION-2",
			claims: rootWorking, answer: rootRefusing(notify.ErrPublishDenied{
				Message: "envoy: the message bus denied the publish under this listener's own permissions: Permissions Violation for Publish"})},
		{name: "copies spent", issue: "LEGION-2", claims: rootWorking,
			asTold: func(notice record.Notice) record.Notice {
				notice.Resends, notice.ResendOf = len(noticeReholdDelays), 77
				return notice
			},
			answer: rootRefusing(notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_architect_legion-1"})},
		{name: "a message the listener refuses", issue: "LEGION-2",
			claims: rootWorking, answer: rootRefusing(notify.ErrMessageRefused{Status: 413, Message: "nats: maximum payload exceeded"})},
		{name: "the finished-tree check at a re-hold", lingers: true, issue: "LEGION-1",
			claims: rootWorking, diskToo: true,
			run: func(r *unheardRig, row record.OutboxRow, told record.Notice) {
				r.drain(1)
				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateQueued)})
				for _, event := range []string{"evt-failed", "evt-failed-again"} {
					report := laneReport{event, "delivery_failed", architectTopic(r.t, "LEGION-1"), noticeSummary(told.Kind, row.Issue), told,
						record.OutboxKey(row.ID), "ses_architect_legion-1"}
					if err := r.runner.rehold(r.ctx, report.envelope(r.t)); err != nil {
						r.t.Fatalf("rehold the notice on report %s: %v", event, err)
					}
				}
				r.drain(2)
			}},
	}
}

func (r *unheardRig) endAt(tc unheardEnding, told record.Notice) {
	r.t.Helper()
	if tc.claims != nil {
		r.withClaims(tc.claims(r))
	}
	if tc.answer != nil {
		tc.answer(r)
	}
	if tc.asTold != nil {
		told = tc.asTold(told)
	}
	row := r.queue(tc.issue, told)
	if tc.run != nil {
		tc.run(r, row, told)
		return
	}
	r.runLost(row)
	r.drain(3)
}

func TestADiskNoticeIsHandedToTheControllerOnlyWhereNoArchitectWillHoldTheRole(t *testing.T) {
	t.Parallel()
	for _, tc := range unheardEndings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{lingers: tc.lingers})
			kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
				Reason: "The daemon did not delete the pod of " + tc.issue + " (pod pod-a)."}
			r.endAt(tc, kept)
			want := 0
			if tc.diskToo {
				want = 1
			}
			taken := r.listener.taken(controllerRoleTopic, record.WorkspaceKeptNotice)
			if len(taken) != want {
				t.Fatalf("the controller's role topic took %d copies of the workspace-kept notice, want %d", len(taken), want)
			}
			if want == 1 && taken[0].Reason != kept.Reason {
				t.Errorf("the controller's copy says %q, want the notice's words %q", taken[0].Reason, kept.Reason)
			}
			r.wantNoUnheard()
		})
	}
}
