package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const projectReleaseReread = 5 * time.Second

const projectReleasePoll = 250 * time.Millisecond

const (
	projectReleaseRetry    = time.Second
	projectReleaseRetryMax = 10 * time.Second
)

const (
	projectReleaseTries     = 4
	projectReleaseListPause = 10 * time.Second
)

const (
	projectReleaseStartDivisor = 10
	projectReleaseStartFloor   = 2 * time.Second
)

func projectReleaseStartBound(bound time.Duration) time.Duration {
	return max(bound/projectReleaseStartDivisor, projectReleaseStartFloor)
}

const releaseUnknownKind = "its labels name no kind of Sandbox the release deletes"

const releaseNoMachine = "the daemon supervises no machine for it"

const reasonSeparator = "; "

const projectReleaseErrorInFull = "project release: an error in full; the result and the lines about it keep its start"

type projectReleaseStore interface {
	PauseRefusesProjectReleaseFrom(ctx context.Context, dispatchProject string, pause int64) error
	StartProjectRelease(ctx context.Context, dispatchProject string, now func() time.Time, bound time.Duration) (store.ProjectRelease, []store.ProjectReleaseClaim, error)
	StartProjectReleaseFromPause(ctx context.Context, dispatchProject string, pause int64, now func() time.Time, bound time.Duration) (store.ProjectRelease, []store.ProjectReleaseClaim, error)
	OpenPause(ctx context.Context, dispatchProject string) (store.Pause, bool, error)
	RecordProjectRelease(ctx context.Context, id int64, result json.RawMessage) error
	FinishProjectRelease(ctx context.Context, id int64, result json.RawMessage, at time.Time) error
	ReadProjectRelease(ctx context.Context, project string) (store.ProjectRelease, bool, error)
	ProjectReleaseStopSet(ctx context.Context, project string) ([]store.ProjectReleaseClaim, error)
	ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error)
	ClaimActivity(ctx context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error)
	EndPodHoldStreaks(ctx context.Context, project, issue string) error
	PodReplacements(ctx context.Context, project string) ([]store.PodReplacement, error)
	ForgetPodReplacement(ctx context.Context, project, issue, operation string) error
}

type releasingStore struct{ *store.Store }

type projectReleaser struct {
	ctx                context.Context
	project            string
	dispatchProject    string
	mark               *projectRelease
	store              projectReleaseStore
	machines           *supervisor
	pods               runtime.ProjectPods
	agentRuns          *taskwayRuns
	taskEnds           *taskEnds
	noWorkflow         bool
	taskWorkflow       *workflowRuntime
	bootLeaves         func(ctx context.Context, stop []store.ProjectReleaseClaim) (map[claim.Token]bool, error)
	defaultBound       time.Duration
	stopTimeout        time.Duration
	reread, poll       time.Duration
	retry, listPause   time.Duration
	now                func() time.Time
	boundClock         clock.Clock
	settleOnBoundClock bool
	atFinish           func(context.Context)
	atCarryOn          func()
	log                *slog.Logger

	mu  sync.Mutex
	run *releaseRun
}

func newProjectReleaser(s *supervision, st *store.Store, w *workflowRuntime) *projectReleaser {
	r := &projectReleaser{
		ctx: s.supervisor.ctx, project: s.plan.project, dispatchProject: s.cfg.Project, mark: s.plan.release, store: releasingStore{st}, machines: s.supervisor,
		agentRuns: s.plan.agentRuns, taskEnds: s.plan.taskEnds,
		noWorkflow:   w == nil,
		taskWorkflow: w,
		defaultBound: s.cfg.PodUpdateGrace, stopTimeout: s.cfg.WorkerStopTimeout,
		reread: projectReleaseReread, poll: projectReleasePoll, retry: projectReleaseRetry, listPause: projectReleaseListPause,
		now: time.Now, log: s.log,
	}
	timing := s.plan.releaseTiming
	if timing.boundClock != nil {
		r.boundClock = timing.boundClock
		r.now = r.boundClock.Now
		r.settleOnBoundClock = timing.settleOnBoundClock
	}
	r.atFinish, r.atCarryOn = timing.atFinish, timing.atCarryOn
	if reread := s.plan.releaseTiming.reread; reread > 0 {
		r.reread = reread
	}
	if timing.poll > 0 {
		r.poll, r.reread = timing.poll, timing.poll
	}
	if pods, ok := s.runtime.(runtime.ProjectPods); ok {
		r.pods = pods
	}
	if w != nil && w.outbox != nil {
		r.bootLeaves = w.outbox.bootLeaves
	}
	return r
}

