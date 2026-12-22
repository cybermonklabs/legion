package workflow

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const escalationSource = "architect-escalation"

// Escalation separates the issue that needs help from the architect asking for it.
type Escalation struct {
	Issue     *record.Issue
	By        claim.Token
	To        intake.EscalationTarget
	Reason    string
	RequestID string
	Task      string
	Hold      *record.Hold
	failure   string
}

// RouteEscalation commits the target action under the same receipt as its caller's other writes.
func RouteEscalation(ctx context.Context, tx pgx.Tx, records record.Store, a Escalation, now time.Time) (bool, *intake.Refusal, error) {
	if !a.To.Valid() {
		return false, intake.InvalidEscalationTarget(), nil
	}
	var key string
	if a.RequestID != "" {
		// Preserve the receipt for escalations made before they named a target.
		key = string(a.By) + ":" + a.RequestID
		if spent, err := records.Processed(ctx, tx, escalationSource, key); err != nil || spent {
			return false, nil, err
		}
	}
	architectIssue := a.architectIssue()
	if refusal, err := a.parentRefusal(ctx, tx, records, architectIssue); err != nil || refusal != nil {
		return false, refusal, err
	}
	if a.RequestID == "" && a.Hold != nil && a.Hold.Reason == record.HoldEscalated {
		return false, nil, nil
	}

	at, text := a.evidence(architectIssue)
	question := ""
	switch a.To {
	case intake.EscalationPerson:
		question = text + "\n\nWhat should Legion do?"
		// Dispatch counts an ask's wording in UTF-16 code units, not bytes or Markdown blocks.
		const askWordingUnits = 32000
		units := 0
		for _, r := range question {
			units += utf16.RuneLen(r)
			if units > askWordingUnits {
				return false, &intake.Refusal{Status: 400, Code: "INVALID_ESCALATION_REASON",
					Message: "reason is too long for a Dispatch ask. Use a shorter reason."}, nil
			}
		}
	case intake.EscalationOperator:
		if err := dispatchbody.Check(record.LongestPost(text)); err != nil {
			return false, &intake.Refusal{Status: 400, Code: "INVALID_ESCALATION_REASON",
				Message: fmt.Sprintf("reason cannot be posted on the issue: %s", err)}, nil
		}
	}
	if key == "" {
		// A retry can reuse the same step run. The persisted hold reason is the receipt.
		// Allocate a delivery key only when that receipt will be written.
		key = "hold:" + a.Issue.Key + ":" + rand.Text()
	} else if fresh, err := records.MarkProcessed(ctx, tx, escalationSource, key); err != nil || !fresh {
		return false, nil, err
	}
	evidence := record.Notice{Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect,
		Phase: at, Summary: a.Task, Reason: text}
	switch a.To {
	case intake.EscalationParent:
		evidence.Kind = record.ParentEscalationNotice
		row, err := record.NewOutboxRow(architectIssue, evidence, now)
		if err != nil {
			return false, nil, err
		}
		err = records.Enqueue(ctx, tx, row)
		return err == nil, nil, err
	case intake.EscalationPerson:
		err := record.EnqueuePersonAsk(ctx, records, tx, a.Issue.Key, record.PersonAsk{Question: question, Episode: key}, now)
		return err == nil, nil, err
	case intake.EscalationOperator:
		_, err := records.RecordOperatorFault(ctx, tx, record.OperatorFault{Kind: "escalation", Issue: a.Issue.Key,
			Dedupe: escalationSource + ":" + key, Evidence: record.ControllerNotice(evidence), OpenedAt: now}, true)
		return err == nil, nil, err
	}
	return false, nil, nil
}

func (a Escalation) architectIssue() string {
	if key, ok := a.By.IssueKey(); ok {
		return key
	}
	return a.Issue.Key
}

func (a Escalation) parentRefusal(ctx context.Context, tx pgx.Tx, records record.Store, key string) (*intake.Refusal, error) {
	if a.To != intake.EscalationParent {
		return nil, nil
	}
	why := key + " is the Legion tree root"
	if !claim.IsTreeRoot(key, a.Issue.Tree) {
		members, err := records.TreeIssues(ctx, tx, a.Issue.Tree)
		if err != nil {
			return nil, err
		}
		tree := record.TreeByKey(members)
		if architect, ok := tree[key]; ok && record.HasEscalationParent(tree, architect) {
			return nil, nil
		}
		why = key + " has no recorded parent in its Legion tree"
	}
	return &intake.Refusal{Status: 400, Code: "INVALID_ESCALATION_TARGET",
		Message: "to cannot be parent: " + why + ". Use person or operator."}, nil
}

