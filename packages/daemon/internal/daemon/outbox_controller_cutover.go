package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/escalation"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var retiredControllerNoticeKinds = []string{
	string(record.TickNotice), string(record.TriageNotice), string(record.TodoNotice), string(record.SlotFreeNotice),
	string(record.ProjectPausedNotice), string(record.ProjectResumedNotice), "worker-died",
	string(record.ArchitectStalledNotice), string(record.IntakeGaveUpNotice), string(record.ProviderErrorsNotice),
	string(record.MemoryGuardKillNotice), string(record.CoreObligationControllerNotice),
	string(record.UpdateStalledNotice), string(record.PodWaitHeldNotice), string(record.WorkspaceKeptNotice),
	string(record.WorkspaceTakenNotice), string(record.WorkspaceNoReaderNotice),
	"held", string(record.ArchitectEscalationNotice), string(record.ClosedCheckFailedNotice), string(record.MergeUnreadNotice),
	string(record.ParkedDecisionNotice),
}

func isRetiredControllerNotice(kind record.NoticeKind) bool {
	return slices.Contains(retiredControllerNoticeKinds, string(kind))
}

var errRetiredControllerNoticeSettled = errors.New("the retired controller copy no longer needs a finish")

// A queued copy and a dead letter share a receipt. Commit a queued copy's effect only
// when its lease still owns the finish.
func (r *outbox) convertQueuedControllerNotice(ctx context.Context, row record.OutboxRow, notice record.ControllerNotice) (bool, error) {
	if !isRetiredControllerNotice(notice.Kind) {
		return false, nil
	}
	observed, workspace := noReaderNoticeRow(row.ID, record.Notice(notice))
	if !workspace && !retiredNoticeHasEffect(notice) {
		return true, nil
	}
	h := controllerNoticeDeadLetters{project: r.dispatchProject, log: r.log, records: r.records}
	if r.repositories != nil {
		h.renames = r.repositories.renames
	}
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if workspace {
			if _, err := store.EndNoReaderNoticeTx(ctx, tx, store.NoReaderController, observed,
				"not delivered: the controller copy is retired", r.now().UTC()); err != nil {
				return err
			}
		} else if err := h.settle(ctx, tx, row.Issue, notice, row.ID, record.OutboxPublishKey(row.ID, row.CreatedAt), r.now()); err != nil {
			return err
		}
		return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
	if err == nil || errors.Is(err, record.ErrOutboxLeaseLost) {
		return true, errRetiredControllerNoticeSettled
	}
	return true, err
}

func retiredNoticeHasEffect(notice record.ControllerNotice) bool {
	switch notice.Kind {
	case record.ArchitectStalledNotice:
		return strings.HasPrefix(notice.Reason, record.ArchitectTookNothing.Words()+": ") ||
			strings.HasPrefix(notice.Reason, record.ArchitectClaimUnreachable.Words()+": ")
	case record.ProviderErrorsNotice, record.MemoryGuardKillNotice, record.UpdateStalledNotice, record.PodWaitHeldNotice,
		record.CoreObligationControllerNotice, record.IntakeGaveUpNotice:
		return true
	case "held":
		// An older failed-claim hold used the same kind without the escalation reason.
		return notice.Reason == string(record.HoldEscalated)
	case record.ArchitectEscalationNotice, record.ClosedCheckFailedNotice, record.MergeUnreadNotice:
		return true
	default:
		return false
	}
}

