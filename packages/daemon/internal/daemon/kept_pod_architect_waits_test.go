package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The update-stalled notice of a round that kept a held pod a launch waits on reaches no session
// where that launch is the issue's own architect's: only the round's replacement lets the launch
// into a pod, the keep made none, and no later round opens over the pod while the keep stands
// (podHolds.keptForWaitingLaunch), so the row would wait for a session that cannot come. Its words
// go on the issue instead, once, however often the row runs (architectAwaitsTheKeptPod,
// writeUnheardPodNotice), and the row ends.
//
// The control is the same notice of a round that kept another pod than the architect's launch
// waits on: that architect's session can still come, so the row waits for it and the issue is
// written nothing.
func TestAKeptPodsNoticeIsWrittenOnTheIssueWhenItsArchitectWaitsOnThatPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// pod is the pod the kept round's notice names; the architect's launch waits on
		// podUpdatePod.
		pod string
		// written is how many messages on the issue carry the notice's words, and waits whether
		// the row waits for its architect instead.
		written int
		waits   bool
	}{
		{name: "its_architect_waits_on_the_kept_pod", pod: podUpdatePod, written: 1},
		{name: "control:_its_architect_waits_on_another_pod", pod: "pod-other", waits: true},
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
			stalled := record.Notice{Kind: record.UpdateStalledNotice, Role: claim.RoleArchitect,
				Reason: "A project's pause held pod " + tc.pod + " of " + podUpdateIssue + ". The round kept the pod and its disk, and ended.",
				Update: &record.UpdateStalled{Round: "pod:" + tc.pod, Pod: tc.pod, Reasons: podUpdateExchangeDrift,
					Waiting: []record.UpdateWaiting{{Claim: string(architect), Role: claim.RoleArchitect, State: "queued"}}}}
			row := leasedOutboxRow(t, rig.pool, rig.records, mustOutboxRow(t, podUpdateIssue, stalled, time.Now()))
			// The row runs twice, as a run whose finish was lost runs again.
			for range 2 {
				err := runner.notice(rig.ctx, row, stalled)
				if tc.waits {
					if err == nil {
						t.Fatal("the notice of an architect whose launch waits on another pod ran to an end, want it to wait for its architect")
					}
					continue
				}
				if err != nil {
					t.Fatalf("run the update-stalled notice: %v", err)
				}
			}

			var written int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where kind = 'dispatch_message' and issue = $1
				and payload->>'body' like '%update-stalled notice%' and payload->>'body' like '%' || $2 || '%'`,
				podUpdateIssue, tc.pod).Scan(&written); err != nil {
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
