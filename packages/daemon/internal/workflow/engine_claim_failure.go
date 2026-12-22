package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// phaseHeldLine is the line the engine writes once its fact commits at each escalation of a hold
// (retryOrEscalate), naming the issue, its tree, the phase it was held from, the role and the
// reason. The other three moves into held write lines of their own: the stop of a task `workflow: a
// task is stopped` (stopTask), a parent's hold before its retro `workflow: a parent is held before
// its retro` (holdBeforeRetro), and the move of a task that leaves the issue held for another task's
// hold `workflow: phase changed` (arrive), which names the phase the issue stands in beside the
// task's (issuePhase).
const phaseHeldLine = "workflow: a phase is held"

// claimFailed sends a phase worker's failure to the workflow core without holding the task.
// The architect receives the worker-died notice. Only an escalation reaches the controller.
// The failure is of the task whose step the failed claim runs (scopeOfRole: for a plan of several
// tasks the task whose step the claim's agent runs). The tree's architect failing holds nothing,
// since a phase is its
// worker's; it is told as a worker-died of the architect, lingering or not, and while the root is
// not done the controller hears it from a row of its own, because every notice of the tree that no
// child's own architect takes reaches that architect and nobody inside the tree is left to act on
// its own. A root that is done is parked, lingers or is closed, and the controller does nothing for
// it, so that copy is not written (#4065). That is why the architect's branch comes before the
// lingering tree's guard. The row sent to the architect's own role finishes undelivered once its
// claim has failed (the daemon's notice executor).
//
// The worker-died names the failure the fact carries: the one word for
// what failed the claim, the sentence written beside it and the four counts the failure left,
// each against the limit it ran out at (noticeFailure). The worker-died of a role that does not
// work the issue's phase names it too, since that role's architect decides whether to start it
// again on the same evidence. The tree architect's own worker-died names it as well, in the
// controller's copy, which is sent while its root is not done: nobody inside the tree is left to
// read it, and the controller deciding what to do about that architect is told what killed it,
// the plain sentence of its last death's cause included (supervise's deathCause,
// dispatch://INFRA-1117 R9), as the operator who relaunches it reads the claim's own record
// (api.ClaimFailureView). That copy carries the failure record, whose `detail` is the
// supervisor's sentence and whose `death` is the runtime's account, opening with the plain
// sentence where the daemon has one, so its reason is the pod end alone, when the claim holds
// one. The row to the architect's own role carries no failure record, so its reason carries the
// supervisor's sentence instead, with the pod end when the claim holds one, or else, for a claim
// that failed because its process died, the first line of the runtime's account of that death
// (deathReason). Where the daemon starts a failed root owner again, both rows' reasons end with
// the sentence that says so (rootRestartSentence). Neither row says the sentence or the account
// twice.
//
// A child's own architect works no phase of its own: it owns the child's design, which its design
// report ends while the child stands at admitted, and the child's acceptance (accepting), where no
// worker runs. Its claim failing holds nothing, even at accepting, since its branch below comes
// before any read of the phase, and is told as a worker-died of the architect on the child, which
// reaches the architect above it, since the owner walk starts at the child's parent for an
// architect's own worker-died (record.OwningArchitect). That architect takes the child's notices
// from then on, because the failed claim no longer holds its role, until the child's architect
// runs again. In the child's design and at its acceptance no phase start follows while the child
// waits on that architect, so the daemon starts it again at once, in this transaction, each time
// it fails (prepareChildDesign at admitted with no work-start receipt, restartFailedOwner at
// accepting). Past them, the child's next phase start (start), a re-admission of the tree while
// the child stands in a phase (admit's startMidPhaseMembers), an operator's retry and the retry of
// an architect above it through the agent door (api's retryAgent) start it again. The worker-died
// names the failure, as a finished role's does, so the architect above it reads why the child's
// architect stopped, and its reason says what the daemon does next; no controller copy goes with
// it, since an architect inside the tree is left to act on it. A child that left the workflow or a
// member of a lingering tree tells nobody, as below.
//
// A phase role that finished its phase stays live until its issue closes, so its claim can fail
// while another role works the issue's phase, or while the issue waits on a person: the architect
// is told in a worker-died of that role, its reason saying the role does not work the issue's phase,
// and nothing is held, since the phase is not that role's. A later start of the role relaunches its
// session (the outbox executor's retry of a failed claim). An issue that left the workflow
// suspended its claims (a parked child) or closed them (a child closed as done), and a lingering
// tree holds its members where they stood, so neither tells anyone.
//
// The checking role of a closed issue failing inside a look of its production check ends that look
// as a report of pending would (endFailedLook): a done issue has no phase to hold, and the look's
// next wake starts the claim again, a backoff out that doubles with each failed look in a row. A
// failure of that role between looks counts the same (failedBetweenLooks), and either is told.
//
// A phase worker's failure on an issue held for its plan's unrecorded needs is kept for the version
// that ends the hold (holdLostWorker), since the workflow core steps nothing of a held issue: the
// architect is told it once, and the version gives it to the core (giveHeldLostWorkers), which
// counts it and sends its entry again then.
func (e *Engine) claimFailed(ctx context.Context, tx pgx.Tx, fact intake.ClaimFailed) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	// An owner that failed at its acceptance is told the acceptance again at the ready of the
	// launch that follows, whatever session that launch resumes (forgetOwnerTold).
	if fact.Role == claim.RoleArchitect {
		if err := e.forgetOwnerTold(ctx, tx, *issue); err != nil {
			return intake.Result{}, err
		}
	}
	if claim.IsTreeArchitect(fact.Role, issue.Key, issue.Tree) {
		// The two rows differ, so this writes them itself rather than through noticeWithController:
		// the failure record goes to the controller alone, and each row's reason leaves out what
		// its failure record already says (deathReason's failureCarried). A done root's architect
		// is told alone: no controller acts on it.
		died := record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase, Reason: deathReason(fact, false)}
		if issue.Phase == phase.Done {
			return intake.Result{}, e.notice(ctx, tx, issue.Key, died)
		}
		// A root's own architect is the owner of the root's acceptance as a child's is of the
		// child's, so its failure there starts it again at once, each time, and the controller is
		// told each time, with the failure's cause and how it stops the owner; both rows say so.
		restart, err := e.restartFailedOwner(ctx, tx, *issue)
		if err != nil {
			return intake.Result{}, err
		}
		restarted := rootRestartSentence(*issue, restart)
		died.Reason += restarted
		if err := e.notice(ctx, tx, issue.Key, died); err != nil {
			return intake.Result{}, err
		}
		failure := noticeFailure(fact)
		died.Failure, died.Reason = failure, strings.TrimPrefix(deathReason(fact, failure != nil)+restarted, " ")
		return intake.Result{}, e.enqueue(ctx, tx, issue.Key, record.ControllerNotice(died))
	}
	if fact.Role == claim.RoleArchitect {
		if !record.InWorkflow(*issue) {
			return intake.Result{}, nil
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return intake.Result{}, err
		}
		failed := record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase, Failure: noticeFailure(fact)}
		var restart ownerRestart
		if issue.Phase == phase.Admitted && issue.WorkStart == nil {
			restart, err = e.prepareChildDesign(ctx, tx, *issue)
		} else {
			restart, err = e.restartFailedOwner(ctx, tx, *issue)
		}
		switch {
		case err != nil:
			return intake.Result{}, err
		case restart == ownerStopped:
			// The architect above stopped the child's task at its acceptance (stop_task), which is
			// how it stops an owner that fails at each start: a later failure starts nothing and
			// tells nothing.
			e.logOnCommit(ctx, "workflow: the owner of a stopped acceptance failed; nothing starts it", "issue", issue.Key, "tree", issue.Tree)
			return intake.Result{}, nil
		}
		failed.Reason = childRestartReason(*issue, restart)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, failed)
	}
	// The failure of the role an open check records ends the look of its merged issue's production
	// check, as its bound would, and counts it a failed look, so the next look is named a backoff
	// out that doubles with each failed look in a row (endFailedLook). Which role that is the check's
	// own row says (record.ProductionCheck.Role, the role it opened under), never the setting as it
	// stands now, so a check opened before the project changed its `production_check` still ends its
	// look on its own role's failure. A failure after the look ended, with none open, counts the same
	// and names the next look the same backoff out, from the failure, where no later wake stands
	// (failedBetweenLooks). Unlike an ordinary pending report, nobody remains to report the look or
	// wait for the next wake, so the architect is told now, in either case, with the cause, how the
	// last process ended, and when the next look retries the claim and how
	// (checkRoleFailedReason). A bound reassessment of the next change the issue works
	// (record.ProductionCheck.Reassesses) takes this path beside that change's phase. An ordinary
	// rerun takes the live-phase path below, and its earlier run's look ends at its own bound.
	running := record.RunsAgain(*issue)
	named := fact.PendingLook != nil && fact.PendingLook.Look > 0
	if !running || record.OnNextChange(*issue) {
		check, err := e.chargedCheck(ctx, tx, *issue, fact, running, named)
		if err != nil {
			return intake.Result{}, err
		}
		if check != nil {
			lost := fmt.Sprintf("production check look %d lost its %s", check.Looks, check.Role)
			if check.LookOpen {
				err = e.endFailedLook(ctx, tx, check)
			} else {
				lost = fmt.Sprintf("production check of %s lost its %s after look %d ended", issue.Key, check.Role, check.Looks)
				err = e.failedBetweenLooks(ctx, tx, check)
			}
			if err != nil {
				return intake.Result{}, err
			}
			return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{
				Kind: "worker-died", Role: fact.Role, Reason: lost + ": " + checkRoleFailedReason(fact, *check),
			})
		}
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers || issue.Phase == phase.Done {
		return intake.Result{}, err
	}
	// On an issue working its next change, a failure naming a look it does not charge
	// (chargedCheck) holds no phase the claim took since. An ordinary rerun keeps the phase path
	// below for an earlier run's look.
	if named && record.OnNextChange(*issue) {
		look := fact.PendingLook
		reason := fmt.Sprintf("the %s's claim failed while it held look %d of the production check opened at %s, which is not a current look this claim works on %s; the failure ends no look and holds no phase",
			fact.Role, look.Look, look.OpenedAt.UTC().Format(time.RFC3339Nano), issue.Key)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase,
			Failure: noticeFailure(fact), Reason: reason})
	}
	if worker := factClaim(*issue, fact.Role, fact.Claim); worker != "" {
		run, found, err := e.store.RunOfClaim(ctx, tx, issue.Key, issue.Generation, worker)
		if err != nil {
			return intake.Result{}, err
		}
		if found && run.Mark == record.RunOpen && run.Role == fact.Role && run.AuxiliaryRead != nil {
			ranAt, _ := run.Phase()
			return e.restartLostWorker(ctx, tx, *issue, fact, worker, ranAt)
		}
	}
	// The failure is of the step of the claim that failed (scopeOfRole), whatever the plan's count
	// of tasks: that step's task, read where it stands (TaskScope.standing). A role that runs no step
	// of the plan and stands at no held or stopped one is read on the task that stands where the
	// issue stands (scopeOfRole's standingScopeOn), whose phase the role works or not.
	s, err := e.scopeOfRole(ctx, tx, *issue, fact.Role, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	working := s.standsAt()
	failure := noticeFailure(fact)
	works, err := e.worksAt(ctx, tx, s, working, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	if !works {
		// A merge owed to the role whose claim failed is asked again at the ready of that role's
		// next launch (askAgainAtLaunch), and the notice its failure sends says so (owedAskClause),
		// after the role's own clauses, and only for the claim that failed.
		owed, err := e.owedAskClause(ctx, tx, s, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		reason := fmt.Sprintf("the %s does not work %s's phase %s; nothing is held", fact.Role, issue.Key, working)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: s.at(), Failure: failure,
			Reason: reason + owed})
	}
	// Two claims of one issue can hold one role: only the failure of the claim of the worker on the
	// role's step of the failure's task (claimWorksOn: the claim of that step's open run, the role's
	// own claim where it is not open) is its step's (intake.ClaimFailed.Claim, the role's own claim
	// where it names none).
	if works, err := e.claimWorksOn(ctx, tx, s, fact.Role, fact.Claim); err != nil || !works {
		if err != nil {
			return intake.Result{}, err
		}
		failed, err := claimOf(*issue, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		reason := fmt.Sprintf("%s, a claim of the %s, does not work %s's phase %s, and nothing is held", failed, fact.Role, issue.Key, working)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: s.at(), Failure: failure,
			Reason: reason})
	}
	// The architect releases an existing failure hold through retry_or_escalate, not this event.
	if s.at() == phase.Held {
		return intake.Result{}, nil
	}
	worker, err := claimOf(*issue, fact.Role, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	return e.restartLostWorker(ctx, tx, *issue, fact, worker, s.at())
}

