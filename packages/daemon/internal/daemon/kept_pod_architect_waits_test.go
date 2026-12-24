package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The notice of a round that kept a held pod a launch waits on reaches no session where that
// launch is the issue's own architect's: only the round's replacement lets the launch into a pod,
// the keep made none, and no later round opens over the pod while the keep stands
// (podHolds.keptForWaitingLaunch), so the row would wait for a session that cannot come. That holds
// for the update-stalled notice of a keep whose read found work or failed, and for the
// workspace-no-reader notice of a keep whose read found no reader (recordPodKept), which names no
// pod of its own and is of the issue's one pod. The notice goes to the issue once, without a
// publish attempt to the blocked architect or a copy to the controller or alert route.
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
		name    string
		notice  func(pod string, architect claim.Token) record.Notice
		pod     string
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
			outputs := captureNoticeOutputs(t, runner)
			notice := tc.notice(tc.pod, architect)
			row := leasedOutboxRow(t, rig.pool, rig.records, mustOutboxRow(t, podUpdateIssue, notice, time.Now()))
			for range 2 {
				err := runner.notice(rig.ctx, row, notice)
				if tc.waits {
					if !errors.Is(err, wait.ErrWaiting) {
						t.Fatalf("the architect can still start after another pod's notice: got %v, want a wait", err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("run the %s notice: %v", notice.Kind, err)
				}
			}

			for _, body := range outputs.requireCount(t, podUpdateIssue, tc.written) {
				for _, want := range []string{string(notice.Kind) + ":", tc.pod, "its own launch waits for the update round"} {
					if !strings.Contains(body, want) {
						t.Errorf("the message on %s %q does not include %q", podUpdateIssue, body, want)
					}
				}
			}
			attempts, delivered := publisher.snapshot()
			if len(delivered) != 0 || (!tc.waits && attempts != 0) {
				t.Fatalf("made %d publish attempts and delivered %+v, want no delivery and no attempt for a self-blocked architect", attempts, delivered)
			}
			if tc.waits {
				if _, queued := outboxRowOf(t, rig.pool, row.ID); !queued {
					t.Fatal("the different pod's notice row did not wait for the architect")
				}
				return
			}
			if err := runner.finish(rig.ctx, row); err != nil {
				t.Fatalf("finish the issue-only notice under its lease: %v", err)
			}
			if _, queued := outboxRowOf(t, rig.pool, row.ID); queued {
				t.Fatal("the self-blocked architect's notice row did not end on the issue")
			}
		})
	}
}
