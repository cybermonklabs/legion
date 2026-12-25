package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	wakeTickInterval      = time.Minute
	listenerReadyWindow   = 15 * time.Minute
	parkedWakeBound       = 5 * time.Minute
	deliveryWakeInRelease = 30 * time.Second
)

func (w *workflowRuntime) clockNow() time.Time {
	if w.now == nil {
		return time.Now()
	}
	return w.now()
}

func (w *workflowRuntime) listenerLive(ctx context.Context) bool {
	if w.idleStore == nil {
		return false
	}
	now := w.clockNow()
	live, at, found, err := w.idleStore.ListenerLive(ctx, w.projectID, now, listenerReadyWindow)
	switch {
	case err != nil:
		w.log.Warn("idle release: could not read the listener's liveness report; releasing nothing", "error", err)
	case !found:
		w.log.Info("idle release: the Envoy listener has not once reported itself ready to this daemon; releasing nothing")
	case !live:
		w.log.Warn("idle release: the Envoy listener's newest report is too old to release a pod on; a released pod would not be woken by a role or agent message",
			"reported", at.Format(time.RFC3339), "age", now.Sub(at).Truncate(time.Second).String(), "window", listenerReadyWindow.String())
	}
	return live
}

func (w *workflowRuntime) tickWakes(ctx context.Context) {
	if w.idlePeriod <= 0 || w.idleStore == nil {
		return
	}
	interval := w.idleTick
	if interval <= 0 {
		interval = wakeTickInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	first := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.wakeTick(ctx, w.clockNow().UTC(), first)
			first = false
		}
	}
}

func (w *workflowRuntime) wakeTick(ctx context.Context, now time.Time, first bool) {
	if first {
		w.armMissedOwnerBackstops(ctx, now)
	}
	w.wakePass(ctx, now)
}

func (w *workflowRuntime) armMissedOwnerBackstops(ctx context.Context, now time.Time) {
	owners, err := w.idleStore.ReleasedOwnersWithNoBackstop(ctx, w.projectID)
	if err != nil {
		w.log.Warn("wake: could not read the released owners of an acceptance with no backstop; none is armed now", "error", err)
		return
	}
	for _, owner := range owners {
		issue := owner.Issue
		if err := w.idleStore.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: w.projectID, Issue: issue, Claim: owner.Token, Role: claim.RoleArchitect,
			ArmedAt: now, DueAt: now}); err != nil {
			w.log.Warn("wake: could not arm the backstop of a released owner of an acceptance", "issue", issue, "error", err)
			continue
		}
		w.log.Info("wake: the boot arms the backstop of a released owner of an acceptance that a release before armed none for",
			"issue", issue, "role", claim.RoleArchitect, "due", now.Format(time.RFC3339))
	}
}

func (w *workflowRuntime) wakePass(ctx context.Context, now time.Time) {
	if w.releaseMark.held() {
		return
	}
	w.fireDueBackstops(ctx, now)
	w.warnStuckResumes(ctx, now)
}

func (w *workflowRuntime) fireDueBackstops(ctx context.Context, now time.Time) {
	due, err := w.idleStore.DuePodBackstops(ctx, w.projectID, now)
	if err != nil {
		w.log.Warn("wake: could not read the backstops that came due", "error", err)
		return
	}
	if len(due) == 0 {
		return
	}
	issues := make([]string, 0, len(due))
	for i := range due {
		issues = append(issues, due[i].Issue)
	}
	slices.Sort(issues)
	waiting, err := w.idleStore.IssuesReleasedForWait(ctx, slices.Compact(issues))
	if err != nil {
		w.log.Warn("wake: could not read the issues waiting on another issue; every due backstop is applied", "error", err)
	}
	for _, backstop := range due {
		if ctx.Err() != nil {
			return
		}
		if waiting[backstop.Issue] && !workflow.PastBound(backstop.ArmedAt, workflow.WaitSilenceBound, now) {
			continue
		}
		if handled, err := w.fireTaskBackstop(ctx, backstop); handled || err != nil {
			if err != nil {
				w.log.Warn("wake: could not hand a released task's backstop to Dispatch", "issue", backstop.Issue, "claim", backstop.Claim, "error", err)
			}
			continue
		}
		fact := intake.PodBackstopDue{ID: backstop.ID, Issue: backstop.Issue, Claim: backstop.Claim, Role: backstop.Role}
		id := fmt.Sprintf("pod-backstop:%d", backstop.ID)
		if _, err := intake.ApplyFact(ctx, w.pool, "wake", id, fact, w.handlers...); err != nil {
			w.log.Warn("wake: could not fire a released pod's backstop", "issue", backstop.Issue, "role", backstop.Role, "error", err)
		}
	}
}