func (e *Engine) restartLostWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed,
	worker claim.Token, at phase.Phase) (intake.Result, error) {
	// An issue held for its plan's unrecorded needs keeps the failure for the version that ends the
	// hold, which gives it to the workflow core (holdLostWorker); a report again of it tells nothing.
	held, fresh, err := e.holdLostWorker(ctx, tx, issue, fact.Role, worker, fact.StartRow)
	if err != nil || held && !fresh {
		return intake.Result{}, err
	}
	if !held {
		// Key the event by claim and attempt so replaying a failure after boot does not tell the
		// architect again.
		lost, err := e.coreEvents.Request(ctx, tx, issue.Key, workerLostKey(issue.Key, worker, fact.StartRow),
			coreworkflow.NewWorkerLost(0, coreworkflow.WorkerLost{Claim: string(worker), Role: string(fact.Role), Limit: int64(e.launchFailureLimit())}))
		if err != nil || lost.Duplicate {
			return intake.Result{}, err
		}
	}
	failure := noticeFailure(fact)
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: at,
		Failure: failure, Reason: deathReason(fact, failure != nil)})
}

// workerLostKey is the key of the worker_lost event of the failure of worker, a claim of issue, at
// its attempt startRow: the outbox start row its launch ran for (supervise.Claim.LastStartRow), which
// a relaunch raises and a report again of the same failure keeps. "" for a claim no start row ran
// for, whose attempt nothing names: each of its reports is a failure of its own.
func workerLostKey(issue string, worker claim.Token, startRow int64) string {
	if startRow == 0 {
		return ""
	}
	return fmt.Sprintf("worker_lost:%s:%s:%d", issue, worker, startRow)
}

