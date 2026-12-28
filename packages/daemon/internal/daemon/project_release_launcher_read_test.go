package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const launcherReadPod = "legion-legion-legion-208"

func launcherReadRelease(t *testing.T, pods *releasePods, dryRun bool) api.ReleasedSandbox {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	pods.sandboxes = []runtime.ProjectSandbox{{Name: launcherReadPod, Kind: runtime.ProjectSandboxIssue, Issue: "LEGION-208",
		Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	if !dryRun {
		return releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods)}, launcherReadPod)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	view, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
	if err != nil || started || !view.DryRun {
		t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, err)
	}
	return releaseLine(t, view, launcherReadPod)
}

func TestProjectReleaseReadsAPodWithNoRunningRoleThroughItsLauncher(t *testing.T) {
	t.Parallel()
	refused := errors.New("read LEGION-208's workspace: no launcher of pod uid-208 that reads a workspace is connected")
	for _, tc := range []struct {
		name    string
		answer  launcherAnswer
		outcome api.ReleaseOutcome
		commits int
		changed bool
		reason  string
	}{
		{name: "the launcher's read finds work", outcome: api.ReleaseDeletedLost, commits: 2, changed: true, reason: releaseLauncherRead,
			answer: launcherAnswer{work: runtime.WorkspaceWork{Head: passedOverHead, Changed: true, Commits: []string{passedOverCommit, launchReadCommit}, Count: 2}}},
		{name: "the launcher's read finds none", outcome: api.ReleaseDeletedClean, commits: 0, reason: releaseLauncherRead,
			answer: launcherAnswer{work: runtime.WorkspaceWork{Head: passedOverHead}}},
		{name: "control: the launcher refuses the read", outcome: api.ReleaseDeletedUnread, commits: -1, answer: launcherAnswer{err: refused},
			reason: releaseLauncherUnread + refused.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, dryRun := range []bool{false, true} {
				pods := &releasePods{launcherAnswers: []launcherAnswer{tc.answer}}
				line := launcherReadRelease(t, pods, dryRun)
				counted := line.Commits != nil && line.WorkingCopyChanged != nil
				switch {
				case line.Outcome != tc.outcome || line.Reason != tc.reason || line.Refusal != "" || len(line.Asked) != 0:
					t.Errorf("dry run %v: the pod's line is %s, want %s with the reason %q, no refusal and nobody asked", dryRun, lineJSON(line), tc.outcome, tc.reason)
				case tc.commits < 0 && (line.Commits != nil || line.WorkingCopyChanged != nil):
					t.Errorf("dry run %v: the pod's line is %s, want no count: its launcher read nothing", dryRun, lineJSON(line))
				case tc.commits >= 0 && (!counted || *line.Commits != tc.commits || *line.WorkingCopyChanged != tc.changed):
					t.Errorf("dry run %v: the pod's line is %s, want the launcher's count %d and changed=%v", dryRun, lineJSON(line), tc.commits, tc.changed)
				}
				pods.mu.Lock()
				launcherReads, reads, deleted := slices.Clone(pods.launcherReads), len(pods.reads), slices.Clone(pods.deleted)
				pods.mu.Unlock()
				if !slices.Equal(launcherReads, []string{"LEGION-208"}) || reads != 0 {
					t.Errorf("dry run %v: the pod's launcher read %v and a role's shim %d times, want the launcher once and no shim: no role process runs there",
						dryRun, launcherReads, reads)
				}
				if want := []string{"LEGION-208"}; dryRun {
					if len(deleted) != 0 {
						t.Errorf("the dry run deleted the pods of %v, want none", deleted)
					}
				} else if !slices.Equal(deleted, want) {
					t.Errorf("the release deleted the pods of %v, want %v", deleted, want)
				}
			}
		})
	}
}

type projectSavePods struct {
	*releasePods
	probe      func(issue, pod string) (podUID, state string, err error)
	readCtx    func(ctx context.Context, issue, pod string) (podUID, state string, err error)
	unknownPod bool
}

