package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type gatedReleasePods struct {
	*releasePods
	open <-chan struct{}
}

func (p gatedReleasePods) ProjectSandboxesFromAPI(ctx context.Context) ([]runtime.ProjectSandbox, error) {
	select {
	case <-p.open:
		return p.releasePods.ProjectSandboxesFromAPI(ctx)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type pausedReleaseRig struct {
	t    *testing.T
	ctx  context.Context
	st   *store.Store
	sup  *supervisor
	pods *releasePods
	open chan struct{}
	mark *projectRelease
	r    *projectReleaser
}

func newPausedReleaseRig(t *testing.T) *pausedReleaseRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	rig := &pausedReleaseRig{t: t, ctx: ctx, st: outboxTreeStore(t, isolatedOutboxPool(t)), sup: sup,
		pods: &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
			Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}}, open: make(chan struct{})}
	rig.newProcess()
	return rig
}

func (rig *pausedReleaseRig) newProcess() {
	rig.mark = &projectRelease{}
	rig.r = testReleaser(rig.ctx, rig.mark, releasingStore{rig.st}, rig.sup, rig.pods)
	rig.r.pods = gatedReleasePods{releasePods: rig.pods, open: rig.open}
}

func (rig *pausedReleaseRig) pause(by store.PauseActor) store.Pause {
	rig.t.Helper()
	pause, _, err := rig.st.Pause(rig.ctx, store.PauseRequest{Project: "LEGION", By: by, Reason: "a provider outage", At: time.Now()})
	if err != nil {
		rig.t.Fatalf("pause: %v", err)
	}
	return pause
}

func (rig *pausedReleaseRig) resume() error {
	_, err := rig.st.Resume(rig.ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: time.Now()})
	return err
}

func (rig *pausedReleaseRig) finished() store.ProjectRelease {
	rig.t.Helper()
	var release store.ProjectRelease
	testwait.Eventually(rig.t, "the release's finish", func() bool {
		var found bool
		var err error
		release, found, err = rig.st.ReadProjectRelease(rig.ctx, "legion")
		return err == nil && found && !release.FinishedAt.IsZero() && !rig.mark.held()
	})
	return release
}

func (rig *pausedReleaseRig) deleted() []string {
	rig.pods.mu.Lock()
	defer rig.pods.mu.Unlock()
	return slices.Clone(rig.pods.deleted)
}