// launchFailureLimit is the bound of the core's worker_lost (Config.LaunchFailureLimit), the shipped
// 3 of `launch_failure_limit` where the engine's config names none.
func (e *Engine) launchFailureLimit() int {
	if e.cfg.LaunchFailureLimit > 0 {
		return e.cfg.LaunchFailureLimit
	}
	return 3
}

// chargedCheck is the open production check whose look the failure of fact's claim charges
// (claimFailed), nil where it charges none. The look a failure charges is the one the claim's
// pending task names (PendingLook), else the check the claim served (OpenedAt). A named look is
// charged alone, and only while it is the current look of its open check, which on an issue that
// runs again must be the reassessment: a delayed failure of an earlier look never charges a newer
// one. A pending task of no look (a phase's, an operator's or a resume) owns the failure on an
// issue that runs again, and on a verifying or done issue leaves the served check charged. With no
// pending task, a served reassessment owns the failure only while the claim works no phase step,
// since ServingCheck outlives the phase tasks that follow a look. Only the failure of the claim of
// the worker on the check role's step charges its look (checksOn).
func (e *Engine) chargedCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed, running, named bool) (*record.ProductionCheck, error) {
	check, err := e.checkNamedOrNewest(ctx, tx, issue.Key, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || fact.Role != check.Role {
		return nil, err
	}
	charged := true
	if named || running {
		pending := fact.PendingLook
		switch {
		case named:
			charged = pending.Look == check.Looks && check.NamedBy(pending.OpenedAt) && (!running || check.Reassesses(issue))
		case pending != nil || fact.OpenedAt.IsZero() || !check.Reassesses(issue):
			charged = false
		default:
			s, err := e.scopeOfRole(ctx, tx, issue, fact.Role, fact.Claim)
			if err != nil {
				return nil, err
			}
			works, err := e.worksAt(ctx, tx, s, s.standsAt(), fact.Role)
			if err == nil && works {
				works, err = e.claimWorksOn(ctx, tx, s, fact.Role, fact.Claim)
			}
			if err != nil {
				return nil, err
			}
			charged = !works
		}
	}
	if !charged {
		return nil, nil
	}
	works, err := e.checksOn(ctx, tx, issue, *check, fact.Claim)
	if err != nil || !works {
		return nil, err
	}
	return check, nil
}

// deathReason is what a worker-died notice says of how a claim ended: the whole reason on the two
// paths that build none of their own — the tree architect's and the held phase's — and the start
// of the checking role's (checkRoleFailedReason), which adds what the check does next. It names
// the supervisor's own sentence (supervise.Claim.Failure, intake.ClaimFailed.Reason), then what
// ended the process: the pod end it was last observed to have died of (supervise.Claim.PodEnd),
// which is the cause no role chose — an eviction for ephemeral storage above all — or, where the
// claim holds no pod end and failed because its process died, the first line of the runtime's
// account of that death
// (supervise.Claim.LastDeathCause, intake.ClaimFailed.Death). They are joined with "; ", and any
// of them the fact does not hold is left out. The sentence is made one line (deathSentence) and
// the death's first line is taken without its log tail (deathFirstLine), and each is written
// quoted and cut to a bound (quoteBounded), so neither a provider's message nor a role's log
// writes a line of its own into the reason, nor a tab, an escape or a clause that reads as this
// function's own — `; the pod ended: Evicted: …` at the end of a provider's message stays inside
// the sentence's quotes — and the reason's size is one this package chose; the pod end is the
// kubelet's reason and message, bounded where it is built (runtime.PodEnd). All three are
// persisted on the claim, so the boot's replay of a failure no daemon applied says the same thing
// (the daemon's replayTerminal).
//
// The death is named only where there is no pod end, because on a pod the cluster ended it is
// the runtime's whole detail (sandbox's Runtime.ended): the pod's reason and the kubelet's
// message, which are the pod end, and after them a tail of the role's log and the container's.
// Its first line holds that reason and message too, so beside the pod end it would name the
// kubelet's message twice. The death begins with the verdict the runtime reached (supervise's
// deathCause), `gone` above all, so it is written after "the process was last found "
// (deathFirstLine); where the runtime read a cause the daemon tells in plain words, the death
// opens instead with that plain sentence, and "The runtime's detail: " then introduces the
// verdict (dispatch://INFRA-1117 R9), so the quoted first line carries both.
//
// It is named only where the fact's cause is supervise.CauseDied, too: the death is written at
// every death of the claim and cleared by nothing (supervise's died), so a claim that died, was
// launched again and then failed for something else — its provider's refusals, its prompt
// retirements, an agent that never registered — still holds the account of the earlier death,
// and beside that failure the reason would name an end that did not cause it: an old eviction
// beside a provider error, which reads as the cluster's fault. A fact whose cause is "" or
// `unrecorded` does not say the process's death failed it either, so it names no death. The pod
// end needs no such test: each launch clears it (supervise's launchNow), so a fact that carries
// one failed with no launch since the death that wrote it.
//
// failureCarried says the notice carries a failure record beside this reason, as the held
// phase's does whenever the fact names a cause, and as the controller's copy of the tree
// architect's does (claimFailed). That record's `detail` already carries the sentence and its
// `death` the runtime's account (noticeFailure), so such a reason is the pod end alone, and empty
// when there is none, since repeating either would say one thing twice. The row to the tree
// architect's own role carries no failure record, and neither does a held phase's whose fact
// names no cause, so their reason carries the sentence and the pod end, and the tree
// architect's, where there is no pod end and its claim failed because it died, the death: without
// them the notice would say nothing of why the claim failed. A held phase's fact that names no
// cause does not name `died` either, so its reason names no death.
//
// A role that does not work the issue's phase keeps a reason of its own, the daemon's words alone,
// since what its failure means for that issue is more than this says. A checking role of a closed
// issue writes this after the look and the role it names (claimFailed), with failureCarried false
// since that notice carries no failure record, and where this says nothing, a sentence of the
// daemon's own; then the cause and the look that retries the claim.
func deathReason(fact intake.ClaimFailed, failureCarried bool) string {
	said := make([]string, 0, 2)
	if !failureCarried && fact.Reason != "" {
		said = append(said, deathSentence(fact.Reason))
	}
	switch {
	case fact.PodEnd != "":
		said = append(said, "the pod ended: "+fact.PodEnd)
	case !failureCarried && fact.Cause == supervise.CauseDied && fact.Death != "":
		said = append(said, "the process was last found "+quoteBounded(deathFirstLine(fact.Death), false))
	}
	return strings.Join(said, "; ")
}

// deathReasonCut follows the closing quote of a part of a worker-died's reason that quoteBounded
// cut, so a reader sees both where the quoted text ends and that it was cut.
const deathReasonCut = "… (cut)"

// deathSentence is the supervisor's sentence as a worker-died's reason carries it: each run of
// line breaks between two pieces of its text written as " / " and any at either end dropped, then
// quoted and cut as quoteBounded writes it. A failure an earlier daemon wrote for a run of refused
// turns holds the provider's message as the role's own plugin posted it (the turn-outcome route),
// which can run to a mebibyte over many lines; the claim and a failure record's `detail` keep it
// whole (noticeFailure). The sentence is cut at runtime.PodEndRunes runes before its line breaks
// are written, so no more of a mebibyte is read than the bound keeps.
func deathSentence(sentence string) string {
	cut := false
	if at := runeOffset(sentence, runtime.PodEndRunes); at < len(sentence) {
		sentence, cut = sentence[:at], true
	}
	return quoteBounded(strings.Join(strings.FieldsFunc(sentence, isLineBreak), " / "), cut)
}

// quoteBounded is one part of a worker-died's reason that the daemon did not write itself — the
// supervisor's sentence, the first line of the runtime's account of a death — as the reason
// carries it: quoted with %q, so a line break, a tab, an escape or a quote in it is written
// escaped and nothing in it reads as the reason's own words, and cut to runtime.PodEndRunes
// runes, the bound the pod end beside it is cut to, where it was longer or cut says it was cut
// already: the text is then cut to that bound less deathReasonCut's runes, quoted, and followed
// by deathReasonCut after its closing quote.
func quoteBounded(text string, cut bool) string {
	if !cut && runeOffset(text, runtime.PodEndRunes) == len(text) {
		return strconv.Quote(text)
	}
	keep := runtime.PodEndRunes - utf8.RuneCountInString(deathReasonCut)
	return strconv.Quote(text[:runeOffset(text, keep)]) + deathReasonCut
}

// isLineBreak is whether r ends a line where the reason is read: a line feed, a carriage return,
// a vertical tab, a form feed, a next line, or Unicode's line and paragraph separators.
func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}