type projectReleaseTiming struct {
	boundClock         clock.Clock
	deliveryNow        func(claim.Token) time.Time
	settleOnBoundClock bool
	reread             time.Duration
	poll               time.Duration
	// atFinish stands for an operator who stops the daemon the moment the release finishes: the
	// finish waits in it, and a daemon that stops meanwhile ends no hold.
	atFinish func(context.Context)
	// atCarryOn stands for a slow boot: a release that an earlier process started goes on only once it
	// returns, while the daemon already watches the cluster.
	atCarryOn func()
}

func (r *projectReleaser) wallBound(at time.Time) time.Time {
	if r.boundClock == nil {
		return at
	}
	return time.Now().Add(at.Sub(r.now()))
}

func (r *projectReleaser) boundTimer(at time.Time) clock.Timer {
	if r.boundClock == nil {
		return clock.Real().NewTimer(time.Until(at))
	}
	return r.boundClock.NewTimer(at.Sub(r.now()))
}

type releaseRun struct {
	id    int64
	bound time.Time
	stop  []store.ProjectReleaseClaim
	live  []supervise.Claim

	mu            sync.Mutex
	finishedUnder int64
	result        api.ProjectReleaseResult
	held          []claim.Token
	heldTasks     []heldTaskRelease
	heldRefused   *refusals
	detail        map[claim.Token]string
	cutStarts     map[claim.Token]string

	recording sync.Mutex
}

type releasePod struct {
	line    int
	sandbox runtime.ProjectSandbox
	stop    []store.ProjectReleaseClaim
}

func (r *projectReleaser) Start(ctx context.Context, bound time.Duration, dryRun bool) (api.ProjectReleaseResponse, bool, error) {
	return r.start(ctx, 0, bound, dryRun)
}

func (r *projectReleaser) StartFromPause(ctx context.Context, pause int64, bound time.Duration, dryRun bool) (api.ProjectReleaseResponse, bool, error) {
	return r.start(ctx, pause, bound, dryRun)
}

func (r *projectReleaser) start(ctx context.Context, pause int64, bound time.Duration, dryRun bool) (api.ProjectReleaseResponse, bool, error) {
	if err := r.cannotRelease(); err != nil {
		return api.ProjectReleaseResponse{}, false, err
	}
	if bound <= 0 {
		bound = r.defaultBound
	}
	r.mu.Lock()
	if pause != 0 {
		if err := r.store.PauseRefusesProjectReleaseFrom(ctx, r.dispatchProject, pause); err != nil {
			r.mu.Unlock()
			return api.ProjectReleaseResponse{}, false, err
		}
	}
	if run := r.run; run != nil {
		r.mu.Unlock()
		view, _, err := r.Read(ctx)
		if err == nil && pause != 0 && view.FinishedAt != nil && !run.finishedUnderPause(pause) {
			return api.ProjectReleaseResponse{}, false, &api.ProjectReleaseAlreadyRanError{Release: run.id, Pause: pause}
		}
		return view, false, err
	}
	if dryRun {
		r.mu.Unlock()
		view, err := r.dryRun(ctx, bound)
		return view, false, err
	}
	defer r.mu.Unlock()
	if !r.mark.mark() {
		return api.ProjectReleaseResponse{}, false, errors.New("the project release's mark is already held, with no release of this process recorded")
	}
	if err := r.mark.awaitSweep(ctx); err != nil {
		r.mark.unmark()
		return api.ProjectReleaseResponse{}, false, err
	}
	recording, cancel := context.WithTimeout(ctx, projectReleaseStartBound(bound))
	var (
		release store.ProjectRelease
		stop    []store.ProjectReleaseClaim
		err     error
	)
	if pause == 0 {
		release, stop, err = r.store.StartProjectRelease(recording, r.dispatchProject, r.now, bound)
	} else {
		release, stop, err = r.store.StartProjectReleaseFromPause(recording, r.dispatchProject, pause, r.now, bound)
	}
	cancel()
	if err != nil {
		r.mark.unmark()
		return api.ProjectReleaseResponse{}, false, err
	}
	run := &releaseRun{id: release.ID, bound: release.BoundAt, stop: stop, heldRefused: newRefusals()}
	r.mark.recorded(release.ID)
	r.run = run
	r.log.Info("project release: recorded; the daemon starts nothing of the project until the release finishes",
		"release", release.ID, "pause", pause, "bound", bound.String(), "boundAt", release.BoundAt.Format(time.RFC3339),
		"claims", len(stop))
	go r.release(run)
	view, err := api.ProjectReleaseResponseOf(release)
	return view, true, err
}

