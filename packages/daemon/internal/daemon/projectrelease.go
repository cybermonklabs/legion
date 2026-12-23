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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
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

const releaseAskUnwritten = "the ask to its running roles could not be written"

const releaseAskAtBound = "the ask to its running roles was written only at the bound, which left them no time to answer"

const releaseAskUnreached = "the ask reached no session of its running roles by the bound"

const releaseNoRoleAtLastRead = "no role process other than the reviewer's ran at the last read"

const releaseLauncherRead = "no role process other than the reviewer's ran in it, so its launcher read its workspace (workspace-work), not the issue's unpushed work as a role's shim reads it"

const releaseLauncherUnread = "no role process other than the reviewer's ran in it, and its launcher did not read its workspace (workspace-work): "

const releaseNoMachine = "the daemon supervises no machine for it"

const reasonSeparator = "; "

const projectReleaseErrorInFull = "project release: an error in full; the result and the lines about it keep its start"

type projectReleaseStore interface {
	PauseRefusesProjectRelease(ctx context.Context, dispatchProject string) error
	StartProjectRelease(ctx context.Context, dispatchProject string, now func() time.Time, bound time.Duration) (store.ProjectRelease, []store.TakenOverIdleRelease, []store.ProjectReleaseClaim, error)
	RecordProjectRelease(ctx context.Context, id int64, result json.RawMessage) error
	FinishProjectRelease(ctx context.Context, id int64, result json.RawMessage, at time.Time) error
	ReadProjectRelease(ctx context.Context, project string) (store.ProjectRelease, bool, error)
	ProjectReleaseStopSet(ctx context.Context, project string) ([]store.ProjectReleaseClaim, error)
	ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error)
	IssueClaims(ctx context.Context, project, issue string) ([]record.IssueClaim, error)
	ClaimActivity(ctx context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error)
	ClaimHolds(ctx context.Context, project string, token claim.Token) ([]supervise.Hold, error)
	PullRequestMerged(ctx context.Context, issue string) (bool, error)
	MergedHeads(ctx context.Context, project, issue string) ([]string, error)
	EndPodHoldStreaks(ctx context.Context, project, issue string) error
	PodReplacements(ctx context.Context, project string) ([]store.PodReplacement, error)
	ForgetPodReplacement(ctx context.Context, project, issue, operation string) error
}

type releasingStore struct{ *store.Store }

func (s releasingStore) PullRequestMerged(ctx context.Context, issue string) (bool, error) {
	return store.ReadOnly(ctx, s.Pool(), "read the merge pull request of "+issue, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		pr, err := record.NewStore().MergePullRequestRow(ctx, tx, issue)
		return pr != nil && pr.State == record.PullRequestMerged, err
	})
}

func (s releasingStore) IssueClaims(ctx context.Context, project, issue string) ([]record.IssueClaim, error) {
	return store.ReadOnly(ctx, s.Pool(), "read the claims of "+issue, func(ctx context.Context, tx pgx.Tx) ([]record.IssueClaim, error) {
		return record.NewStore().IssueClaims(ctx, tx, project, issue)
	})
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
	enqueue            func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error)
	armBackstops       func(ctx context.Context, issue string) error
	bootLeaves         func(ctx context.Context, stop []store.ProjectReleaseClaim) (map[claim.Token]bool, error)
	defaultBound       time.Duration
	stopTimeout        time.Duration
	reread, poll       time.Duration
	retry, listPause   time.Duration
	now                func() time.Time
	boundClock         clock.Clock
	settleOnBoundClock bool
	log                *slog.Logger

	mu  sync.Mutex
	run *releaseRun
}