// QueueEscalationControllerCopy keeps the old payload readable on rollback. Its receipt lets
// retirement distinguish a copy from an escalation that has no target action.
func QueueEscalationControllerCopy(ctx context.Context, tx pgx.Tx, records record.Store, issue string, to intake.EscalationTarget, notice record.ControllerNotice, now time.Time) error {
	row, err := record.NewOutboxRow(issue, notice, now)
	if err != nil {
		return err
	}
	row.CreatedAt = now.Truncate(time.Microsecond)
	id, err := records.EnqueueID(ctx, tx, row)
	if err != nil {
		return err
	}
	_, err = records.MarkProcessed(ctx, tx, record.RoutedEscalationReceiptPrefix+string(to), record.OutboxPublishKey(id, row.CreatedAt))
	return err
}

func (a Escalation) evidence(architectIssue string) (phase.Phase, string) {
	at := a.Issue.Phase
	words := fmt.Sprintf("The architect of %s escalated %s", architectIssue, a.Issue.Key)
	if a.Task != "" {
		words += " (" + a.Task + ")"
	}
	if a.Hold != nil {
		at = record.PlacedAtOf(phase.Held, a.Hold)
		words += " held at " + string(at)
	} else if at != "" {
		words += " at " + string(at)
	}
	if a.RequestID != "" {
		words += " (request " + a.RequestID + ")"
	}
	words += "."
	if a.Hold != nil && a.Hold.Reason != "" {
		words += "\n\nHold reason: " + string(a.Hold.Reason)
	}
	if a.failure != "" {
		words += "\n\nWorker failure: " + a.failure
	}
	if a.Reason != "" {
		words += "\n\nArchitect's reason: " + a.Reason
	}
	return at, words
}

// heldEscalationFailure reads the held step's claim when it still records a failure from this run.
func heldEscalationFailure(ctx context.Context, tx pgx.Tx, records record.Store, ref record.StepRef) (string, error) {
	if ref.Starts() == 0 {
		return "", nil
	}
	run, found, err := records.Run(ctx, tx, ref)
	if err != nil || !found || run.Claim == "" {
		return "", err
	}
	claims, err := records.RoleClaims(ctx, tx, []claim.Token{run.Claim})
	if err != nil {
		return "", err
	}
	if held := claims[run.Claim]; held == nil || held.State != supervise.StateFailed {
		return "", nil
	}
	failed, err := store.ClaimTx(ctx, tx, run.Claim)
	if err != nil {
		return "", err
	}
	if failed.State != supervise.StateFailed || failed.FailedAt.Before(run.StartedAt) || failed.GivenEntry > run.Entry.Entry {
		return "", nil
	}
	return deathReason(intake.ClaimFailed{Reason: failed.Failure, Cause: failed.FailureCause,
		PodEnd: failed.PodEnd, Death: failed.LastDeathCause}, false), nil
}

func (e *Engine) escalateHold(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.RetryOrEscalate) (intake.Result, error) {
	hold := s.hold()
	var failure string
	if hold.Reason == "" {
		var err error
		failure, err = heldEscalationFailure(ctx, tx, e.store, s.run)
		if err != nil {
			return intake.Result{}, err
		}
	}
	now := e.now()
	routed, refusal, err := RouteEscalation(ctx, tx, e.store, Escalation{Issue: &s.issue, By: fact.By, To: fact.To,
		Reason: fact.Reason, Task: heldSummary(s), Hold: hold, failure: failure}, now)
	if err != nil || refusal != nil || !routed {
		return intake.Result{Refusal: refusal, Unspent: refusal != nil}, err
	}
	from := s.placedAt()
	if s.walk.State == record.TaskHeld {
		if err := e.holdTask(ctx, tx, &s, record.HoldEscalated); err != nil {
			return intake.Result{}, err
		}
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return intake.Result{}, err
	}
	held, err := heldNoticeOf(ctx, e.store, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, phaseHeldLine, "issue", s.issue.Key, "tree", s.issue.Tree, "from", held.Phase,
		"role", held.Role, "reason", held.Reason)
	// The legacy copies keep the reason their consumers use to recognize an escalated hold.
	notice := record.Notice{Kind: "held", Phase: from, Reason: string(record.HoldEscalated), Escalation: fact.Reason, Summary: heldSummary(s)}
	if err := e.notice(ctx, tx, s.issue.Key, notice); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, QueueEscalationControllerCopy(ctx, tx, e.store, s.issue.Key, fact.To, record.ControllerNotice(notice), now)
}