func (h controllerNoticeDeadLetters) settle(ctx context.Context, tx pgx.Tx, issue string, notice record.ControllerNotice, id int64, key string, now time.Time) error {
	records := h.records
	fresh, err := records.MarkProcessed(ctx, tx, "retired-controller-notice", h.project+"/"+key)
	if err != nil || !fresh {
		return err
	}
	var line string
	switch notice.Kind {
	case "held", record.ArchitectEscalationNotice:
		return settleOldEscalation(ctx, tx, records, issue, notice, key, now)
	case record.ClosedCheckFailedNotice:
		check, result := legacyClosedCheckResult(issue, notice.Reason)
		if result != "" {
			return workflow.EnqueueClosedCheckFailedAsk(ctx, tx, records, issue, check, result, now)
		}
		return record.EnqueuePersonAsk(ctx, records, tx, issue, record.PersonAsk{
			Question: "A check failed after this issue closed. Is this a defect to fix?\n\n" + storetext.FarSideError(notice.Reason),
			Options:  []string{"Fix it in a new issue", "Not a defect"}, Urgency: "med",
			Episode: "retired-closed-check:" + key,
		}, now)
	case record.MergeUnreadNotice:
		pending, err := records.PendingMergeRead(ctx, tx, issue)
		// A copy from a finished read cannot reopen it or substitute for a later read.
		if err != nil || pending == nil || pending.ID >= id || pending.Read.Progress.State == "" {
			return err
		}
		return workflow.EnqueueMergeUnreadAsk(ctx, tx, records, *pending, now)
	case record.ArchitectStalledNotice:
		line = "admission: the daemon cannot recover a root architect"
	case record.ProviderErrorsNotice:
		line = "supervise: a root architect's turns keep ending in a provider error"
	case record.MemoryGuardKillNotice:
		line = "workflow: the memory guard stopped a process in the controller's pod"
	case record.UpdateStalledNotice, record.PodWaitHeldNotice:
		pg.OnCommit(ctx, func() {
			h.log.Info("outbox: an old pod copy for the controller finished unsent",
				"retired_row", id, "issue", issue, "kind", notice.Kind, "reason", notice.Reason, "claim", notice.Claim)
		})
		return nil
	case record.IntakeGaveUpNotice:
		for _, named := range notice.GiveUps {
			given, err := records.IntakeGiveUpByID(ctx, tx, h.project, named.ID)
			if errors.Is(err, record.ErrIntakeGiveUpNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if err := intake.QueueGivenUpNoticeThrough(ctx, tx, given, h.renames, now, records.Enqueue); err != nil {
				return err
			}
		}
		return nil
	case record.CoreObligationControllerNotice:
		owed := notice.Obligation
		if owed == nil {
			return nil
		}
		var queued bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from outbox
			where issue = $1 and kind = 'notice' and payload->>'kind' = $2
			  and payload->'obligation'->>'kind' = $3 and payload->'obligation'->>'subject' = $4
			  and payload->'obligation'->>'episode' = $5::bigint::text)`,
			issue, record.CoreObligationConfigNotice, owed.Kind, owed.Subject, owed.Episode).Scan(&queued); err != nil || queued {
			return err
		}
		row, err := record.NewOutboxRow(issue, record.Notice{
			Kind: record.CoreObligationConfigNotice, Obligation: owed, Reason: notice.Reason,
		}, now)
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}
	pg.OnCommit(ctx, func() {
		h.log.Error(line, "retired_row", id, "issue", issue, "reason", notice.Reason, "claim", notice.Claim)
	})
	return nil
}

func settleOldEscalation(ctx context.Context, tx pgx.Tx, records record.Store, issue string, notice record.ControllerNotice, key string, now time.Time) error {
	for _, target := range [...]intake.EscalationTarget{intake.EscalationParent, intake.EscalationPerson} {
		routed, err := records.Processed(ctx, tx, record.RoutedEscalationReceiptPrefix+string(target), key)
		if err != nil || routed {
			return err
		}
	}
	standing, err := records.Issue(ctx, tx, issue)
	if err != nil || standing == nil {
		return err
	}
	words := notice.Escalation
	if words == "" {
		words = notice.Reason
	}
	req := escalation.Request{
		Issue: standing, To: intake.EscalationPerson, Reason: words,
		RequestID: "retired-controller:" + key, Task: notice.Summary,
	}
	if owner, ok := notice.Claim.IssueKey(); ok && owner == issue {
		req.By = notice.Claim
	}
	if standing.Parent != nil && !claim.IsTreeRoot(standing.Key, standing.Tree) {
		req.To = intake.EscalationParent
	}
	_, refusal, err := escalation.Route(ctx, tx, records, req, now)
	if err == nil && refusal != nil && req.To == intake.EscalationParent && refusal.Code == "INVALID_ESCALATION_TARGET" {
		req.To = intake.EscalationPerson
		_, refusal, err = escalation.Route(ctx, tx, records, req, now)
	}
	if err == nil && refusal != nil && req.To == intake.EscalationPerson && refusal.Code == "INVALID_ESCALATION_REASON" {
		req.Reason = storetext.FarSideError(words)
		// The ask limit includes the whole question, not only the reason.
		req.Task = storetext.FarSideError(req.Task)
		_, refusal, err = escalation.Route(ctx, tx, records, req, now)
	}
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("route the older escalation for %s: %s", issue, refusal.Code)
	}
	return nil
}

func legacyClosedCheckResult(issue, reason string) (check, result string) {
	detail, ok := strings.CutPrefix(reason, issue+" closed on its checks, and check ")
	if !ok {
		return "", ""
	}
	detail, ok = strings.CutSuffix(detail, ". Legion opens and reopens nothing for it. Route the fail as you route any defect.")
	const separator = " then recorded a fail: result "
	sep := strings.LastIndex(detail, separator)
	if !ok || sep < 0 {
		return "", ""
	}
	return detail[:sep], detail[sep+len(separator):]
}

const controllerWithdrawalBatch = 100

type controllerNoticeWithdrawer interface {
	CanWithdraw() bool
	Withdraw(context.Context, string, []string) error
}

// withdrawRetiredControllerNotices retries a failed batch at the next sweep. The
// listener can reject a former deployment's credential or fail independently of
// the daemon. Neither case prevents startup or delivery of ordinary messages.
func (r *outbox) withdrawRetiredControllerNotices(ctx context.Context) {
	sender, ok := r.notices.(controllerNoticeWithdrawer)
	if !ok || !sender.CanWithdraw() || r.dispatchProject == "" || r.project == "" {
		return
	}
	role := string(claim.ControllerToken(r.project))
	for {
		keys, err := store.PendingControllerWithdrawals(ctx, r.pool, r.dispatchProject, retiredControllerNoticeKinds, r.now().UTC(), controllerWithdrawalBatch)
		if err == nil && len(keys) == 0 {
			return
		}
		if err == nil {
			err = sender.Withdraw(ctx, role, keys)
		}
		if err == nil {
			err = store.MarkControllerWithdrawn(ctx, r.pool, keys)
		}
		if err != nil {
			if ctx.Err() == nil {
				r.log.Warn("outbox: could not withdraw retired controller notices; will retry",
					"role", role, "error", err)
			}
			return
		}
		if len(keys) < controllerWithdrawalBatch {
			return
		}
	}
}

// Converting held todos before the lanes start leaves no commit that can make an
// unjudged placeholder publishable on rollback.
func (r *outbox) settleHeldControllerTodos(ctx context.Context) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for {
			row, _, err := record.HeldTodoWake(ctx, tx, r.dispatchProject)
			if err != nil || row.ID == 0 {
				return err
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				return err
			}
			controller, ok := payload.(record.ControllerNotice)
			if !ok {
				return fmt.Errorf("held controller todo row %d decoded as %T", row.ID, payload)
			}
			if controller.Kind != record.TodoNotice {
				return fmt.Errorf("held controller todo row %d carries notice kind %s", row.ID, controller.Kind)
			}
			finished, err := r.records.DropOutboxRow(ctx, tx, row)
			if err != nil {
				return err
			}
			if !finished {
				return fmt.Errorf("converted held controller todo row %d was not finished", row.ID)
			}
		}
	})
}

type controllerNoticeDeadLetters struct {
	project string
	log     *slog.Logger
	renames ghrepo.Renames
	records record.Store
}

func (h controllerNoticeDeadLetters) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	letter, ok := fact.(intake.ControllerNoticeDeadLetter)
	if !ok {
		return intake.Result{}, nil
	}
	id, _, ok := record.ParseOutboxKey(letter.Key)
	if !ok {
		return intake.Result{}, nil
	}
	// A dead letter contains text for the sender, not the notice. The full, time-bearing key
	// must identify a publish of this project, since restored stores can reuse an outbox ID.
	var issue string
	var payload []byte
	err := tx.QueryRow(ctx, `select issue, payload from published_controller_notices
		where project = $1 and id = $2 and payload->>'key' = $3`, h.project, id, letter.Key).Scan(&issue, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return intake.Result{}, nil
	}
	if err != nil {
		return intake.Result{}, fmt.Errorf("read the controller publish for %s: %w", letter.Key, err)
	}
	var original markedNotice
	if err := json.Unmarshal(payload, &original); err != nil {
		return intake.Result{}, fmt.Errorf("decode the controller publish for %s: %w", letter.Key, err)
	}
	notice := record.ControllerNotice(original.Notice)
	if !isRetiredControllerNotice(notice.Kind) {
		return intake.Result{}, nil
	}
	if retiredNoticeHasEffect(notice) {
		err = h.settle(ctx, tx, issue, notice, id, letter.Key, time.Now().UTC())
	}
	if err == nil {
		pg.OnCommit(ctx, func() {
			h.log.Info("controller delivery report matched a retired notice", "issue", issue, "kind", notice.Kind, "key", letter.Key)
		})
	}
	return intake.Result{}, err
}
