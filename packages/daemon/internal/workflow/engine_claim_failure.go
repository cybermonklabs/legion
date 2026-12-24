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

const phaseHeldLine = "workflow: a phase is held"

func (e *Engine) claimFailed(ctx context.Context, tx pgx.Tx, fact intake.ClaimFailed) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if fact.Role == claim.RoleArchitect {
		if err := e.forgetOwnerTold(ctx, tx, *issue); err != nil {
			return intake.Result{}, err
		}
	}
	if claim.IsTreeArchitect(fact.Role, issue.Key, issue.Tree) {
		failure := noticeFailure(fact)
		died := record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase,
			Failure: failure, Reason: deathReason(fact, failure != nil)}
		if issue.Phase != phase.Done {
			restart, err := e.restartFailedOwner(ctx, tx, *issue)
			if err != nil {
				return intake.Result{}, err
			}
			died.Reason = strings.TrimPrefix(died.Reason+rootRestartSentence(*issue, restart), " ")
		}
		return intake.Result{}, e.queueRootArchitectDeath(ctx, tx, *issue, died)
	}
	if fact.Role == claim.RoleArchitect {
		if !record.InWorkflow(*issue) {
			return intake.Result{}, nil
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return intake.Result{}, err
		}
		failed := record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase, Failure: noticeFailure(fact)}
		restart, err := e.restartFailedOwner(ctx, tx, *issue)
		switch {
		case err != nil:
			return intake.Result{}, err
		case restart == ownerStopped:
			e.logOnCommit(ctx, "workflow: the owner of a stopped acceptance failed; nothing starts it", "issue", issue.Key, "tree", issue.Tree)
			return intake.Result{}, nil
		}
		failed.Reason = childRestartReason(*issue, restart)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, failed)
	}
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
	if named && record.OnNextChange(*issue) {
		look := fact.PendingLook
		reason := fmt.Sprintf("the %s's claim failed while it held look %d of the production check opened at %s, which is not a current look this claim works on %s; the failure ends no look and holds no phase",
			fact.Role, look.Look, look.OpenedAt.UTC().Format(time.RFC3339Nano), issue.Key)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase,
			Failure: noticeFailure(fact), Reason: reason})
	}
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
		owed, err := e.owedAskClause(ctx, tx, s, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		reason := fmt.Sprintf("the %s does not work %s's phase %s; nothing is held", fact.Role, issue.Key, working)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: s.at(), Failure: failure,
			Reason: reason + owed})
	}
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
	if s.at() == phase.Held {
		return intake.Result{}, nil
	}
	worker, err := claimOf(*issue, fact.Role, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	held, fresh, err := e.holdLostWorker(ctx, tx, *issue, fact.Role, worker, fact.StartRow)
	if err != nil || held && !fresh {
		return intake.Result{}, err
	}
	if !held {
		lost, err := e.coreEvents.Request(ctx, tx, issue.Key, workerLostKey(issue.Key, worker, fact.StartRow),
			coreworkflow.NewWorkerLost(0, coreworkflow.WorkerLost{Claim: string(worker), Role: string(fact.Role), Limit: int64(e.launchFailureLimit())}))
		if err != nil || lost.Duplicate {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: s.at(),
		Failure: failure, Reason: deathReason(fact, failure != nil)})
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

func (e *Engine) queueRootArchitectDeath(ctx context.Context, tx pgx.Tx, root record.Issue, notice record.Notice) error {
	row, err := record.NewOutboxRow(root.Key, notice, e.now())
	if err != nil {
		return err
	}
	row.ID, err = e.store.EnqueueID(ctx, tx, row)
	if err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `select created_at from outbox where id = $1`, row.ID).Scan(&row.CreatedAt); err != nil {
		return fmt.Errorf("read queued root architect death notice %d: %w", row.ID, err)
	}
	_, err = e.store.MarkProcessed(ctx, tx, RootArchitectDeathReceipt(row, notice), RootArchitectDeathRun(root))
	return err
}

func RootArchitectDeathReceipt(row record.OutboxRow, notice record.Notice) string {
	return "root-architect-death:" + notice.PublishKey(row)
}

func RootArchitectDeathRun(root record.Issue) string {
	return fmt.Sprintf("%s:%s:%d", root.Project, root.Key, root.TreeRun())
}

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
