package daemon

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
)

func TestAReleaseReadsTheWorkspaceOfAnAgentRunThroughItsLauncher(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	launcherReads := fmt.Errorf("%w: %w", runtime.ErrShimCannotReadWorkspace, taskway.ErrLauncherReadsWorkspace)
	noAnswer := errors.New("the shim of the implementer did not answer in time")
	for _, tc := range []struct {
		name     string
		readErr  error
		launcher bool
		commits  int
		refusal  string
	}{
		{name: "the launcher of an agent run reads the workspace the shim leaves to it", readErr: launcherReads,
			launcher: true, commits: 2},
		{name: "control: a refusal of another kind keeps the workspace whole", readErr: noAnswer,
			refusal: noAnswer.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, issue, claim.RoleImplementer)
			if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
				Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
				State: supervise.StateReady, Locator: workingPane(token),
			}); err != nil {
				t.Fatal(err)
			}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore)}
			pods := &releasePods{readErr: tc.readErr,
				launcherAnswers: []launcherAnswer{{work: runtime.WorkspaceWork{Changed: true, Count: 2}}}}
			read := testReleaser(t.Context(), &projectRelease{}, records, sup, pods).readPod(t.Context(), issue)
			pods.mu.Lock()
			asked, shimReads := slices.Clone(pods.launcherReads), len(pods.reads)
			pods.mu.Unlock()
			switch {
			case shimReads != 1:
				t.Fatalf("the shim of %s was asked %d times, want once: a release asks the claim's connection first", token, shimReads)
			case tc.launcher && (!read.launcher || !read.read || read.refusal != "" || read.work.Commits != tc.commits || !read.work.WorkingCopyChanged):
				t.Fatalf("release read = %+v, want the launcher's own read of %d commits and a changed working copy", read, tc.commits)
			case tc.launcher && !slices.Equal(asked, []string{issue}):
				t.Fatalf("the launcher read %v, want one read of %s: its shim leaves the workspace to it", asked, issue)
			case !tc.launcher && (read.launcher || !read.read || !strings.Contains(read.refusal, tc.refusal)):
				t.Fatalf("release read = %+v, want the workspace kept whole for %q", read, tc.refusal)
			case !tc.launcher && len(asked) != 0:
				t.Fatalf("the launcher read %v, want none: only a run whose shim leaves the workspace to it goes that way", asked)
			}
		})
	}
}