func (p *projectSavePods) IssuePod(issue string) (string, bool) {
	if p.unknownPod {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pod := range p.sandboxes {
		if pod.Issue == issue {
			return pod.PodUID, true
		}
	}
	return "", true
}

func (p *projectSavePods) PodWorkspaceSaveStatus(ctx context.Context, issue, pod string) (string, string, error) {
	if p.readCtx != nil {
		return p.readCtx(ctx, issue, pod)
	}
	return p.probe(issue, pod)
}

func TestProjectReleaseWaitsForTheFinalWorkspaceSave(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"local", "stored", "superseded"} {
		t.Run(state+" then recorded", func(t *testing.T) {
			testProjectReleaseFinalWorkspaceSave(t, state, nil, 2, false)
		})
	}
	t.Run("unsupported", func(t *testing.T) {
		testProjectReleaseFinalWorkspaceSave(t, "", errors.New("launcher cannot report final saves"), 1, false)
	})
	t.Run("the pod changes after save confirmation", func(t *testing.T) {
		testProjectReleaseFinalWorkspaceSave(t, "stored", nil, 2, true)
	})
	t.Run("no identified pod", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pods := &projectSavePods{
				unknownPod: true,
				probe: func(issue, pod string) (string, string, error) {
					t.Fatalf("queried final save status for %s pod %q without a pod identity", issue, pod)
					return "", "", nil
				},
			}
			release := &projectReleaser{reread: time.Second}
			start := time.Now()
			reason := release.waitForWorkspaceSave(t.Context(), pods, "LEGION-208", "", start.Add(time.Second))
			if elapsed := time.Since(start); elapsed != 0 || reason != "" {
				t.Fatalf("release without an identified pod waited %s for a final save: %q", elapsed, reason)
			}
		})
	})
	t.Run("stored at the stop deadline", testProjectReleaseSaveStopDeadline)
	t.Run("a spent or nearly spent bound still reads the pod once, with the read's own bound", testProjectReleaseLateSaveRead)
	t.Run("a later read with no answer keeps the last state read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			reads := 0
			pods := &projectSavePods{
				releasePods: &releasePods{sandboxes: []runtime.ProjectSandbox{{Issue: "LEGION-208", PodUID: "uid-208"}}},
				readCtx: func(ctx context.Context, _, pod string) (string, string, error) {
					reads++
					if reads == 1 {
						return pod, shimwire.WorkspaceSaveLocal, nil
					}
					<-ctx.Done() // the launcher stops answering
					return pod, "", ctx.Err()
				},
			}
			release := &projectReleaser{reread: time.Second}
			start := time.Now()
			reason := release.waitForWorkspaceSave(t.Context(), pods, "LEGION-208", "uid-208", start.Add(1500*time.Millisecond))
			want := "the final workspace save was unconfirmed at the release bound: the final workspace save state last read was local"
			if elapsed := time.Since(start); reads != 2 || reason != want || elapsed != 1500*time.Millisecond {
				t.Fatalf("read %d times in %s and noted %q, want 2 reads in 1.5s noting %q", reads, elapsed, reason, want)
			}
		})
	})
	t.Run("cancellation stops a pending wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pods := &projectSavePods{
				releasePods: &releasePods{sandboxes: []runtime.ProjectSandbox{{Issue: "LEGION-208", PodUID: "uid-208"}}},
				probe: func(string, string) (string, string, error) {
					cancel()
					return "uid-208", "stored", nil
				},
			}
			release := &projectReleaser{reread: time.Hour}
			start := time.Now()
			reason := release.waitForWorkspaceSave(ctx, pods, "LEGION-208", "uid-208", start.Add(time.Hour))
			if elapsed := time.Since(start); elapsed != 0 || reason != "" {
				t.Fatalf("cancelled release waited %s for a pending save: %q", elapsed, reason)
			}
		})
	})
}

// testProjectReleaseLateSaveRead drives a release that reaches the save wait with its bound spent
// or nearly spent. The one read still runs, bounded by the read's own bound, and the release goes on
// right after it. Each case logs how long the wait ran after the release bound.
func testProjectReleaseLateSaveRead(t *testing.T) {
	// A launcher's read of vwsd answers after 300 ms, or ends with the read's context first.
	answers := func(state string) func(ctx context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			select {
			case <-time.After(300 * time.Millisecond):
				return state, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}
	for _, tc := range []struct {
		name     string
		bound    time.Duration // the release bound, from the wait's start
		answer   func(ctx context.Context) (string, error)
		wantNote string
		wantRun  time.Duration // how long the wait runs
	}{
		{name: "virtual pod, bound spent", bound: -time.Second, answer: answers("local"),
			wantNote: "the final workspace save was unconfirmed at the release bound: the final workspace save state last read was local",
			wantRun:  300 * time.Millisecond},
		{name: "virtual pod, bound nearly spent", bound: 10 * time.Millisecond, answer: answers("stored"),
			wantNote: "the final workspace save was unconfirmed at the release bound: the final workspace save state last read was stored",
			wantRun:  300 * time.Millisecond},
		{name: "pod with no virtual workspace, bound spent", bound: -time.Second,
			answer:  func(context.Context) (string, error) { return shimwire.WorkspaceSaveCheckout, nil },
			wantRun: 0},
		{name: "virtual pod whose launcher never answers, bound spent", bound: -time.Second,
			answer:  func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() },
			wantRun: runtime.PodWorkspaceSaveReadBound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reads := 0
				pods := &projectSavePods{
					releasePods: &releasePods{sandboxes: []runtime.ProjectSandbox{{Issue: "LEGION-208", PodUID: "uid-208"}}},
					readCtx: func(ctx context.Context, _, pod string) (string, string, error) {
						reads++
						state, err := tc.answer(ctx)
						return pod, state, err
					},
				}
				release := &projectReleaser{reread: time.Hour}
				start := time.Now()
				reason := release.waitForWorkspaceSave(t.Context(), pods, "LEGION-208", "uid-208", start.Add(tc.bound))
				elapsed := time.Since(start)
				t.Logf("the wait ran %s after the release bound", max(0, elapsed-max(0, tc.bound)))
				if reads != 1 || reason != tc.wantNote || elapsed != tc.wantRun {
					t.Fatalf("read %d times in %s and noted %q, want 1 read in %s noting %q", reads, elapsed, reason, tc.wantRun, tc.wantNote)
				}
			})
		})
	}
}