func (w *workflowRuntime) warnStuckResumes(ctx context.Context, now time.Time) {
	stuck, err := w.idleStore.StuckPodResumes(ctx, w.projectID, now.Add(-workflow.StrandedReleaseWake))
	if err != nil {
		w.log.Warn("wake: could not read the resumes with no first turn", "error", err)
		return
	}
	for _, resume := range stuck {
		if ctx.Err() != nil {
			return
		}
		w.log.Warn("wake: a released pod's resume has had no first turn since its wake",
			"issue", resume.Issue, "role", resume.Role, "kind", resume.Kind,
			"waiting", w.stuckResumeStep(ctx, resume), "wake", resume.At.UTC().Format(time.RFC3339),
			"clock", resume.ClockAt.UTC().Format(time.RFC3339), "after", now.Sub(resume.ClockAt).Truncate(time.Second).String())
		if err := w.idleStore.MarkPodResumeStuck(ctx, resume.ID); err != nil {
			w.log.Warn("wake: could not mark a resume stuck", "issue", resume.Issue, "role", resume.Role, "error", err)
		}
	}
}

func (w *workflowRuntime) stuckResumeStep(ctx context.Context, resume store.PodResume) string {
	ready, err := w.idleStore.PodResumeReadyAt(ctx, resume.ID)
	if err != nil {
		w.log.Warn("wake: could not read a stuck resume's pod-ready stamp", "issue", resume.Issue, "error", err)
	}
	if ready.IsZero() {
		return "the replacement pod to be ready"
	}
	return "the woken role's first turn"
}

func (w *workflowRuntime) podResume(c supervise.Claim, state supervise.ClaimState) {
	if w.idleStore == nil || c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	mark, what := w.idleStore.MarkPodResumeReady, "ready"
	switch state {
	case supervise.StateReady:
	case supervise.StateWorking:
		mark, what = w.idleStore.MarkPodResumeFirstTurn, "first turn"
	default:
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		w.stampPodResume(ctx, c.Issue, c.Role, c.Token, mark, what)
		if state == supervise.StateReady {
			w.endPodHoldAtReady(ctx, c)
		}
	}()
}

func (w *workflowRuntime) fireTaskBackstop(ctx context.Context, backstop store.PodWakeBackstop) (bool, error) {
	switch backstop.Role {
	case claim.RoleArchitect, claim.RoleMerger, claim.RoleRetro:
		return false, nil
	}
	launches, err := w.idleStore.TaskClaimLaunches(ctx, backstop.Claim)
	if err != nil {
		return false, err
	}
	launches = slices.DeleteFunc(launches, func(launch store.SavedTaskLaunch) bool { return launch.Issue != backstop.Issue })
	if len(launches) == 0 {
		return false, nil
	}
	held, found, err := w.idleStore.ReadClaim(ctx, backstop.Claim)
	if err != nil || !found {
		return true, err
	}
	if held.ServingCheck().Look != 0 || held.ServingRetro() != 0 {
		return false, nil
	}
	if held.Project != backstop.Project || held.Issue != backstop.Issue || held.Role != backstop.Role || held.Generation == 0 {
		return true, nil
	}
	if held.LastReady.After(backstop.ArmedAt) {
		return true, w.settleTaskBackstop(ctx, backstop)
	}
	if !held.Released() || held.Session == "" {
		return true, nil
	}
	var matched *store.SavedTaskLaunch
	var unresolved bool
	for i := range launches {
		launch := &launches[i]
		if launch.ProcessGeneration == 0 || launch.Session == "" || launch.ProcessGeneration > held.Generation {
			unresolved = true
			continue
		}
		if launch.ProcessGeneration != held.Generation || launch.Session != held.Session {
			continue
		}
		if matched != nil {
			return true, fmt.Errorf("released claim %s has more than one bound task", held.Token)
		}
		matched = launch
	}
	if matched == nil {
		// Unbound launches may still acquire custody, and a newer launch can race the claim read.
		if unresolved {
			return true, nil
		}
		return true, w.settleTaskBackstop(ctx, backstop)
	}
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok || w.taskIssues == nil {
		return true, fmt.Errorf("no current task authority for the released claim %s", held.Token)
	}
	eligible, err := client.TaskLaunchEligible(ctx, matched.TaskLaunch, held.Session, matched.TaskLaunchProof)
	if taskCustodyRefusal(err) {
		// Dispatch also refuses a current launch whose work is temporarily blocked.
		return true, nil
	}
	if err != nil || !eligible {
		return true, err
	}
	if err := w.readAffectedTaskIssue(ctx, matched.Issue); err != nil {
		return true, err
	}
	return true, w.settleTaskBackstop(ctx, backstop)
}

