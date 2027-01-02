package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type fakeProjectRelease struct {
	mu      sync.Mutex
	noPod   bool
	noFlow  bool
	refused error
	pauses  []int64
	started *ProjectReleaseResponse
	starts  []time.Duration
	dryRuns int
}

var fakeReleaseStarted = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)

func (f *fakeProjectRelease) Start(_ context.Context, bound time.Duration, dryRun bool) (ProjectReleaseResponse, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noPod {
		return ProjectReleaseResponse{}, false, ErrProjectReleaseRunsNoPod
	}
	if f.noFlow {
		return ProjectReleaseResponse{}, false, ErrProjectReleaseRunsNoWorkflow
	}
	if f.refused != nil {
		return ProjectReleaseResponse{}, false, f.refused
	}
	if f.started != nil {
		return *f.started, false, nil
	}
	if bound == 0 {
		bound = 30 * time.Minute
	}
	if dryRun {
		f.dryRuns++
		finished := fakeReleaseStarted
		return ProjectReleaseResponse{DryRun: true, StartedAt: fakeReleaseStarted, BoundAt: fakeReleaseStarted.Add(bound),
			Bound: bound.String(), FinishedAt: &finished, Result: ProjectReleaseResult{}.Listed()}, false, nil
	}
	f.starts = append(f.starts, bound)
	f.started = &ProjectReleaseResponse{ID: 7, StartedAt: fakeReleaseStarted, BoundAt: fakeReleaseStarted.Add(bound),
		Bound: bound.String(), Result: ProjectReleaseResult{}.Listed()}
	return *f.started, true, nil
}

func (f *fakeProjectRelease) StartFromPause(ctx context.Context, pause int64, bound time.Duration, dryRun bool) (ProjectReleaseResponse, bool, error) {
	f.mu.Lock()
	f.pauses = append(f.pauses, pause)
	f.mu.Unlock()
	return f.Start(ctx, bound, dryRun)
}

func (f *fakeProjectRelease) Read(context.Context) (ProjectReleaseResponse, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.started == nil {
		return ProjectReleaseResponse{}, false, nil
	}
	return *f.started, true, nil
}

func (f *fakeProjectRelease) progress(change func(*ProjectReleaseResponse)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.started)
}

func projectReleaseRouteHarness(t *testing.T, release *fakeProjectRelease) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		ProjectRelease: release,
	}).Handler
	return h
}