// carryOn goes on with a release that an earlier process started. atBoot holds the claims as the boot
// read them before it watched the cluster: started on another cluster, the daemon finds no Sandbox of a
// claim there and stores it as running nothing, while its pod can still run in the first one.
func (r *projectReleaser) carryOn(ctx context.Context, release store.ProjectRelease, atBoot []supervise.Claim) error {
	if r.atCarryOn != nil {
		r.atCarryOn()
	}
	view, err := api.ProjectReleaseResponseOf(release)
	if err != nil {
		return err
	}
	stop, err := r.store.ProjectReleaseStopSet(ctx, r.project)
	if err != nil {
		return err
	}
	run := &releaseRun{id: release.ID, bound: release.BoundAt, stop: stop, result: view.Result, heldRefused: newRefusals()}
	for _, c := range atBoot {
		if slices.Contains(supervise.LiveStates(), c.State) {
			run.live = append(run.live, c)
		}
	}
	for _, line := range view.Result.Claims {
		if slices.ContainsFunc(stop, func(c store.ProjectReleaseClaim) bool { return c.Token == line.Token }) {
			continue
		}
		c, found, err := r.store.ReadClaim(ctx, line.Token)
		if err != nil {
			return fmt.Errorf("read the claim %s, which project release %d stops: %w", line.Token, release.ID, err)
		}
		if found && !c.Over {
			run.stop = append(run.stop, store.ProjectReleaseClaim{Token: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role,
				Session: c.Session, State: c.State, Generation: c.Generation})
		}
	}
	r.mu.Lock()
	r.run = run
	r.mu.Unlock()
	r.log.Info("project release: goes on with the release an earlier process started; the daemon starts nothing of the project until it finishes",
		"release", release.ID, "boundAt", release.BoundAt.Format(time.RFC3339), "claims", len(stop), "sandboxes", len(view.Result.Sandboxes))
	if why := r.cannotRelease(); why != nil {
		go r.fail(pg.Worker(r.ctx, pg.ClassSupervise), run, "the daemon restarted during the release, and it cannot go on with it: "+why.Error())
		return nil
	}
	go r.release(run)
	return nil
}

func (r *projectReleaser) cannotRelease() error {
	switch {
	case r.pods == nil:
		return api.ErrProjectReleaseRunsNoPod
	case r.noWorkflow:
		return api.ErrProjectReleaseRunsNoWorkflow
	}
	return nil
}

func (r *projectReleaser) Read(ctx context.Context) (api.ProjectReleaseResponse, bool, error) {
	release, found, err := r.store.ReadProjectRelease(ctx, r.project)
	if err != nil || !found {
		return api.ProjectReleaseResponse{}, found, err
	}
	view, err := api.ProjectReleaseResponseOf(release)
	return view, true, err
}

func (r *projectReleaser) release(run *releaseRun) {
	ctx := pg.Worker(r.ctx, pg.ClassSupervise)
	sandboxes, err := r.list(ctx, run, r.pods.ProjectSandboxes, "project release: list the project's Sandboxes; trying the list once more")
	pods, others := r.inventory(run, sandboxes)
	if err != nil {
		r.fail(ctx, run, fmt.Sprintf("list the project's Sandboxes: %v", err))
		return
	}
	run.settleAbsent(sandboxes)
	r.record(ctx, run)

	var wg sync.WaitGroup
	r.takePods(ctx, run, pods, &wg)
	for issue, tokens := range podlessStops(run.stop, pods) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pending, err := r.stopClaims(pg.Worker(ctx, pg.ClassSupervise), run, issue, tokens, "the project release stops it; it has no pod of the project")
			switch {
			case err != nil:
				r.log.Warn("project release: could not release task custody", "release", run.id, "issue", issue, "error", err)
				pending = make(map[claim.Token]string, len(tokens))
				for _, token := range tokens {
					pending[token] = err.Error()
				}
			case len(pending) == 0:
				return
			default:
				r.log.Warn("project release: claims with no pod of the project were not stored stopped in time",
					"release", run.id, "timeout", r.stopTimeout.String(), "bound", run.bound.Format(time.RFC3339), "claims", pendingWords(pending))
				for token, why := range pending {
					pending[token] = r.stopWaitRanOut() + ": " + why
				}
			}
			run.mu.Lock()
			if run.detail == nil {
				run.detail = map[claim.Token]string{}
			}
			for token, why := range pending {
				run.detail[token] = why
			}
			run.mu.Unlock()
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	unlisted, err := r.takeUnlisted(ctx, run, sandboxes)
	if err != nil {
		r.fail(ctx, run, fmt.Sprintf("list the project's Sandboxes again: %v", err))
		return
	}
	if ctx.Err() != nil {
		return
	}
	r.takeOthers(ctx, run, slices.Concat(others, unlisted))
	r.finish(ctx, run)
}

