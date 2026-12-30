package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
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

func TestAReleaseCountsThroughTheLauncherThePodOfAnAgentRunThatEndedAfterItsFirstRead(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	launcherReads := fmt.Errorf("%w: %w", runtime.ErrShimCannotReadWorkspace, taskway.ErrLauncherReadsWorkspace)
	refused := errors.New("the launcher is away")
	for _, tc := range []struct {
		name    string
		last    launcherAnswer
		outcome api.ReleaseOutcome
		reason  string
		commits int
	}{
		{name: "the launcher counts the pod after the stop", last: launcherAnswer{work: runtime.WorkspaceWork{Count: 2}},
			outcome: api.ReleaseDeletedLost, reason: releaseLauncherRead, commits: 2},
		{name: "the launcher refuses the read after the stop", last: launcherAnswer{err: refused},
			outcome: api.ReleaseDeletedReadRefused, reason: releaseLauncherUnread + refused.Error(), commits: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, issue, claim.RoleImplementer)
			if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
				Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 1, Session: "ses_agent",
				State: supervise.StateReady, Locator: workingPane(token), ActivityAt: time.Now(),
			}); err != nil {
				t.Fatal(err)
			}
			pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-209", Kind: runtime.ProjectSandboxIssue,
				Issue: issue, Tree: issue, PodUID: "uid-209", ConfiguredImage: true}}, readErr: launcherReads,
				launcherAnswers: []launcherAnswer{{}, tc.last}}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
			var once sync.Once
			records.activityRead = func(claim.Token) {
				once.Do(func() {
					ended, _ := sup.Machine(token)
					if err := ended.Handle(t.Context(), supervise.RequestExit{Claim: token, Generation: 1, Session: "ses_agent",
						Reason: "its work is done"}); err != nil || supervise.SaidReady(ended.View().State) {
						t.Errorf("the exit of the agent answered %v and left it %s, want it no longer running", err, ended.View().State)
					}
				})
			}
			line := releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods, answerAtOnce(sup))}, "legion-legion-legion-209")
			if line.Outcome != tc.outcome || line.Reason != tc.reason || line.Commits == nil || *line.Commits != tc.commits {
				t.Errorf("the line of the pod is %s, want %s with %d commits and the reason %q", lineJSON(line), tc.outcome, tc.commits, tc.reason)
			}
		})
	}
}

func TestAReleaseCountsThroughTheLauncherThePodOfAnAgentRunItCouldNotAskWhileItsLauncherWasAway(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-210"
	launcherReads := fmt.Errorf("%w: %w", runtime.ErrShimCannotReadWorkspace, taskway.ErrLauncherReadsWorkspace)
	for _, tc := range []struct {
		name     string
		away     []int
		runs     bool
		noOutbox bool
		answers  []launcherAnswer
	}{
		{name: "it ended at the first read", away: []int{1}, answers: []launcherAnswer{{work: runtime.WorkspaceWork{Count: 2}}}},
		{name: "it ended at the read before the stop", away: []int{2}, answers: []launcherAnswer{{}, {work: runtime.WorkspaceWork{Count: 2}}}},
		{name: "it runs, and the daemon has no way to ask it", away: []int{1, 2}, runs: true, noOutbox: true,
			answers: []launcherAnswer{{work: runtime.WorkspaceWork{Count: 2}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, issue, claim.RoleImplementer)
			if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
				Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 1, Session: "ses_agent",
				State: supervise.StateReady, Locator: workingPane(token), ActivityAt: time.Now(),
			}); err != nil {
				t.Fatal(err)
			}
			pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-210", Kind: runtime.ProjectSandboxIssue,
				Issue: issue, Tree: issue, PodUID: "uid-210", ConfiguredImage: true}}, launcherAnswers: tc.answers}
			pods.onRead = func(read int) error {
				if !slices.Contains(tc.away, read) {
					return launcherReads
				}
				if !tc.runs {
					ended, _ := sup.Machine(token)
					if err := ended.Handle(t.Context(), supervise.RequestExit{Claim: token, Generation: 1, Session: "ses_agent",
						Reason: "its work is done"}); err != nil || supervise.SaidReady(ended.View().State) {
						t.Errorf("the exit of the agent answered %v and left it %s, want it no longer running", err, ended.View().State)
					}
				}
				return fmt.Errorf("%s has no connection to ask over", token)
			}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
			asks := answerAtOnce(sup)
			if tc.noOutbox {
				asks = func(*projectReleaser) {}
			}
			line := releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods, asks)}, "legion-legion-legion-210")
			pods.mu.Lock()
			reads := len(pods.reads)
			pods.mu.Unlock()
			if want := tc.away[len(tc.away)-1]; reads != want || len(line.Asked) != 0 {
				t.Fatalf("the release asked for %d reads and its line is %s, want %d reads and nobody asked", reads, lineJSON(line), want)
			}
			if line.Outcome != api.ReleaseDeletedLost || line.Reason != releaseLauncherRead || line.Commits == nil || *line.Commits != 2 {
				t.Errorf("the line of the pod is %s, want deleted_lost with the 2 commits its launcher counted after the stop", lineJSON(line))
			}
		})
	}
}

func TestAReleaseReadsAfterTheStopWhenTheLauncherRefusedALaterReadThanAShimsCount(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-211"
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 1, Session: "ses_agent",
		State: supervise.StateReady, Locator: workingPane(token), ActivityAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	refused := launcherAnswer{err: errors.New("the workspace is locked")}
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-211", Kind: runtime.ProjectSandboxIssue,
		Issue: issue, Tree: issue, PodUID: "uid-211", ConfiguredImage: true}},
		launcherAnswers: []launcherAnswer{refused, refused, {work: runtime.WorkspaceWork{Count: 2}}}}
	pods.onRead = func(read int) error {
		if read == 1 {
			return nil
		}
		return fmt.Errorf("%w: %w", runtime.ErrShimCannotReadWorkspace, taskway.ErrLauncherReadsWorkspace)
	}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	line := releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods, answerAtOnce(sup))}, "legion-legion-legion-211")
	if len(line.Asked) != 1 || line.Outcome != api.ReleaseDeletedLost || line.Commits == nil || *line.Commits != 2 {
		t.Errorf("the line of the pod is %s, want its agent asked and deleted_lost with the 2 commits its launcher counted after the stop", lineJSON(line))
	}
}