func (w *workflowRuntime) settleTaskBackstop(ctx context.Context, backstop store.PodWakeBackstop) error {
	pods, err := w.idleStore.PodRecordsOf(backstop.Project)
	if err != nil {
		return err
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := pods.FirePodBackstop(ctx, tx, backstop.ID)
		return err
	})
}

func (w *workflowRuntime) endPodHoldAtReady(ctx context.Context, c supervise.Claim) {
	ended, err := w.idleStore.EndLivePausePodHold(ctx, w.projectID, c.Issue, store.PausePodHoldReady, w.clockNow().UTC())
	switch {
	case err != nil:
		w.log.Warn("pause: could not end a pod's hold at a role's ready; the next ready of a role of the pod ends it",
			"claim", c.Token, "issue", c.Issue, "error", err)
	case ended:
		w.log.Info("pause: a pod's hold ended; a role of the pod is ready", "claim", c.Token, "issue", c.Issue)
	}
}

func (w *workflowRuntime) stampPodResume(ctx context.Context, issue string, role claim.Role, token claim.Token,
	mark func(context.Context, int64, time.Time) error, what string) {
	id, _, found, err := w.idleStore.OpenPodResume(ctx, w.projectID, issue, token)
	if err != nil {
		w.log.Warn("wake: could not read the open resume of a role", "issue", issue, "role", role, "error", err)
		return
	}
	if !found {
		return
	}
	if err := mark(ctx, id, w.clockNow().UTC()); err != nil {
		w.log.Warn("wake: could not stamp a resume", "issue", issue, "role", role, "observation", what, "error", err)
	}
}

func (r *outbox) armBackstops(ctx context.Context, issue record.Issue) error {
	if err := r.trees.CancelPodBackstopsOf(ctx, r.project, issue.Key, ""); err != nil {
		return err
	}
	if r.backstop <= 0 {
		return nil
	}
	if issue.Phase == phase.Accepting {
		return r.armOwnerBackstop(ctx, issue)
	}
	if !slices.ContainsFunc(issue.Running, issue.TakesWork) {
		return nil
	}
	released, err := r.trees.ReleasedClaimsIn(ctx, r.project, issue.Key)
	if err != nil {
		return err
	}
	for _, c := range released {
		if err := r.armBackstop(ctx, issue, c); err != nil {
			return err
		}
	}
	return nil
}

func (r *outbox) armBackstop(ctx context.Context, issue record.Issue, c supervise.Claim) error {
	var facts pods.IdleClaim
	var verdict backstopVerdict
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		whole, err := store.ClaimTx(ctx, tx, c.Token)
		if err != nil {
			return err
		}
		facts, verdict, err = getsBackstop(ctx, r.records, tx, issue, whole)
		return err
	}); err != nil {
		return fmt.Errorf("read whether %s's %s gets a backstop before arming one: %w", issue.Key, c.Role, err)
	}
	switch verdict {
	case backstopNotStepsWorker:
		r.log.Info("wake: the release of an issue's pod arms no backstop: the claim does not work the step", "issue", issue.Key, "role", c.Role, "claim", c.Token)
		return nil
	case backstopNotOwed:
		r.log.Info("wake: the release of an issue's pod arms no backstop for an open step's role, which owes that step nothing and holds no task of its run and phase, of its row's entry, of an earlier one or of no entry, that no turn has confirmed",
			"issue", issue.Key, "role", c.Role, "claim", c.Token, "serving", facts.ServingGeneration, "generation", issue.Generation,
			"completed", facts.RowCompleted, "merged", facts.MergedInMerging, "entry", facts.ServingEntry, "row_entry", facts.RowEntry)
		return nil
	}
	return r.armReleasedBackstop(ctx, issue.Key, c.Token, c.Role,
		"wake: the release of an issue's pod arms no backstop: a wake is already bringing its open step's role back",
		"wake: the release of an issue's pod arms the backstop of an open step's worker")
}

func (r *outbox) armOwnerBackstop(ctx context.Context, issue record.Issue) error {
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return nil
	}
	released, err := r.trees.ReleasedClaimsIn(ctx, r.project, issue.Key)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(released, func(c supervise.Claim) bool { return c.Token == owner }) {
		return nil
	}
	return r.armReleasedBackstop(ctx, issue.Key, owner, claim.RoleArchitect,
		"wake: the release of an issue's pod arms no backstop: a wake is already bringing the owner of its acceptance back",
		"wake: the release of an issue's pod arms the backstop of the owner of its acceptance")
}

