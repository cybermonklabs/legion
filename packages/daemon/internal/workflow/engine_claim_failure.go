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

func (e *Engine) claimFailed(ctx context.Context, tx pgx.Tx, fact intake.ClaimFailed) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	// A failed claim ends the open retros it works before anything else its failure holds, so the owner's restart, the
	// close of a production check and the loss of a phase step all still follow it. A fact marked RetroOnly reaches the
	// workflow only for that end, and something else handles the rest of the failure.
	if err := e.endRetroOfFailedClaim(ctx, tx, *issue, fact); err != nil || fact.RetroOnly {
		return intake.Result{}, err
	}
	if fact.Role == claim.RoleArchitect && fact.Claim != "" {
		return intake.Result{}, nil
	}
	if claim.IsTreeArchitect(fact.Role, issue.Key, issue.Tree) {
		if err := e.forgetOwnerTold(ctx, tx, *issue); err != nil {
			return intake.Result{}, err
		}
		died := record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase, Reason: deathReason(fact, false)}
		if issue.Phase == phase.Done {
			return intake.Result{}, e.notice(ctx, tx, issue.Key, died)
		}
		restart, err := e.restartFailedOwner(ctx, tx, *issue)
		if err != nil {
			return intake.Result{}, err
		}
		died.Reason += rootRestartSentence(*issue, restart)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, died)
	}
	if fact.Role == claim.RoleArchitect {
		return intake.Result{}, e.childArchitectFailed(ctx, tx, *issue, fact)
	}
	running := record.RunsAgain(*issue)
	named := fact.PendingLook != nil && fact.PendingLook.Look > 0
	if !running || named || !fact.OpenedAt.IsZero() {
		check, err := e.chargedCheck(ctx, tx, *issue, fact, running, named)
		if err != nil {
			return intake.Result{}, err
		}
		if check != nil {
			lost := fmt.Sprintf("production check look %d lost its %s", check.Looks, check.Role)
			if !check.LookOpen {
				lost = fmt.Sprintf("production check of %s lost its %s after look %d ended", issue.Key, check.Role, check.Looks)
			}
			if err := e.closeCheck(ctx, tx, check, record.CheckNotRun); err != nil {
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
	if named {
		look := fact.PendingLook
		e.logOnCommit(ctx, "workflow: a claim failed with a production check look that is not a current look it works on; the failure ends no look and holds no phase",
			append(failedClaimFields(*issue, fact), "look", look.Look, "look_opened", look.OpenedAt.UTC().Format(time.RFC3339Nano))...)
		return intake.Result{}, nil
	}
	s, err := e.scopeOfRole(ctx, tx, *issue, fact.Role, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	working := s.standsAt()
	works, err := e.worksAt(ctx, tx, s, working, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	if !works {
		e.logOnCommit(ctx, failedClaimHeldNothing, append(failedClaimFields(*issue, fact), "phase", s.at())...)
		return intake.Result{}, nil
	}
	if works, err := e.claimWorksOn(ctx, tx, s, fact.Role, fact.Claim); err != nil || !works {
		if err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, failedClaimHeldNothing, append(failedClaimFields(*issue, fact), "phase", s.at())...)
		return intake.Result{}, nil
	}
	if s.at() == phase.Held {
		return intake.Result{}, nil
	}
	worker, err := claimOf(*issue, fact.Role, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	lost, err := e.coreEvents.Request(ctx, tx, issue.Key, workerLostKey(issue.Key, worker, fact.StartRow),
		coreworkflow.NewWorkerLost(0, coreworkflow.WorkerLost{Claim: string(worker), Role: string(fact.Role), Limit: int64(e.launchFailureLimit())}))
	if err != nil || lost.Duplicate {
		return intake.Result{}, err
	}
	failure := noticeFailure(fact)
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: s.at(),
		Failure: failure, Reason: deathReason(fact, failure != nil)})
}

func (e *Engine) childArchitectFailed(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed) error {
	run, wanted, err := e.failedChildArchitectRun(ctx, tx, issue, fact.Launch, false)
	if err != nil || !wanted {
		return err
	}
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil || stoppedAtAcceptance(s) {
		return err
	}
	if err := e.forgetOwnerTold(ctx, tx, issue); err != nil {
		return err
	}
	if _, accepting := ownersAcceptance(s); !accepting {
		if _, err := e.tellTaskWorkersTheOwner(ctx, tx, issue, "failed", failedClaimFields(issue, fact)); err != nil {
			return err
		}
	}
	failed := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: issue.Phase, Failure: noticeFailure(fact),
		Reason: fmt.Sprintf("%[1]s's own architect failed. The daemon starts it again at %[1]s's next phase start. "+
			"If the failure persists across starts, use your managing architect session to move %[1]s to Backlog in Dispatch and stop its local team.", issue.Key),
		ChildArchitectFailure: &record.ChildArchitectFailure{Generation: issue.Generation, Launch: fact.Launch}}
	if err := e.notice(ctx, tx, issue.Key, failed); err != nil {
		return err
	}
	_, err = e.queueFailedChildArchitect(ctx, tx, issue, run)
	return err
}

// ChildArchitectFailureReason tells a parent how the daemon retries a failed child architect.
func ChildArchitectFailureReason(issue string) string {
	return fmt.Sprintf("%[1]s's own architect failed. The daemon retries the failed claim after its retry delay. "+
		"If the failure persists across starts, use your managing architect session to move %[1]s to Backlog in Dispatch and stop its local team.", issue)
}

// RetryFailedChildArchitect repairs a missing start for a failure a previous boot already recorded.
func (e *Engine) RetryFailedChildArchitect(ctx context.Context, tx pgx.Tx, key string, launch uint64) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	run, wanted, err := e.failedChildArchitectRun(ctx, tx, *issue, launch, false)
	if err != nil || !wanted {
		return err
	}
	_, err = e.queueFailedChildArchitect(ctx, tx, *issue, run)
	return err
}