func (r *projectReleaser) takePods(ctx context.Context, run *releaseRun, pods []*releasePod, wg *sync.WaitGroup) {
	for _, pod := range pods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.takePod(pg.Worker(ctx, pg.ClassSupervise), run, pod)
		}()
	}
}

func (r *projectReleaser) takeUnlisted(ctx context.Context, run *releaseRun, listed []runtime.ProjectSandbox) ([]int, error) {
	again, err := r.list(ctx, run, r.pods.ProjectSandboxesFromAPI,
		"project release: list the project's Sandboxes again from the API server; trying the list once more")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(listed))
	for _, s := range listed {
		seen[s.Name] = true
	}
	var unlisted []runtime.ProjectSandbox
	var names []string
	for _, s := range again {
		if !seen[s.Name] {
			unlisted = append(unlisted, s)
			names = append(names, s.Name)
		}
	}
	if len(unlisted) == 0 {
		return nil, nil
	}
	r.log.Warn("project release: the API server holds Sandboxes of the project its first list did not; it takes them",
		"release", run.id, "sandboxes", strings.Join(names, ", "))
	pods, others := r.listSandboxes(run, unlisted)
	r.record(ctx, run)
	var wg sync.WaitGroup
	r.takePods(ctx, run, pods, &wg)
	wg.Wait()
	return others, nil
}

func (r *projectReleaser) list(ctx context.Context, run *releaseRun, from func(context.Context) ([]runtime.ProjectSandbox, error),
	retrying string) ([]runtime.ProjectSandbox, error) {
	var sandboxes []runtime.ProjectSandbox
	err := r.tryBounded(ctx, r.listPause, retrying, func() error {
		var err error
		sandboxes, err = from(ctx)
		return err
	}, "release", run.id)
	if err != nil {
		return nil, err
	}
	return sandboxes, nil
}

func (r *projectReleaser) tryBounded(ctx context.Context, pause time.Duration, retrying string, try func() error, attrs ...any) error {
	for n := 1; ; n++ {
		err := try()
		if err == nil || ctx.Err() != nil {
			return err
		}
		if n == projectReleaseTries {
			return fmt.Errorf("after %d tries %s apart: %w", n, pause, err)
		}
		r.log.Warn(retrying, slices.Concat(attrs, []any{"try", n, "tries", projectReleaseTries, "retryIn", pause.String(), "error", err})...)
		if err := backoff.Sleep(ctx, pause); err != nil {
			return err
		}
	}
}

func (r *projectReleaser) takeOthers(ctx context.Context, run *releaseRun, others []int) {
	var controllers []claim.Token
	for _, c := range run.stop {
		if claim.IsController(c.Role, c.Issue, c.Tree) {
			controllers = append(controllers, c.Token)
		}
	}
	pending, _ := r.stopClaims(ctx, run, "", controllers, "the project release stops it to delete its pod")
	controller := claim.ControllerToken(r.project)
	for _, i := range others {
		run.mu.Lock()
		line := run.result.Sandboxes[i]
		run.mu.Unlock()
		var err error
		switch line.Kind {
		case runtime.ProjectSandboxController:
			if why, waiting := pending[controller]; waiting {
				err = fmt.Errorf("the controller's claim was %s: %s", r.stopWaitRanOut(), why)
			} else {
				err = r.pods.ReleaseProjectController(ctx, controller)
			}
		case runtime.ProjectSandboxCache, runtime.ProjectSandboxProbe:
			err = r.pods.DeleteProjectSandbox(ctx, line.Name)
		default:
			err = errors.New(releaseUnknownKind)
		}
		if err == nil {
			run.mu.Lock()
			run.result.Sandboxes[i].Outcome = api.ReleaseDeleted
			run.mu.Unlock()
			r.log.Info("project release: deleted a Sandbox", "release", run.id, "sandbox", line.Name, "kind", line.Kind)
			r.record(ctx, run)
			continue
		}
		reason := r.keepWhole(err.Error(), "release", run.id, "sandbox", line.Name, "kind", line.Kind)
		if line.Kind == runtime.ProjectSandboxController {
			if unended := r.hold(ctx, run, controllers, nil, "the project release leaves the controller's pod: "+reason); len(unended) > 0 {
				reason = strings.Join(append([]string{reason}, unended...), reasonSeparator)
			}
		}
		run.mu.Lock()
		at := &run.result.Sandboxes[i]
		at.Outcome, at.Reason = api.ReleaseLeft, reason
		run.mu.Unlock()
		r.log.Warn("project release: left a Sandbox", "release", run.id, "sandbox", line.Name, "kind", line.Kind, "reason", reason)
		r.record(ctx, run)
	}
}

