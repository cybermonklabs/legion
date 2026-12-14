package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAPostPauseDeclineNamesThePodActuallyReadWithoutWakingIt(t *testing.T) {
	t.Parallel()
	for _, pod := range []string{"", "read-pod"} {
		payload := record.IssueWorkspaceCheck{Launcher: true, AllHeads: true, PodUID: "queued-pod"}
		work := runtime.WorkspaceWork{PodUID: pod, Count: 1}
		decline, _, _, err := (&outbox{}).declineFor(context.Background(), "LEGION-208", payload, time.Now(), work, nil)
		want := pod
		if want == "" {
			want = "queued-pod"
		}
		if err != nil || decline.PodUID != want || !decline.Kept || decline.Message != nil {
			t.Fatalf("post-pause decline = %+v, %v, want pod %s retained with no notice", decline, err, want)
		}
	}
}