func (rig *pausedReleaseRig) releases() int {
	rig.t.Helper()
	var n int
	if err := rig.st.Pool().QueryRow(rig.ctx, `select count(*) from project_releases`).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func TestAProjectReleaseFromAStalePauseChangesNothing(t *testing.T) {
	t.Parallel()
	rig := newPausedReleaseRig(t)
	close(rig.open)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, err := rig.st.PutClaim(rig.ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	ended := rig.pause(store.PauseActor{Kind: store.PauseByOperator})
	if err := rig.resume(); err != nil {
		t.Fatal(err)
	}
	standing := rig.pause(store.PauseActor{Kind: store.PauseByOperator})

	for _, try := range []struct {
		name   string
		reads  projectReleaseStore
		dryRun bool
	}{
		{name: "the release's first read", reads: releasingStore{rig.st}},
		{name: "a dry run's read", reads: releasingStore{rig.st}, dryRun: true},
		{name: "the release's own transaction", reads: pausePreCheckSkipped{releasingStore{rig.st}}},
	} {
		rig.r.store = try.reads
		_, started, err := rig.r.StartFromPause(rig.ctx, ended.ID, time.Second, try.dryRun)
		var refused *store.PauseMismatchError
		if !errors.As(err, &refused) || started || refused.Asked != ended.ID || refused.Standing.ID != standing.ID {
			t.Fatalf("%s: a release from pause %d = started %t, %v; want it refused naming the open pause %d", try.name, ended.ID, started, err, standing.ID)
		}
		rig.pods.mu.Lock()
		touched := rig.pods.storeLists + rig.pods.lists + len(rig.pods.deleted) + len(rig.pods.removed) + len(rig.pods.released)
		rig.pods.mu.Unlock()
		c, found, err := rig.st.ReadClaim(rig.ctx, token)
		if rig.mark.held() || touched != 0 || rig.releases() != 0 || err != nil || !found || c.State != supervise.StateQueued || c.ProjectReleaseStopped {
			t.Fatalf("%s: the refused release set the mark %t, made %d acts of the runtime's pods and %d records, and left the claim %s (%t, %v); want nothing changed",
				try.name, rig.mark.held(), touched, rig.releases(), c.State, found, err)
		}
	}

	rig.r.store = releasingStore{rig.st}
	if _, started, err := rig.r.StartFromPause(rig.ctx, standing.ID, time.Second, false); err != nil || !started {
		t.Fatalf("a release from the open pause %d = started %t, %v; want it started", standing.ID, started, err)
	}
	rig.finished()
	if got := rig.deleted(); !slices.Equal(got, []string{"LEGION-208"}) {
		t.Fatalf("the release from the open pause deleted the pods of %v, want LEGION-208's", got)
	}
}

func TestAProjectReleaseRunsUnderAnyPauseWithoutItsID(t *testing.T) {
	t.Parallel()
	for name, by := range map[string]store.PauseActor{
		"the operator's":   {Kind: store.PauseByOperator},
		"the controller's": {Kind: store.PauseByController, Session: "ses-controller"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPausedReleaseRig(t)
			close(rig.open)
			pause := rig.pause(by)
			view, started, err := rig.r.Start(rig.ctx, time.Second, false)
			if err != nil || !started {
				t.Fatalf("a release under pause %d = started %t, %v; want it started", pause.ID, started, err)
			}
			release := rig.finished()
			again, started, err := rig.r.Start(rig.ctx, time.Second, false)
			if err != nil || started || again.ID != view.ID || again.ID != release.ID || again.FinishedAt == nil {
				t.Fatalf("the same request again = %+v, started %t, %v; want the finished release %d", again, started, err, view.ID)
			}
			open, paused, err := rig.st.OpenPause(rig.ctx, "LEGION")
			if err != nil || !paused || open.ID != pause.ID || !slices.Equal(rig.deleted(), []string{"LEGION-208"}) {
				t.Fatalf("after the release pause %+v is open (%t, %v) and the pods of %v are deleted, want pause %d and LEGION-208's", open, paused, err, rig.deleted(), pause.ID)
			}
		})
	}
}

func TestAReleaseRequestThatNamesAPauseIsAnsweredWithAReleaseThatFinishedUnderIt(t *testing.T) {
	t.Parallel()
	rig := newPausedReleaseRig(t)
	operator := store.PauseActor{Kind: store.PauseByOperator}
	first, started, err := rig.r.Start(rig.ctx, time.Second, false)
	if err != nil || !started {
		t.Fatalf("the release = started %t, %v; want it started", started, err)
	}
	pause := rig.pause(operator)
	answered := func(when string, finished bool) {
		t.Helper()
		view, started, err := rig.r.StartFromPause(rig.ctx, pause.ID, time.Second, false)
		if err != nil || started || view.ID != first.ID || (view.FinishedAt != nil) != finished {
			t.Fatalf("%s, the request that names pause %d = %+v, started %t, %v; want release %d, finished %t", when, pause.ID, view, started, err, first.ID, finished)
		}
		var mismatch *store.PauseMismatchError
		if _, started, err := rig.r.StartFromPause(rig.ctx, pause.ID+1, time.Second, false); !errors.As(err, &mismatch) || started || mismatch.Standing.ID != pause.ID {
			t.Fatalf("%s, a request that names another pause = started %t, %v; want it refused naming pause %d", when, started, err, pause.ID)
		}
	}
	answered("while the release runs", false)
	var releasing *store.ProjectReleasingError
	if err := rig.resume(); !errors.As(err, &releasing) || releasing.Release.ID != first.ID {
		t.Fatalf("a resume while the release runs = %v, want it refused naming release %d", err, first.ID)
	}
	close(rig.open)
	rig.finished()
	answered("once the release finished", true)

	if err := rig.resume(); err != nil {
		t.Fatalf("the resume once the release finished = %v", err)
	}
	later := rig.pause(operator)
	for _, dryRun := range []bool{true, false} {
		var ran *api.ProjectReleaseAlreadyRanError
		if _, started, err := rig.r.StartFromPause(rig.ctx, later.ID, time.Second, dryRun); !errors.As(err, &ran) || started || ran.Release != first.ID || ran.Pause != later.ID {
			t.Fatalf("a request (dry run %t) that names the later pause %d = started %t, %v; want it refused naming release %d, which finished before that pause", dryRun, later.ID, started, err, first.ID)
		}
	}
	if view, started, err := rig.r.Start(rig.ctx, time.Second, false); err != nil || started || view.ID != first.ID {
		t.Fatalf("a request that names no pause = %+v, started %t, %v; want release %d", view, started, err, first.ID)
	}
	if n := rig.releases(); n != 1 {
		t.Fatalf("the process recorded %d releases, want one", n)
	}

	rig.newProcess()
	next, started, err := rig.r.StartFromPause(rig.ctx, later.ID, time.Second, false)
	if err != nil || !started || next.ID == first.ID {
		t.Fatalf("the request to a new process = %+v, started %t, %v; want a new release", next, started, err)
	}
	if release := rig.finished(); release.ID != next.ID {
		t.Fatalf("release %d finished, want %d", release.ID, next.ID)
	}
}