func (r *outbox) armReleasedBackstop(ctx context.Context, issue string, token claim.Token, role claim.Role, resumedLine, armedLine string) error {
	if _, _, open, err := r.trees.OpenPodResume(ctx, r.project, issue, token); err != nil || open {
		if open {
			r.log.Info(resumedLine, "issue", issue, "role", role)
		}
		return err
	}
	armed := r.now().UTC()
	due := armed.Add(r.backstop)
	r.log.Info(armedLine, "issue", issue, "role", role, "due", due.Format(time.RFC3339))
	return r.trees.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: r.project, Issue: issue, Claim: token, Role: role, ArmedAt: armed, DueAt: due})
}

type backstopVerdict uint8

const (
	backstopArmed backstopVerdict = iota
	backstopNotStepsWorker
	backstopNotOwed
)

func getsBackstop(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue,
	c supervise.Claim) (pods.IdleClaim, backstopVerdict, error) {
	generation := issue.Generation
	run, at, works, err := openStepRun(ctx, records, tx, issue.Key, generation, c.Token)
	if err != nil || !works {
		return pods.IdleClaim{}, backstopNotStepsWorker, err
	}
	facts := []pods.IdleClaim{{Token: c.Token, Role: run.Role,
		WorkTask: run.Ref.Task().String(), WorkRole: run.Role, WorkPhase: at}}
	facts[0].ReadServing(c, generation, at)
	if err := record.FillIdleClaimsAt(ctx, records, tx, issue.Key, generation, at, facts); err != nil {
		return pods.IdleClaim{}, backstopNotOwed, err
	}
	f := facts[0]
	owes := record.PhaseOwed(f.ServingGeneration, generation, f.ServingEntry, f.RowEntry, f.RowCompleted, f.MergedInMerging)
	if !f.WaitStanding && (owes || holdsUndeliveredEntryTask(c, f, at, generation) || holdsUndeliveredNewsTask(c, at, generation)) {
		return f, backstopArmed, nil
	}
	return f, backstopNotOwed, nil
}

func openStepRun(ctx context.Context, records record.Store, tx pgx.Tx, issue string, generation uint64,
	token claim.Token) (run record.Run, at phase.Phase, works bool, err error) {
	run, found, err := records.RunOfClaim(ctx, tx, issue, generation, token)
	if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Generation() != generation {
		return record.Run{}, "", false, err
	}
	at, known := run.Phase()
	if !known {
		return record.Run{}, "", false, nil
	}
	stands, err := records.StepStands(ctx, tx, issue, generation, token, at, "")
	if err != nil || !stands {
		return record.Run{}, "", false, err
	}
	return run, at, true, nil
}

func holdsUndeliveredEntryTask(c supervise.Claim, f pods.IdleClaim, at phase.Phase, generation uint64) bool {
	p := c.Pending
	behind := record.EntriesDiffer(f.ServingEntry, f.RowEntry) && f.ServingEntry < f.RowEntry
	earlierRun := f.ServingGeneration != 0 && f.ServingGeneration < generation
	return p != nil && p.StillWorked(generation, at, c.State) && (behind || earlierRun) &&
		record.PhaseOwed(generation, generation, f.RowEntry, f.RowEntry, f.RowCompleted, f.MergedInMerging)
}

func holdsUndeliveredNewsTask(c supervise.Claim, at phase.Phase, generation uint64) bool {
	p := c.Pending
	return supervise.HoldsTaskOf(p, generation, at) && p.NewsOnly && p.ConfirmedAt.IsZero()
}

func (r *outbox) getsBackstop(ctx context.Context, tx pgx.Tx, at phase.Phase, generation uint64, c supervise.Claim) (bool, error) {
	issue, err := r.records.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	if issue.Generation != generation {
		return false, nil
	}
	_, verdict, err := getsBackstop(ctx, r.records, tx, *issue, c)
	return verdict == backstopArmed, err
}

func (r *outbox) takeOverRelease(ctx context.Context, issue string, token claim.Token) {
	if r.trees == nil {
		return
	}
	if err := r.trees.CancelPodBackstopsOf(ctx, r.project, issue, token); err != nil {
		r.log.Warn("wake: could not forget the wakes of a pod another path took over", "issue", issue, "claim", token, "error", err)
	}
}

func (r *outbox) forgetIdleRelease(ctx context.Context, issue string) {
	r.takeOverRelease(ctx, issue, "")
	if r.trees == nil {
		return
	}
	if err := r.trees.ForgetIdleDecline(ctx, r.project, issue); err != nil {
		r.log.Warn("wake: could not forget the declined idle release of a finished issue", "issue", issue, "error", err)
	}
	if err := r.trees.DeleteIssuePodDisks(ctx, issue); err != nil {
		r.log.Warn("wake: could not delete the record of the disks of the pods of a finished issue", "issue", issue, "error", err)
	}
}
