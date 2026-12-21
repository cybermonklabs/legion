package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// mergedHeadsRelease releases, or dry-runs, the one pod of LEGION-208, in which no role process
// runs, so its launcher reads its workspace (launcherRead), over a record whose merged heads are
// heads or whose read of them fails with err.
func mergedHeadsRelease(t *testing.T, pods *releasePods, heads []string, err error, dryRun bool) api.ReleasedSandbox {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateRetired}, ""); err != nil {
		t.Fatal(err)
	}
	pods.sandboxes = []runtime.ProjectSandbox{{Name: launcherReadPod, Kind: runtime.ProjectSandboxIssue, Issue: "LEGION-208",
		Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		mergedHeads: heads, mergedHeadsErr: err}
	if !dryRun {
		return releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods)}, launcherReadPod)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	view, started, startErr := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
	if startErr != nil || started || !view.DryRun {
		t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, startErr)
	}
	return releaseLine(t, view, launcherReadPod)
}

// The release reads a pod in which no role process runs through its launcher with the merged
// heads the issue's record names, as the idle release's check of a pod no claim owns does
// (readWithMergedHeads): a squash merge leaves the merged branch's commits on no remote branch,
// and without its heads the launcher would count them as work that no push keeps, so the pod of a
// merged issue would be deleted as one that lost work. A record whose merged heads cannot be read
// is a read not made, so the pod is deleted unread and the line says why.
func TestProjectReleaseLauncherReadLeavesOutTheMergedHeadsTheRecordNames(t *testing.T) {
	t.Parallel()
	merged := []string{"0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"}
	unreadable := errors.New("the record of LEGION-208 could not be read")
	for _, tc := range []struct {
		name    string
		heads   []string
		err     error
		outcome api.ReleaseOutcome
		reason  string
		// sent is the merged heads the one launcher read is sent; nil where no read is made.
		sent [][]string
	}{
		{name: "the record names the heads of the merged pull request", heads: merged, outcome: api.ReleaseDeletedClean,
			reason: releaseLauncherRead, sent: [][]string{merged}},
		{name: "the record names none", outcome: api.ReleaseDeletedClean, reason: releaseLauncherRead, sent: [][]string{nil}},
		{name: "the merged heads cannot be read", err: unreadable, outcome: api.ReleaseDeletedUnread,
			reason: releaseLauncherUnread + "the merged heads the record of LEGION-208 names could not be read, so no read of its workspace was made: " + unreadable.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, dryRun := range []bool{false, true} {
				pods := &releasePods{launcherAnswers: []launcherAnswer{{work: runtime.WorkspaceWork{Head: passedOverHead}}}}
				line := mergedHeadsRelease(t, pods, tc.heads, tc.err, dryRun)
				if line.Outcome != tc.outcome || line.Reason != tc.reason || len(line.Asked) != 0 {
					t.Errorf("dry run %v: the pod's line is %s, want %s with the reason %q and nobody asked", dryRun, lineJSON(line), tc.outcome, tc.reason)
				}
				pods.mu.Lock()
				sent := slices.Clone(pods.launcherHeads)
				pods.mu.Unlock()
				if !slices.EqualFunc(sent, tc.sent, slices.Equal[[]string]) {
					t.Errorf("dry run %v: the launcher reads were sent the merged heads %q, want %q", dryRun, sent, tc.sent)
				}
			}
		})
	}
}
