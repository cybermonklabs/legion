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
	"github.com/sjawhar/legion/daemon/internal/record"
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
	StartProjectRelease(ctx context.Context, dispatchProject string, now func() time.Time, bound time.Duration) (store.ProjectRelease, []store.ProjectReleaseClaim, error)
	RecordProjectRelease(ctx context.Context, id int64, result json.RawMessage) error
	FinishProjectRelease(ctx context.Context, id int64, result json.RawMessage, at time.Time) error
	ReadProjectRelease(ctx context.Context, project string) (store.ProjectRelease, bool, error)
	ProjectReleaseStopSet(ctx context.Context, project string) ([]store.ProjectReleaseClaim, error)
	ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error)
	ClaimActivity(ctx context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error)
	PodReplacements(ctx context.Context, project string) ([]store.PodReplacement, error)
	ForgetPodReplacement(ctx context.Context, project, issue, operation string) error
}

type projectReleaser struct {
	ctx                context.Context
	project            string
	dispatchProject    string
	mark               *projectRelease
	store              projectReleaseStore
	machines           *supervisor
	pods               runtime.ProjectPods
	noWorkflow         bool
	bootLeaves         func(ctx context.Context, stop []store.ProjectReleaseClaim) (map[claim.Token]bool, error)
	defaultBound       time.Duration
	stopTimeout        time.Duration
	reread, poll       time.Duration
	retry, listPause   time.Duration
	now                func() time.Time
	boundClock         clock.Clock
	settleOnBoundClock bool
	log                *slog.Logger
	notifyCompletion   func()

	mu  sync.Mutex
	run *releaseRun
}

func newProjectReleaser(s *supervision, st *store.Store, w *workflowRuntime) *projectReleaser {
	r := &projectReleaser{
		ctx: s.supervisor.ctx, project: s.plan.project, dispatchProject: s.cfg.Project, mark: s.plan.release, store: st, machines: s.supervisor,
		noWorkflow:   w == nil,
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
		r.notifyCompletion = func() { w.wakeOutbox(r.dispatchProject, record.OutboxKindReleaseCompleted) }
	}
	return r
}

type projectReleaseTiming struct {
	boundClock         clock.Clock
	deliveryNow        func(claim.Token) time.Time
	settleOnBoundClock bool
	reread             time.Duration
	poll               time.Duration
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

	mu          sync.Mutex
	result      api.ProjectReleaseResult
	held        []claim.Token
	heldRefused *refusals
	detail      map[claim.Token]string
	left        []string
	leftAll     bool

	recording sync.Mutex
}

type releasePod struct {
	line    int
	sandbox runtime.ProjectSandbox
	stop    []store.ProjectReleaseClaim
}

func (r *projectReleaser) Start(ctx context.Context, bound time.Duration, dryRun bool) (api.ProjectReleaseResponse, bool, error) {
	if r.pods == nil {
		return api.ProjectReleaseResponse{}, false, api.ErrProjectReleaseRunsNoPod
	}
	if r.noWorkflow {
		return api.ProjectReleaseResponse{}, false, api.ErrProjectReleaseRunsNoWorkflow
	}
	if bound <= 0 {
		bound = r.defaultBound
	}
	r.mu.Lock()
	if r.run != nil && r.mark.held() {
		r.mu.Unlock()
		view, _, err := r.Read(ctx)
		return view, false, err
	}
	if dryRun {
		held := r.mark.held()
		r.mu.Unlock()
		if held {
			view, found, err := r.Read(ctx)
			if err != nil || found && view.FinishedAt == nil && view.EndedAt == nil {
				return view, false, err
			}
		}
		view, err := r.dryRun(ctx, bound)
		return view, false, err
	}
	defer r.mu.Unlock()
	r.mark.publishMu.Lock()
	defer r.mark.publishMu.Unlock()
	newMark := r.mark.mark()
	if newMark {
		r.run = nil
		if err := r.mark.awaitSweep(ctx); err != nil {
			r.mark.unmark()
			return api.ProjectReleaseResponse{}, false, err
		}
	}
	recording, cancel := context.WithTimeout(ctx, projectReleaseStartBound(bound))
	left, leftAll, err := r.leftBefore(recording)
	if err != nil {
		cancel()
		if newMark {
			r.mark.unmark()
		}
		return api.ProjectReleaseResponse{}, false, err
	}
	release, stop, err := r.store.StartProjectRelease(recording, r.dispatchProject, r.now, bound)
	cancel()
	var active *store.ProjectReleasingError
	switch {
	case errors.As(err, &active):
		view, err := r.continueRelease(ctx, active.Release)
		return view, false, err
	case err != nil:
		if newMark && !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
			r.mark.unmark()
		}
		return api.ProjectReleaseResponse{}, false, err
	}
	run := &releaseRun{id: release.ID, bound: release.BoundAt, stop: stop, heldRefused: newRefusals(), left: left, leftAll: leftAll}
	r.run = run
	r.log.Info("project release: active; starts of this project are held",
		"release", release.ID, "bound", bound.String(), "boundAt", release.BoundAt.Format(time.RFC3339),
		"claims", len(stop))
	go r.release(run)
	view, err := api.ProjectReleaseResponseOf(release)
	return view, true, err
}

