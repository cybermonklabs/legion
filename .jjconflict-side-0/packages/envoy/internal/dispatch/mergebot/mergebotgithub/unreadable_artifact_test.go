package mergebotgithub_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestUnreadableArtifactReturnsAReadFailureInsteadOfFinalUnknown(t *testing.T) {
	t.Parallel()
	reads, gh := newReads(t)
	good := gh.zipped
	gh.zipped = []byte("not a zip file")
	run := mergebot.GroupRun{ID: 31, Attempt: 1, Completed: true, Conclusion: "failure"}
	if failures, err := reads.FailedTargets(t.Context(), repo, run); err == nil {
		t.Fatalf("unreadable artifact became a final unexplained job: %+v", failures)
	}
	gh.zipped = good
	failures, err := reads.FailedTargets(t.Context(), repo, run)
	if err != nil || len(failures.Jobs) != 1 || string(failures.Jobs[0].TargetsFile) != `{"version": 1}` {
		t.Fatalf("restored artifact did not read: %+v, %v", failures, err)
	}
}