func testProjectReleaseFinalWorkspaceSave(t *testing.T, firstState string, firstErr error, wantProbes int, replace bool) {
	t.Helper()
	const issue, uid = "LEGION-208", "uid-208"
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: issue,
		Issue: issue, Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	pods := &releasePods{
		sandboxes: []runtime.ProjectSandbox{{Name: launcherReadPod, Kind: runtime.ProjectSandboxIssue,
			Issue: issue, Tree: issue, PodUID: uid, ConfiguredImage: true}},
		launcherAnswers: []launcherAnswer{{work: runtime.WorkspaceWork{Head: passedOverHead}}},
	}
	probes := 0
	probe := func(key, pod string) (string, string, error) {
		if key != issue || pod != uid {
			return "", "", errors.New("the release queried another pod")
		}
		pods.mu.Lock()
		defer pods.mu.Unlock()
		if len(pods.deleted) != 0 {
			t.Errorf("the project released %v before checking the final save", pods.deleted)
		}
		probes++
		if probes == 1 {
			return uid, firstState, firstErr
		}
		if replace {
			pods.sandboxes = []runtime.ProjectSandbox{{Issue: issue, PodUID: "replacement-pod"}}
		}
		return uid, "recorded", nil
	}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	result := runRelease(t, records, sup, pods, func(r *projectReleaser) {
		r.pods = &projectSavePods{releasePods: pods, probe: probe}
		r.reread = r.poll
	})
	line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, launcherReadPod)
	if replace {
		if line.Outcome != api.ReleaseLeft || probes != wantProbes || len(pods.deleted) != 0 {
			t.Fatalf("release outcome = %s, save probes = %d, deleted = %v, want the replacement pod left alone after %d probes",
				line.Outcome, probes, pods.deleted, wantProbes)
		}
		return
	}
	if line.Outcome != api.ReleaseDeletedClean || probes != wantProbes || !slices.Equal(pods.deleted, []string{issue}) {
		t.Fatalf("release outcome = %s, save probes = %d, deleted = %v, want clean deletion after %d probes",
			line.Outcome, probes, pods.deleted, wantProbes)
	}
}

func testProjectReleaseSaveStopDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const issue, uid = "LEGION-208", "uid-208"
		start := time.Now()
		bound := clocktest.New(start)
		release := &projectReleaser{
			boundClock: bound, settleOnBoundClock: true, stopTimeout: 3 * time.Second, reread: time.Hour,
		}
		run := &releaseRun{bound: start.Add(5 * time.Second)}
		pods := &projectSavePods{
			releasePods: &releasePods{sandboxes: []runtime.ProjectSandbox{{Issue: issue, PodUID: uid}}},
			probe:       func(string, string) (string, string, error) { return uid, "stored", nil },
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		waited := make(chan string, 1)
		go func() {
			waited <- release.waitForWorkspaceSave(ctx, pods, issue, uid, release.stopDeadline(run))
		}()
		synctest.Wait()

		stopAt := start.Add(8 * time.Second)
		bound.Set(stopAt.Add(-time.Nanosecond))
		synctest.Wait()
		select {
		case reason := <-waited:
			t.Fatalf("the final save wait ended before the stop deadline: %q", reason)
		default:
		}

		bound.Set(stopAt)
		synctest.Wait()
		select {
		case reason := <-waited:
			if !strings.Contains(reason, "at the release bound") || !strings.Contains(reason, "stored") {
				t.Fatalf("the final save wait ended with %q, want the release bound and stored state", reason)
			}
		default:
			t.Fatal("the final save wait did not end at the stop deadline")
		}
	})
}