func (r *projectReleaser) continueRelease(ctx context.Context, release store.ProjectRelease) (api.ProjectReleaseResponse, error) {
	view, err := api.ProjectReleaseResponseOf(release)
	if err != nil {
		return api.ProjectReleaseResponse{}, err
	}
	stop, err := r.store.ProjectReleaseStopSet(ctx, r.project)
	if err != nil {
		return api.ProjectReleaseResponse{}, err
	}
	left, err := releaseLeftOver(release)
	if err != nil {
		r.log.Error("project release: the continued release's stored result does not decode, so it keeps none of the acts it left a Sandbox over",
			"release", release.ID, "error", err)
		left = releaseLeft{}
	}
	r.run = &releaseRun{id: release.ID, bound: release.BoundAt, stop: stop, result: view.Result, heldRefused: newRefusals(), left: left.ops, leftAll: left.all}
	go r.release(r.run)
	return view, nil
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
	r.record(ctx, run)

	var wg sync.WaitGroup
	r.takePods(ctx, run, pods, &wg)
	if podless := podlessStops(run.stop, pods); len(podless) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pending := r.stopClaims(pg.Worker(ctx, pg.ClassSupervise), run, podless, "the project release stops it; it has no pod of the project")
			if len(pending) == 0 {
				return
			}
			r.log.Warn("project release: claims with no pod of the project were not stored stopped in time",
				"release", run.id, "timeout", r.stopTimeout.String(), "bound", run.bound.Format(time.RFC3339), "claims", pendingWords(pending))
			run.mu.Lock()
			if run.detail == nil {
				run.detail = map[claim.Token]string{}
			}
			for token, why := range pending {
				run.detail[token] = r.stopWaitRanOut() + ": " + why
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
		seen[s.Name] = true
	}
	r.recordAbsentSandboxes(run, seen)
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
	pending := r.stopClaims(ctx, run, controllers, "the project release stops it to delete its pod")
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
	r.writeClaims(ctx, run, pending)
	run.recording.Lock()
	r.mark.finish()
	result := run.snapshot()
	run.recording.Unlock()
	r.writeFinish(ctx, run, result, r.now().UTC())
}

func (r *projectReleaser) writeFinish(ctx context.Context, run *releaseRun, result json.RawMessage, at time.Time) {
	wait := r.retry
	for {
		err := r.store.FinishProjectRelease(ctx, run.id, result, at)
		switch {
		case err == nil:
			r.log.Info("project release: completed", "release", run.id)
			if r.notifyCompletion != nil {
				r.notifyCompletion()
			}
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, store.ErrNoUnfinishedProjectRelease):
			r.log.Error("project release: record the release finished; the store holds no unfinished release of its id, so the finish is not written again",
				"release", run.id, "error", err)
			return
		}
		r.log.Error("project release: record the release finished; writing it again", "release", run.id, "retryIn", wait.String(), "error", err)
		if backoff.Sleep(ctx, wait) != nil {
			return
		}
		wait = min(2*wait, projectReleaseRetryMax)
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

type storedReleaseResult struct {
	api.ProjectReleaseResult
	LeftOver    []string `json:"leftOver,omitempty"`
	LeftOverAll bool     `json:"leftOverAll,omitempty"`
}

func (run *releaseRun) leftOver(operations []string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	for _, op := range operations {
		if !slices.Contains(run.left, op) {
			run.left = append(run.left, op)
		}
	}
}

func (run *releaseRun) leftOverAll() {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.leftAll = true
}

func (run *releaseRun) snapshot() json.RawMessage {
	run.mu.Lock()
	defer run.mu.Unlock()
	encoded, err := json.Marshal(storedReleaseResult{ProjectReleaseResult: run.result.Listed(), LeftOver: slices.Clone(run.left), LeftOverAll: run.leftAll})
	if err != nil {
		panic(fmt.Sprintf("encode the project release's result: %v", err))
	}
	return encoded
}

type releaseLeft struct {
	ops []string
	all bool
}

func releaseLeftOver(release store.ProjectRelease) (releaseLeft, error) {
	if len(release.Result) == 0 {
		return releaseLeft{}, nil
	}
	var rec storedReleaseResult
	if err := json.Unmarshal(release.Result, &rec); err != nil {
		return releaseLeft{}, err
	}
	return releaseLeft{ops: rec.LeftOver, all: rec.LeftOverAll}, nil
}

func (r *projectReleaser) leftBefore(ctx context.Context) ([]string, bool, error) {
	newest, found, err := r.store.ReadProjectRelease(ctx, r.project)
	if err != nil {
		return nil, false, fmt.Errorf("read the acts the newest project release left a Sandbox over, which this release keeps: %w", err)
	}
	if !found {
		return nil, false, nil
	}
	left, err := releaseLeftOver(newest)
	if err != nil {
		r.log.Error("project release: the newest release's stored result does not decode, so this release keeps none of the acts it left a Sandbox over",
			"release", newest.ID, "error", err)
		return nil, false, nil
	}
	standing, err := r.store.PodReplacements(ctx, r.project)
	if err != nil {
		r.log.Warn("project release: read the records of acts to drop the settled ones from the acts the newest release left a Sandbox over; this release keeps all of them",
			"release", newest.ID, "error", err)
		return left.ops, left.all, nil
	}
	var kept []string
	for _, recorded := range standing {
		if left.all || slices.Contains(left.ops, recorded.Operation) {
			kept = append(kept, recorded.Operation)
		}
	}
	return kept, false, nil
}