func TestProjectReleaseRouteStartsOneReleaseAndAnswersItThereafter(t *testing.T) {
	t.Parallel()
	release := &fakeProjectRelease{}
	h := projectReleaseRouteHarness(t, release)

	t.Run("a GET before any release is 404", func(t *testing.T) {
		wantRefusal(t, h.operator(http.MethodGet, ProjectReleaseRoute, nil), http.StatusNotFound,
			"no project release of this project was recorded")
	})

	t.Run("the first POST starts the release with its bound and answers 202", func(t *testing.T) {
		recorder := h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{Bound: "45m"})
		if recorder.Code != http.StatusAccepted {
			t.Fatalf("the first POST = %d, want 202; body %s", recorder.Code, recorder.Body)
		}
		var view ProjectReleaseResponse
		decodeInto(t, recorder, &view)
		if view.ID != 7 || view.Bound != "45m0s" || view.FinishedAt != nil {
			t.Fatalf("the first POST answered %+v, want release 7 started with a 45m bound, unfinished", view)
		}
		if len(release.starts) != 1 || release.starts[0] != 45*time.Minute {
			t.Fatalf("the release was started %v, want once with 45m", release.starts)
		}
	})

	t.Run("a second POST answers the release that runs 200 and starts nothing", func(t *testing.T) {
		recorder := h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{Bound: "5m"})
		if recorder.Code != http.StatusOK {
			t.Fatalf("the second POST = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		var view ProjectReleaseResponse
		decodeInto(t, recorder, &view)
		if view.ID != 7 || view.Bound != "45m0s" || len(release.starts) != 1 {
			t.Fatalf("the second POST answered %+v after %d starts, want release 7 as it was and no second start", view, len(release.starts))
		}
	})

	t.Run("a dry run once a release ran answers that release", func(t *testing.T) {
		recorder := h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{DryRun: true})
		if recorder.Code != http.StatusOK {
			t.Fatalf("the dry run = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		var view ProjectReleaseResponse
		decodeInto(t, recorder, &view)
		if view.ID != 7 || view.DryRun || release.dryRuns != 0 || len(release.starts) != 1 {
			t.Fatalf("the dry run answered %+v, after %d dry runs and %d starts; want release 7 and nothing run", view, release.dryRuns, len(release.starts))
		}
	})

	t.Run("GET answers the release's progress and then its result", func(t *testing.T) {
		release.progress(func(view *ProjectReleaseResponse) {
			view.Result.Sandboxes = []ReleasedSandbox{{Name: "legion-legion-legion-208", Kind: "issue", Issue: "LEGION-208", Outcome: ReleaseWaiting}}
		})
		var running ProjectReleaseResponse
		recorder := h.operator(http.MethodGet, ProjectReleaseRoute, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		decodeInto(t, recorder, &running)
		if running.FinishedAt != nil || len(running.Result.Sandboxes) != 1 || running.Result.Sandboxes[0].Outcome != ReleaseWaiting {
			t.Fatalf("GET while the release runs answered %+v, want its one waiting line and no finish", running)
		}
		finished := fakeReleaseStarted.Add(10 * time.Minute)
		release.progress(func(view *ProjectReleaseResponse) {
			view.FinishedAt = &finished
			view.Result.Sandboxes[0].Outcome = ReleaseDeletedClean
			view.Result.Claims = []ReleasedClaim{{Token: "legion-legion-legion-208-architect", Issue: "LEGION-208", Role: claim.RoleArchitect,
				Session: "ses_architect", Ended: "project_release", BootStarts: true}}
		})
		var done ProjectReleaseResponse
		recorder = h.operator(http.MethodGet, ProjectReleaseRoute, nil)
		decodeInto(t, recorder, &done)
		if done.FinishedAt == nil || done.Result.Sandboxes[0].Outcome != ReleaseDeletedClean || len(done.Result.Claims) != 1 {
			t.Fatalf("GET after the release finished answered %+v, want its result", done)
		}
	})
}

func TestProjectReleaseRouteAnswersADryRunWithItsReport(t *testing.T) {
	t.Parallel()
	release := &fakeProjectRelease{}
	h := projectReleaseRouteHarness(t, release)
	recorder := h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{DryRun: true, Bound: "10m"})
	if recorder.Code != http.StatusOK {
		t.Fatalf("the dry run = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var view ProjectReleaseResponse
	decodeInto(t, recorder, &view)
	if !view.DryRun || view.ID != 0 || view.Bound != "10m0s" || release.dryRuns != 1 || len(release.starts) != 0 {
		t.Fatalf("the dry run answered %+v after %d dry runs and %d starts, want a dry run's report and no release", view, release.dryRuns, len(release.starts))
	}
	wantRefusal(t, h.operator(http.MethodGet, ProjectReleaseRoute, nil), http.StatusNotFound, "no project release of this project was recorded")
}

func TestProjectReleaseRouteRefusesOnTheTmuxRuntime(t *testing.T) {
	t.Parallel()
	h := projectReleaseRouteHarness(t, &fakeProjectRelease{noPod: true})
	for _, body := range []ProjectReleaseRequest{{}, {DryRun: true}} {
		recorder := h.operator(http.MethodPost, ProjectReleaseRoute, body)
		if recorder.Code != http.StatusConflict {
			t.Fatalf("POST %+v on tmux = %d, want 409; body %s", body, recorder.Code, recorder.Body)
		}
		var failure Failure
		decodeInto(t, recorder, &failure)
		if failure.Code != projectReleaseNoPod || failure.Error != ProjectReleaseRunsNoPod {
			t.Fatalf("POST %+v on tmux answered %+v, want %s and %q", body, failure, projectReleaseNoPod, ProjectReleaseRunsNoPod)
		}
	}
}

func TestProjectReleaseRouteRefusesADaemonThatRunsNoWorkflow(t *testing.T) {
	t.Parallel()
	h := projectReleaseRouteHarness(t, &fakeProjectRelease{noFlow: true})
	for _, body := range []ProjectReleaseRequest{{}, {DryRun: true}} {
		recorder := h.operator(http.MethodPost, ProjectReleaseRoute, body)
		if recorder.Code != http.StatusConflict {
			t.Fatalf("POST %+v with no workflow = %d, want 409; body %s", body, recorder.Code, recorder.Body)
		}
		var failure Failure
		decodeInto(t, recorder, &failure)
		if failure.Code != projectReleaseNoWorkflow || failure.Error != ProjectReleaseRunsNoWorkflow {
			t.Fatalf("POST %+v with no workflow answered %+v, want %s and %q", body, failure, projectReleaseNoWorkflow, ProjectReleaseRunsNoWorkflow)
		}
	}
}

func TestProjectReleaseRouteChecksAPauseOnlyWhereTheRequestNamesOne(t *testing.T) {
	t.Parallel()
	release := &fakeProjectRelease{}
	h := projectReleaseRouteHarness(t, release)
	for _, body := range []ProjectReleaseRequest{{DryRun: true}, {DryRun: true, Pause: new(int64(7))}, {Pause: new(int64(7))}, {}} {
		before := len(release.pauses)
		recorder := h.operator(http.MethodPost, ProjectReleaseRoute, body)
		if recorder.Code/100 != 2 {
			t.Fatalf("POST %+v = %d, want it taken; body %s", body, recorder.Code, recorder.Body)
		}
		if named := release.pauses[before:]; body.Pause == nil && len(named) != 0 || body.Pause != nil && !slices.Equal(named, []int64{7}) {
			t.Fatalf("POST %+v had the release check the pauses %v, want the one it names or none", body, named)
		}
	}
	if len(release.starts) != 1 || release.dryRuns != 2 {
		t.Fatalf("the requests started %d releases and %d dry runs, want 1 and 2", len(release.starts), release.dryRuns)
	}
}

func TestProjectReleaseRouteRefusesAPauseThatIsNotTheOperatorsOpenOne(t *testing.T) {
	t.Parallel()
	operators := store.Pause{ID: 7, Project: "LEGION", Since: fakeReleaseStarted, By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "an outage"}
	for _, tc := range []struct {
		name     string
		asked    int64
		standing store.Pause
		why      string
	}{
		{"another pause is open", 6, operators, "the project's open pause is another (pause 7"},
		{"the controller made it", controllerPause(false).ID, controllerPause(false), "the controller made it (pause 7"},
		{"no pause is open", 7, store.Pause{}, "the project is not paused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			release := &fakeProjectRelease{refused: fmt.Errorf("start the project release of legion: %w",
				&store.PauseMismatchError{Project: "legion", Asked: tc.asked, Standing: tc.standing})}
			h := projectReleaseRouteHarness(t, release)
			for _, dryRun := range []bool{true, false} {
				recorder := h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{DryRun: dryRun, Pause: &tc.asked})
				if recorder.Code != http.StatusConflict {
					t.Fatalf("POST (dry run %t) = %d, want 409; body %s", dryRun, recorder.Code, recorder.Body)
				}
				var refused PauseFailure
				decodeInto(t, recorder, &refused)
				if refused.Code != "PROJECT_PAUSE_MISMATCH" || (refused.Pause != nil) != (tc.standing.ID != 0) ||
					refused.Pause != nil && refused.Pause.ID != tc.standing.ID {
					t.Fatalf("POST (dry run %t) answered %+v, want PROJECT_PAUSE_MISMATCH naming the open pause %d", dryRun, refused, tc.standing.ID)
				}
				for _, want := range []string{fmt.Sprintf("project release from pause %d refused: ", tc.asked), tc.why, "nothing was recorded, stopped or deleted"} {
					if !strings.Contains(refused.Error, want) {
						t.Fatalf("POST (dry run %t) answered the sentence %q, which does not say %q", dryRun, refused.Error, want)
					}
				}
			}
			if len(release.starts) != 0 || release.dryRuns != 0 {
				t.Fatalf("a refused release started %d releases and %d dry runs, want none", len(release.starts), release.dryRuns)
			}
		})
	}
}