func (r *projectReleaser) finish(ctx context.Context, run *releaseRun) {
	run.mu.Lock()
	held := slices.Clone(run.held)
	run.mu.Unlock()
	within := 2 * r.stopTimeout
	pending := r.awaitSettled(ctx, held, heldSettled, r.settlementClock().Now().Add(within), run.heldRefused)
	if ctx.Err() != nil {
		return
	}
	if len(pending) > 0 {
		for token, why := range pending {
			pending[token] = fmt.Sprintf("not stored stopped by %s within %s: %s", supervise.AskedByDaemon, within, why)
		}
		r.log.Warn("project release: claims it stopped in a left pod were not stored stopped in time",
			"release", run.id, "claims", pendingWords(pending))
	}
	r.settleHeldTaskReleases(ctx, run, pending)
	r.writeClaims(ctx, run, pending)
	run.recording.Lock()
	r.mark.finish()
	result := run.snapshot()
	run.recording.Unlock()
	r.writeFinish(ctx, run, result, r.now().UTC())
}

func (r *projectReleaser) writeFinish(ctx context.Context, run *releaseRun, result json.RawMessage, at time.Time) {
	open, paused, err := r.store.OpenPause(ctx, r.dispatchProject)
	switch {
	case err != nil:
		r.log.Warn("project release: read the pause it finishes under; a repeated request that names that pause is refused", "release", run.id, "error", err)
	case paused:
		run.mu.Lock()
		run.finishedUnder = open.ID
		run.mu.Unlock()
	}
	wait := r.retry
	for {
		err := r.store.FinishProjectRelease(ctx, run.id, result, at)
		switch {
		case err == nil:
			r.log.Info("project release: finished", "release", run.id)
			r.completed(ctx, run.id)
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, store.ErrNoUnfinishedProjectRelease):
			r.log.Warn("project release: record the release finished; the store already holds its finish, from a write whose answer was lost",
				"release", run.id, "error", err)
			r.completed(ctx, run.id)
			return
		}
		r.log.Error("project release: record the release finished; writing it again", "release", run.id, "retryIn", wait.String(), "error", err)
		if backoff.Sleep(ctx, wait) != nil {
			return
		}
		wait = min(2*wait, projectReleaseRetryMax)
	}
}

// completed ends the pause of release id once its finish is stored, and lets the starts it held
// go without waiting for a boot.
func (r *projectReleaser) completed(ctx context.Context, id int64) {
	if r.atFinish != nil {
		if r.atFinish(ctx); ctx.Err() != nil {
			return
		}
	}
	if !r.mark.complete(id) {
		return
	}
	r.log.Info("project release: its hold ended; the starts it held go now, or at the resume of a paused project", "release", id)
	if r.taskWorkflow != nil {
		r.taskWorkflow.releaseEnded(ctx, true)
	}
}

func (r *projectReleaser) fail(ctx context.Context, run *releaseRun, why string) {
	kept := r.keepWhole(why, "release", run.id)
	r.log.Error("project release: stopped short of its acts", "release", run.id, "reason", kept)
	run.mu.Lock()
	run.result.Failure = kept
	run.mu.Unlock()
	r.finish(ctx, run)
}

func (r *projectReleaser) keepWhole(text string, args ...any) string {
	storetext.LogWhole(r.log, projectReleaseErrorInFull, text, args...)
	return storetext.FarSideError(text)
}

func (r *projectReleaser) record(ctx context.Context, run *releaseRun) {
	run.recording.Lock()
	defer run.recording.Unlock()
	if r.mark.finished() {
		return
	}
	if err := r.store.RecordProjectRelease(ctx, run.id, run.snapshot()); err != nil && ctx.Err() == nil {
		r.log.Error("project release: record its result", "release", run.id, "error", err)
	}
}

func (run *releaseRun) finishedUnderPause(pause int64) bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	return run.finishedUnder == pause
}

func (run *releaseRun) snapshot() json.RawMessage {
	run.mu.Lock()
	defer run.mu.Unlock()
	encoded, err := json.Marshal(run.result.Listed())
	if err != nil {
		panic(fmt.Sprintf("encode the project release's result: %v", err))
	}
	return encoded
}