// RetryFailedChildArchitectOf queues the retry of a member's failed architect when the member's tree runs again.
func (e *Engine) RetryFailedChildArchitectOf(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !record.WantsChildArchitect(issue) {
		return nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return err
	}
	held, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
	if err != nil || held.Claim == nil || held.Claim.State != supervise.StateFailed {
		return err
	}
	run, wanted, err := e.failedChildArchitectRun(ctx, tx, issue, held.Claim.Launch, true)
	if err != nil || !wanted {
		return err
	}
	_, err = e.queueFailedChildArchitect(ctx, tx, issue, run)
	return err
}

func (e *Engine) failedChildArchitectRun(ctx context.Context, tx pgx.Tx, issue record.Issue, launch uint64, treeReopened bool) (record.RoleRun, bool, error) {
	if !record.WantsChildArchitect(issue) {
		return record.RoleRun{}, false, nil
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil || record.Stopped(*root) || root.StoppedBy != "" {
		return record.RoleRun{}, false, err
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return record.RoleRun{}, false, err
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
	if err != nil || run.Claim == nil || run.Claim.State != supervise.StateFailed || (run.Claim.Tree != issue.Tree && run.Claim.Tree != issue.Key) ||
		run.Claim.Launch != launch || run.Claim.StopHolds() {
		return record.RoleRun{}, false, err
	}
	ending, stopped := ChildArchitectRetryStops(run, *root)
	return run, !stopped && (!ending || treeReopened), nil
}

func (e *Engine) queueFailedChildArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.RoleRun) (ownerRestart, error) {
	for _, queued := range run.Queued {
		start := queued.Request
		if start.Tree != issue.Tree || !start.StartsWork() || start.Phase != "" || start.RuleResume || start.FirstMessage {
			continue
		}
		if start.RetryFailedLaunch != nil && *start.RetryFailedLaunch == run.Claim.Launch {
			return ownerStartQueued, nil
		}
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
		Generation: issue.Generation, RetryFailedLaunch: new(run.Claim.Launch)}
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return ownerLeft, err
	}
	return ownerRestarted, nil
}

const failedClaimHeldNothing = "workflow: a claim that does not work the issue's phase failed; nothing is held"

func failedClaimFields(issue record.Issue, fact intake.ClaimFailed) []any {
	return []any{"issue", issue.Key, "tree", issue.Tree, "role", fact.Role, "claim", fact.Claim, "cause", fact.Cause, "reason", fact.Reason,
		"pod_end", fact.PodEnd, "death", fact.Death}
}

func workerLostKey(issue string, worker claim.Token, startRow int64) string {
	if startRow == 0 {
		return ""
	}
	return fmt.Sprintf("worker_lost:%s:%s:%d", issue, worker, startRow)
}

func (e *Engine) launchFailureLimit() int {
	if e.cfg.LaunchFailureLimit > 0 {
		return e.cfg.LaunchFailureLimit
	}
	return 3
}

func (e *Engine) chargedCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed, running, named bool) (*record.ProductionCheck, error) {
	check, err := e.checkNamedOrNewest(ctx, tx, issue.Key, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || !check.CanRunIn(issue) || fact.Role != check.Role {
		return nil, err
	}
	charged := true
	if named || running {
		pending := fact.PendingLook
		switch {
		case named:
			charged = pending.Look == check.Looks && check.NamedBy(pending.OpenedAt)
		case pending != nil || fact.OpenedAt.IsZero():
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

const deathReasonCut = "… (cut)"

func deathSentence(sentence string) string {
	cut := false
	if at := runeOffset(sentence, runtime.PodEndRunes); at < len(sentence) {
		sentence, cut = sentence[:at], true
	}
	return quoteBounded(strings.Join(strings.FieldsFunc(sentence, isLineBreak), " / "), cut)
}

func quoteBounded(text string, cut bool) string {
	if !cut && runeOffset(text, runtime.PodEndRunes) == len(text) {
		return strconv.Quote(text)
	}
	keep := runtime.PodEndRunes - utf8.RuneCountInString(deathReasonCut)
	return strconv.Quote(text[:runeOffset(text, keep)]) + deathReasonCut
}

func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}

func runeOffset(s string, n int) int {
	at := 0
	for ; n > 0 && at < len(s); n-- {
		_, size := utf8.DecodeRuneInString(s[at:])
		at += size
	}
	return at
}

func deathFirstLine(death string) string {
	first, _, cut := strings.Cut(death, "\n")
	if at := strings.LastIndex(first, "; last lines of "); cut && at >= 0 && strings.HasSuffix(first, ":") {
		first = first[:at]
	}
	return first
}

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
		Death:          fact.Death,
		StartFailure:   fact.StartFailure,
	}
}