// runeOffset is the byte offset of the rune n runes into s, and len(s) where s holds n runes or
// fewer.
func runeOffset(s string, n int) int {
	at := 0
	for ; n > 0 && at < len(s); n-- {
		_, size := utf8.DecodeRuneInString(s[at:])
		at += size
	}
	return at
}

// deathFirstLine is the part of a death the worker-died's reason carries: its first line — the
// verdict and the start of the runtime's account — without the header of a log tail that ends
// it. The sandbox runtime ends that line with "; last lines of <role>:" and writes the tail of
// the role's log and of the container's on the lines after it, among them lines a role wrote:
// carried whole, each of those became a line of the architect's notice. The whole account stays
// on the claim (supervise.Claim.LastDeathCause), where an operator reads it, and in the `death`
// of the failure record a notice carries when the fact names a cause (noticeFailure). The line
// itself can run long — for a pod left unscheduled past the boot timeout it holds the
// scheduler's message and the pod's events joined (sandbox's Runtime.verdict) — so it is quoted
// and cut where it is written (deathReason, quoteBounded), and whatever else is in it stays
// inside the reason's one line.
func deathFirstLine(death string) string {
	first, _, cut := strings.Cut(death, "\n")
	if at := strings.LastIndex(first, "; last lines of "); cut && at >= 0 && strings.HasSuffix(first, ":") {
		first = first[:at]
	}
	return first
}

