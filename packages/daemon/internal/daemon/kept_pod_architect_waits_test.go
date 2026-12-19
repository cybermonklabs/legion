package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The notice of a round that kept a held pod a launch waits on reaches no session where that
// launch is the issue's own architect's: only the round's replacement lets the launch into a pod,
// the keep made none, and no later round opens over the pod while the keep stands
// (podHolds.keptForWaitingLaunch), so the row would wait for a session that cannot come. That holds
// for the update-stalled notice of a keep whose read found work or failed, and for the
// workspace-no-reader notice of a keep whose read found no reader (recordPodKept), which names no
// pod of its own and is of the issue's one pod. Its words go on the issue instead, once, however
// often the row runs (architectCannotTake, writeUnheardPodNotice), and the row ends.
//
// The control is the update-stalled notice of a round that kept another pod than the architect's
// launch waits on: that architect's session can still come, so the row waits for it and the issue
// is written nothing.
func TestAKeptPodsNoticeIsWrittenOnTheIssueWhenItsArchitectWaitsOnThatPod(t *testing.T) {
	t.Parallel()
	stalled := func(pod string, architect claim.Token) record.Notice {
		return record.Notice{Kind: record.UpdateStalledNotice, Role: claim.RoleArchitect,
			Reason: "A project's pause held pod " + pod + " of " + podUpdateIssue + ". The round kept the pod and its disk, and ended.",
			Update: &record.UpdateStalled{Round: "pod:" + pod, Pod: pod, Reasons: podUpdateExchangeDrift,
				Waiting: []record.UpdateWaiting{{Claim: string(architect), Role: claim.RoleArchitect, State: "queued"}}}}
	}
	for _, tc := range []struct {
		name string
		// notice is the notice of the kept round, of pod pod; the architect's launch waits on
		// podUpdatePod.
		notice func(pod string, architect claim.Token) record.Notice
		pod    string
		// written is how many messages on the issue carry the notice's words, and waits whether
		// the row waits for its architect instead.
		written int
		waits   bool
	}{
		{name: "its_architect_waits_on_the_pod_an_update-stalled_notice_names", notice: stalled, pod: podUpdatePod, written: 1},
		{name: "its_architect_waits_on_the_pod_no_path_can_read", pod: podUpdatePod, written: 1,
			notice: func(pod string, _ claim.Token) record.Notice {
				return record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect,
					Reason: "The daemon did not delete pod " + pod + " of " + podUpdateIssue + ". The workspace check for an update round that replaces the pod found no reader."}
			}},
		{name: "control:_its_architect_waits_on_another_pod", notice: stalled, pod: "pod-other", waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleArchitect))
			architect := rig.tokens[claim.RoleArchitect]
			rig.drifts(podUpdateExchangeDrift)
			rig.refuseUntilReplaced(claim.RoleArchitect)
			rig.diesRefused(claim.RoleArchitect)
			rig.awaitClaim(claim.RoleArchitect, "its launch to wait on the pod's round", func(c supervise.Claim) bool {
				return podOf(c.AwaitsPod) == podUpdatePod
			})

			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, podUpdateIssue))
			runner := noticeRunner(t, rig, publisher)
			notice := tc.notice(tc.pod, architect)
			row := leasedOutboxRow(t, rig.pool, rig.records, mustOutboxRow(t, podUpdateIssue, notice, time.Now()))
			// The row runs twice, as a run whose finish was lost runs again.
			for range 2 {
				err := runner.notice(rig.ctx, row, notice)
				if tc.waits {
					if err == nil {
						t.Fatal("the notice of an architect whose launch waits on another pod ran to an end, want it to wait for its architect")
					}
					continue
				}
				if err != nil {
					t.Fatalf("run the %s notice: %v", notice.Kind, err)
				}
			}

			var written int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where kind = 'dispatch_message' and issue = $1
				and payload->>'body' like '%' || $3 || ' notice%' and payload->>'body' like '%' || $2 || '%'`,
				podUpdateIssue, tc.pod, string(notice.Kind)).Scan(&written); err != nil {
				t.Fatalf("count the messages on the issue: %v", err)
			}
			if written != tc.written {
				t.Fatalf("messages on the issue with the notice's words = %d, want %d", written, tc.written)
			}
			if _, delivered := publisher.snapshot(); len(delivered) != 0 {
				t.Fatalf("the notice was published %+v, want nothing: its architect holds no session", delivered)
			}
		})
	}
}
