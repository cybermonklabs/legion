package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestBothReplacementLastWordsRequireTheCurrentPauseDiskProof(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleArchitect))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleArchitect, podUpdateRound)
	rig.suspendBy(claim.RoleArchitect, supervise.SuspendedByReleased)
	rig.clock.advance(3 * podUpdateGrace)
	pause := openLegionPause(t, rig.pool, podUpdateStart)
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart)
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(time.Minute))
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	holds, err := rig.s.podPauseHolds(rig.ctx, claims, rig.clock.Now(), "")
	if err != nil || len(holds[podUpdateIssue]) != 1 {
		t.Fatalf("round's pause holds = %+v, %v", holds, err)
	}
	if h := holds[podUpdateIssue][0]; h.End != "" || !h.EndedAt.IsZero() || h.UnusedSince.IsZero() {
		t.Fatalf("unused round hold = %+v, want its durable end unchanged", h)
	}
	for _, tc := range []struct {
		name   string
		read   workspaceRead
		refuse bool
	}{
		{name: "an ordinary clean read predates the unused hold", refuse: true},
		{name: "an ordinary dirty read under breaking drift", read: workspaceRead{work: runtime.WorkspaceWork{Changed: true}}, refuse: true},
		{name: "an all-head read failed", read: workspaceRead{allHeads: true, err: errors.New("disk unreadable")}, refuse: true},
		{name: "an all-head read found work", read: workspaceRead{allHeads: true, work: runtime.WorkspaceWork{Count: 1}}, refuse: true},
		{name: "the all-head clean proof", read: workspaceRead{allHeads: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := tc.read
			read.at = rig.clock.Now()
			for _, due := range []struct {
				name  string
				check func(string, string, workspaceRead, *roundEnd) func(context.Context) error
			}{{"through a process", rig.s.replacementDue}, {"by issue", rig.s.issueReplacementDue}} {
				var ended roundEnd
				err := due.check(podUpdateIssue, podUpdateRound, read, &ended)(rig.ctx)
				if tc.refuse {
					if !errors.Is(err, errReplacementNotDue) || !strings.Contains(err.Error(), "needs an all-head clean read") {
						t.Errorf("%s last word = %v, want the missing post-pause disk proof refused", due.name, err)
					}
				} else if err != nil {
					t.Errorf("%s clean all-head last word = %v, want allowed", due.name, err)
				}
			}
		})
	}
}

func TestAPostPauseDeclineNamesThePodActuallyReadWithoutWakingIt(t *testing.T) {
	t.Parallel()
	for _, pod := range []string{"", "read-pod"} {
		payload := record.IssueWorkspaceCheck{Launcher: true, AllHeads: true, PodUID: "queued-pod"}
		work := runtime.WorkspaceWork{PodUID: pod, Count: 1}
		decline, _, _, err := (&outbox{owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).declineFor(context.Background(), "LEGION-208", payload, time.Now(), work, nil)
		want := pod
		if want == "" {
			want = "queued-pod"
		}
		if err != nil || decline.PodUID != want || !decline.Kept || decline.Message != nil {
			t.Fatalf("post-pause decline = %+v, %v, want pod %s retained with no notice", decline, err, want)
		}
	}
}