func newProjectReleaser(s *supervision, st *store.Store, w *workflowRuntime) *projectReleaser {
	r := &projectReleaser{
		ctx: s.supervisor.ctx, project: s.plan.project, dispatchProject: s.cfg.Project, mark: s.plan.release, store: releasingStore{st}, machines: s.supervisor,
		noWorkflow:   w == nil,
		enqueue:      s.plan.enqueue,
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
		runner := w.outbox
		r.bootLeaves = runner.bootLeaves
		r.armBackstops = func(ctx context.Context, key string) error {
			issue, err := runner.issue(ctx, key)
			if err != nil {
				return err
			}
			return runner.armBackstops(ctx, issue)
		}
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
	asked       map[claim.Token]releaseAsk
	held        []claim.Token
	heldRefused *refusals
	detail      map[claim.Token]string

	recording sync.Mutex
}

type releaseAsk struct {
	line    int
	nudge   chan struct{}
	reached bool
}

type podClass int

const (
	releaseReads podClass = iota
	releaseByLauncher
	releaseLeaves
)

type releasePod struct {
	line    int
	sandbox runtime.ProjectSandbox
	stop    []store.ProjectReleaseClaim
	class   podClass
	why     string
	nudge   chan struct{}
}

type releaseRead struct {
	read     bool
	launcher bool
	work     runtime.UnpushedWork
	refusal  string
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
	if r.run != nil {
		r.mu.Unlock()
		view, _, err := r.Read(ctx)
		return view, false, err
	}
	if err := r.store.PauseRefusesProjectRelease(ctx, r.dispatchProject); err != nil {
		r.mu.Unlock()
		return api.ProjectReleaseResponse{}, false, err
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
	release, takenOver, stop, err := r.store.StartProjectRelease(recording, r.dispatchProject, r.now, bound)
	cancel()
	if err != nil {
		r.mark.unmark()
		return api.ProjectReleaseResponse{}, false, err
	}
	run := &releaseRun{id: release.ID, bound: release.BoundAt, stop: stop, asked: map[claim.Token]releaseAsk{},
		heldRefused: newRefusals()}
	var clockNow func() time.Time
	if r.boundClock != nil {
		clockNow = r.now
	}
	r.mark.recorded(releaseAskHook{id: release.ID, bound: run.bound, clockNow: clockNow,
		reached: func(token claim.Token) { run.reach(token, r.now()) }})
	r.run = run
	r.log.Info("project release: recorded; the daemon starts nothing of the project until its next boot",
		"release", release.ID, "bound", bound.String(), "boundAt", release.BoundAt.Format(time.RFC3339),
		"claims", len(stop), "takenOver", len(takenOver))
	go r.release(run, takenOver)
	view, err := api.ProjectReleaseResponseOf(release)
	return view, true, err
}

func (r *projectReleaser) armTakenOver(ctx context.Context, run *releaseRun, takenOver []store.TakenOverIdleRelease) {
	for _, idle := range takenOver {
		if len(idle.Suspended) == 0 {
			continue
		}
		if r.armBackstops == nil {
			r.log.Info("project release: took over an idle release that had stopped claims; no workflow arms its backstop",
				"release", run.id, "issue", idle.Issue, "roles", idle.Suspended)
			continue
		}
		err := r.tryBounded(ctx, r.retry, "project release: arm the backstop of an idle release it took over; arming it again",
			func() error { return r.armBackstops(ctx, idle.Issue) }, "release", run.id, "issue", idle.Issue)
		if err != nil {
			r.log.Error("project release: arm the backstop of an idle release it took over", "release", run.id, "issue", idle.Issue, "error", err)
		}
	}
}

func (r *projectReleaser) Read(ctx context.Context) (api.ProjectReleaseResponse, bool, error) {
	release, found, err := r.store.ReadProjectRelease(ctx, r.project)
	if err != nil || !found {
		return api.ProjectReleaseResponse{}, found, err
	}
	view, err := api.ProjectReleaseResponseOf(release)
	return view, true, err
}

func (r *projectReleaser) current() *releaseRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run == nil || r.mark.finished() {
		return nil
	}
	return r.run
}

// AskRound is api.ProjectRelease's round of the running release's asks: the mark's
// (projectRelease.askRound), so the route hands an answer to the release exactly while the outbox
// publishes the asks of that round without the claim-round read, and neither once it finished.
func (r *projectReleaser) AskRound() string {
	return r.mark.askRound()
}

// Answer is api.ProjectRelease's record of an asked role's answer. The claim is read from its
// machine's published view, which waits on no decision in flight, and held to the session and the
// generation the answer names, as the machine holds every agent request (fenceRequest). The answer
// is recorded on the release, never on the claim's round, and wakes its pod's wait at once. An
// answer that comes once its pod's bound has passed is accepted and not recorded: the line keeps
// the bound, which is what decided the pod. A role the bound took off its pod's line, since the
// ask reached no session of it by then and it had not answered (passBound), is one the release did
// not ask, and its answer is refused as any such claim's is.
//
// Every answer the release takes, a late one included, first invalidates on the claim the phase
// assignment its turn could hold (supervise.Machine.ReleaseAnswered), as an update round's answer
// does: the ask told the role to end its turn and start no new work, so that turn's result
// certifies no completion, and the boot's level resume gives the role its phase's task again. A
// claim write that fails is the answer's error, and nothing is recorded on the release, so the
// role answers again.
func (r *projectReleaser) Answer(ctx context.Context, token claim.Token, session string, generation uint64, head string) error {
	run := r.current()
	if run == nil {
		return &supervise.RefusedError{Request: "ready_for_update", Reason: "no project release runs now"}
	}
	m, ok := r.machines.Machine(token)
	if !ok {
		return &supervise.RefusedError{Request: "ready_for_update", Reason: "the daemon supervises no such claim"}
	}
	held := m.View()
	if generation != held.Generation {
		return fmt.Errorf("ready_for_update for %s at generation %d, the claim is at %d: %w", token, generation, held.Generation, claim.StaleGeneration)
	}
	if held.Session != "" && session != held.Session {
		return fmt.Errorf("ready_for_update for %s as session %q, the claim resumes %q: %w", token, session, held.Session, claim.SameAgentRefusal)
	}
	if _, ok := run.askOf(token); !ok {
		return &supervise.RefusedError{State: held.State, Request: "ready_for_update",
			Reason: "the project release " + projectReleaseRound(run.id) + " did not ask this claim; it holds no answer from it"}
	}
	if err := m.ReleaseAnswered(ctx, projectReleaseRound(run.id)); err != nil {
		return fmt.Errorf("record on %s that the release's ask ended its turn's assignment: %w", token, err)
	}
	run.mu.Lock()
	ask, ok := run.askOfLocked(token)
	if !ok {
		run.mu.Unlock()
		return &supervise.RefusedError{State: held.State, Request: "ready_for_update",
			Reason: "the project release " + projectReleaseRound(run.id) + " did not ask this claim; it holds no answer from it"}
	}
	if ask.Bound {
		run.mu.Unlock()
		r.log.Info("project release: an asked role answered after its pod's bound; the release keeps the bound",
			"release", run.id, "claim", token, "head", head)
		return nil
	}
	if ask.AnsweredAt == nil {
		at := r.now().UTC()
		ask.AnsweredAt = &at
	}
	nudgeOf := run.asked[token].nudge
	run.mu.Unlock()
	r.log.Info("project release: an asked role answered", "release", run.id, "claim", token, "head", head)
	r.record(ctx, run)
	nudge(nudgeOf)
	return nil
}

func (run *releaseRun) askOf(token claim.Token) (api.ReleasedAsk, bool) {
	run.mu.Lock()
	defer run.mu.Unlock()
	ask, ok := run.askOfLocked(token)
	if !ok {
		return api.ReleasedAsk{}, false
	}
	return *ask, true
}

func (run *releaseRun) askOfLocked(token claim.Token) (*api.ReleasedAsk, bool) {
	asked, ok := run.asked[token]
	if !ok {
		return nil, false
	}
	line := run.result.Sandboxes[asked.line].Asked
	entry := slices.IndexFunc(line, func(ask api.ReleasedAsk) bool { return ask.Token == token })
	if entry < 0 {
		return nil, false
	}
	return &line[entry], true
}

func (r *projectReleaser) release(run *releaseRun, takenOver []store.TakenOverIdleRelease) {
	ctx := pg.Worker(r.ctx, pg.ClassSupervise)
	r.armTakenOver(ctx, run, takenOver)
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
			r.log.Warn("project release: claims with no pod of the project were not stored suspended in time",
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
	pending := r.awaitSettled(ctx, held, true, r.settlementClock().Now().Add(within), run.heldRefused)
	if ctx.Err() != nil {
		return
	}
	if len(pending) > 0 {
		for token, why := range pending {
			pending[token] = fmt.Sprintf("not stored suspended by %s within %s: %s", supervise.SuspendedByOperator, within, why)
		}
		r.log.Warn("project release: claims it held for an operator in a left pod were not stored suspended in time",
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
			r.log.Info("project release: finished; the daemon's next boot starts each claim it stopped", "release", run.id)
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

func (run *releaseRun) snapshot() json.RawMessage {
	run.mu.Lock()
	defer run.mu.Unlock()
	encoded, err := json.Marshal(run.result.Listed())
	if err != nil {
		panic(fmt.Sprintf("encode the project release's result: %v", err))
	}
	return encoded
}