func TestProjectReleaseRouteSaysAnEarlierReleaseDidNotFinishUnderThePause(t *testing.T) {
	t.Parallel()
	h := projectReleaseRouteHarness(t, &fakeProjectRelease{refused: &ProjectReleaseAlreadyRanError{Release: 3, Pause: 7}})
	recorder := h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{Pause: new(int64(7))})
	if recorder.Code != http.StatusConflict {
		t.Fatalf("POST = %d, want 409; body %s", recorder.Code, recorder.Body)
	}
	var refused Failure
	decodeInto(t, recorder, &refused)
	if refused.Code != "PROJECT_RELEASE_ALREADY_RAN" || !strings.Contains(refused.Error, "already ran project release 3, which did not finish under pause 7") ||
		!strings.Contains(refused.Error, "restart the daemon") {
		t.Fatalf("POST answered %+v, want PROJECT_RELEASE_ALREADY_RAN naming release 3, pause 7 and the restart", refused)
	}
}

func TestProjectReleaseRouteRefusesAPauseThatIsNoPositiveID(t *testing.T) {
	t.Parallel()
	release := &fakeProjectRelease{}
	h := projectReleaseRouteHarness(t, release)
	for _, id := range []int64{0, -3} {
		wantRefusal(t, h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{Pause: &id}), http.StatusBadRequest,
			fmt.Sprintf("pause %d is no pause's id, which is a positive number", id))
	}
	if len(release.starts) != 0 || len(release.pauses) != 0 {
		t.Fatalf("a refused id started %d releases and had the pauses %v checked, want none", len(release.starts), release.pauses)
	}
}

func TestProjectReleaseRouteRefusesABoundThatIsNoPositiveDuration(t *testing.T) {
	t.Parallel()
	release := &fakeProjectRelease{}
	h := projectReleaseRouteHarness(t, release)
	for _, bound := range []string{"soon", "0s", "-5m"} {
		t.Run(bound, func(t *testing.T) {
			wantRefusal(t, h.operator(http.MethodPost, ProjectReleaseRoute, ProjectReleaseRequest{Bound: bound}), http.StatusBadRequest,
				fmt.Sprintf("bound %q is no positive Go duration, such as 30m", bound))
		})
	}
	if len(release.starts) != 0 || release.dryRuns != 0 {
		t.Fatalf("a refused bound started %d releases and %d dry runs, want none", len(release.starts), release.dryRuns)
	}
}