// noticeFailure is the failure record the notices of fact carry: the cause the site that failed
// the claim chose, the sentence it wrote beside that word, and the four counts the failure left,
// each against the limit it ran out at (record.NoticeFailure). Deaths are measured against the
// launch failure limit, as the supervisor measures them (supervise.Limits).
//
// The hold and the worker-died are built from this one value, so the two cannot name the same
// failure differently. It is nil for a fact carrying no cause — a failure recorded before the
// daemon kept one, replayed at a boot — and such a notice carries no failure record at all rather
// than a record of zeroes, which would read as a claim that failed with every budget untouched.
func noticeFailure(fact intake.ClaimFailed) *record.NoticeFailure {
	if fact.Cause == "" {
		return nil
	}
	return &record.NoticeFailure{
		Cause:          string(fact.Cause),
		Detail:         fact.Reason,
		LaunchFailures: record.FailureBudget{Count: fact.Budgets.LaunchFailures, Limit: fact.Limits.LaunchFailures},
		Deaths:         record.FailureBudget{Count: fact.Budgets.Deaths, Limit: fact.Limits.LaunchFailures},
		PromptFailures: record.FailureBudget{Count: fact.Budgets.PromptFailures, Limit: fact.Limits.PromptFailures},
		PromptRetires:  record.FailureBudget{Count: fact.Budgets.PromptRetires, Limit: fact.Limits.PromptRetires},
		// What the runtime and the launcher last said of this claim, each where it recorded one:
		// the cause word says which ended it, and these say what the two events were (R6).
		Death:        fact.Death,
		StartFailure: fact.StartFailure,
	}
}
