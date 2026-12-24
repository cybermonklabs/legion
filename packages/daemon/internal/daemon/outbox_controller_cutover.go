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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/escalation"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var retiredControllerNoticeKinds = []string{
	string(record.TickNotice), string(record.TriageNotice), string(record.TodoNotice), string(record.SlotFreeNotice),
	string(record.ProjectPausedNotice), string(record.ProjectResumedNotice), "worker-died",
	string(record.ArchitectStalledNotice), string(record.IntakeGaveUpNotice), string(record.ProviderErrorsNotice),
	string(record.MemoryGuardKillNotice), string(record.CoreObligationControllerNotice),
	string(record.UpdateStalledNotice), string(record.PodWaitHeldNotice), string(record.WorkspaceKeptNotice),
	string(record.WorkspaceTakenNotice), string(record.WorkspaceNoReaderNotice),
	"held", string(record.ArchitectEscalationNotice), string(record.ParkedDecisionNotice),
	string(record.AgentQuestionNotice), string(record.AgentDecisionNotice),
}

func isRetiredControllerNotice(kind record.NoticeKind) bool {
	return slices.Contains(retiredControllerNoticeKinds, string(kind))
}

var errRetiredControllerNoticeSettled = errors.New("the retired controller copy no longer needs a finish")

func (r *outbox) convertQueuedControllerNotice(ctx context.Context, row record.OutboxRow, notice record.ControllerNotice) (bool, error) {
	if !isRetiredControllerNotice(notice.Kind) {
		return false, nil
	}
	observed, workspace := noReaderNoticeRow(row.ID, record.Notice(notice))
	if !workspace && !retiredNoticeHasEffect(notice) {
		return true, nil
	}
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	var parent claim.Token
	if isOldEscalation(notice) {
		var err error
		parent, err = oldEscalationParent(ctx, r.pool, r.dispatch, r.dispatchProject, row.Issue, key)
		if err != nil {
			return true, err
		}
	}
	h := controllerNoticeDeadLetters{project: r.dispatchProject, log: r.log, records: r.records}
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if workspace {
			if _, err := store.EndNoReaderNoticeTx(ctx, tx, store.NoReaderController, observed,
				"not delivered: the controller copy is retired", r.now().UTC()); err != nil {
				return err
			}
		} else if err := h.settle(ctx, tx, row.Issue, notice, parent, row.ID, key, r.now()); err != nil {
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
	if isOldEscalation(notice) {
		return true
	}
	switch notice.Kind {
	case record.ArchitectStalledNotice:
		return strings.HasPrefix(notice.Reason, record.ArchitectTookNothing.Words()+": ") ||
			strings.HasPrefix(notice.Reason, record.ArchitectClaimUnreachable.Words()+": ")
	case record.ProviderErrorsNotice, record.MemoryGuardKillNotice, record.UpdateStalledNotice, record.PodWaitHeldNotice,
		record.CoreObligationControllerNotice, record.IntakeGaveUpNotice:
		return true
	default:
		return false
	}
}

func (h controllerNoticeDeadLetters) settle(ctx context.Context, tx pgx.Tx, issue string, notice record.ControllerNotice, parent claim.Token, id int64, key string, now time.Time) error {
	records := h.records
	fresh, err := records.MarkProcessed(ctx, tx, "retired-controller-notice", h.project+"/"+key)
	if err != nil || !fresh {
		return err
	}
	var line string
	switch notice.Kind {
	case "held", record.ArchitectEscalationNotice:
		return h.settleOldEscalation(ctx, tx, issue, notice, parent, key, now)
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
			if err := intake.QueueGivenUpNoticeThrough(ctx, tx, given, now, records.Enqueue); err != nil {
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

const controllerWithdrawalBatch = 100

type controllerNoticeWithdrawer interface {
	CanWithdraw() bool
	Withdraw(context.Context, string, []string) error
}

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

func (r *outbox) settleHeldControllerTodos(ctx context.Context) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for {
			row, err := record.HeldTodoWake(ctx, tx, r.dispatchProject)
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
				return fmt.Errorf("held controller todo row %d was not finished", row.ID)
			}
		}
	})
}

type controllerNoticeDeadLetters struct {
	project string
	log     *slog.Logger
	records record.Store
}

type controllerNoticeReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readRetiredControllerNotice(ctx context.Context, db controllerNoticeReader, project, key string, id int64) (string, record.ControllerNotice, error) {
	var issue string
	var payload []byte
	err := db.QueryRow(ctx, `select issue, payload from published_controller_notices
		where project = $1 and id = $2 and payload->>'key' = $3`, project, id, key).Scan(&issue, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", record.ControllerNotice{}, nil
	}
	if err != nil {
		return "", record.ControllerNotice{}, fmt.Errorf("read the controller publish for %s: %w", key, err)
	}
	var original markedNotice
	if err := json.Unmarshal(payload, &original); err != nil {
		return "", record.ControllerNotice{}, fmt.Errorf("decode the controller publish for %s: %w", key, err)
	}
	return issue, record.ControllerNotice(original.Notice), nil
}

func (w *workflowRuntime) prepareControllerNoticeDeadLetter(ctx context.Context, letter intake.ControllerNoticeDeadLetter) (intake.ControllerNoticeDeadLetter, error) {
	id, createdAt, ok := record.ParseOutboxKey(letter.Key)
	if !ok || createdAt.IsZero() {
		return letter, nil
	}
	issue, notice, err := readRetiredControllerNotice(ctx, w.pool, w.dispatchProject, letter.Key, id)
	if err != nil || !isOldEscalation(notice) {
		return letter, err
	}
	letter.EscalationIssue = issue
	letter.EscalationParent, err = oldEscalationParent(ctx, w.pool, w.dispatch, w.dispatchProject, issue, letter.Key)
	return letter, err
}

func isOldEscalation(notice record.ControllerNotice) bool {
	return notice.Kind == record.ArchitectEscalationNotice ||
		notice.Kind == "held" && notice.Reason == string(record.HoldEscalated)
}

func oldEscalationAccountedFor(ctx context.Context, db controllerNoticeReader, project, key string) (bool, error) {
	var accounted bool
	err := db.QueryRow(ctx, `select exists (
		select 1 from processed_events where
			(source = 'retired-controller-notice' and event_id = $1)
			or (source in ($2, $3) and event_id = $4)
	)`, project+"/"+key, record.RoutedEscalationReceiptPrefix+"parent", record.RoutedEscalationReceiptPrefix+"person", key).Scan(&accounted)
	return accounted, err
}

func oldEscalationParent(ctx context.Context, db controllerNoticeReader, board dispatch.Client, project, issue, key string) (claim.Token, error) {
	if accounted, err := oldEscalationAccountedFor(ctx, db, project, key); err != nil || accounted {
		return "", err
	}
	custody := escalation.ResolveParent(ctx, board, project, issue)
	if custody.Err != nil {
		return "", fmt.Errorf("read the parent of an old escalation from %s: %w", issue, custody.Err)
	}
	return custody.Claim, nil
}

func (h controllerNoticeDeadLetters) settleOldEscalation(ctx context.Context, tx pgx.Tx, issue string, notice record.ControllerNotice, parent claim.Token, key string, now time.Time) error {
	for _, target := range [...]string{"parent", "person"} {
		routed, err := h.records.Processed(ctx, tx, record.RoutedEscalationReceiptPrefix+target, key)
		if err != nil || routed {
			return err
		}
	}
	if parent == "" {
		pg.OnCommit(ctx, func() {
			h.log.Info("outbox: an old escalation finished without an eligible immediate parent", "issue", issue, "key", key)
		})
		return nil
	}
	words := notice.Reason
	if notice.Kind == "held" {
		words = notice.Escalation
	}
	row, err := record.NewOutboxRow(issue, record.Notice{
		Kind: record.ParentEscalationNotice, Role: claim.RoleArchitect, Claim: parent,
		Phase: notice.Phase, Summary: notice.Summary,
		Reason: fmt.Sprintf("The architect of %s escalated a hold. %s", issue, words),
	}, now)
	if err != nil {
		return err
	}
	return h.records.Enqueue(ctx, tx, row)
}

func (h controllerNoticeDeadLetters) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	letter, ok := fact.(intake.ControllerNoticeDeadLetter)
	if !ok {
		return intake.Result{}, nil
	}
	id, createdAt, ok := record.ParseOutboxKey(letter.Key)
	if !ok {
		return intake.Result{}, nil
	}
	issue, notice, err := readRetiredControllerNotice(ctx, tx, h.project, letter.Key, id)
	if err != nil || issue == "" {
		return intake.Result{}, err
	}
	if !isRetiredControllerNotice(notice.Kind) {
		return intake.Result{}, nil
	}
	if isOldEscalation(notice) {
		if createdAt.IsZero() {
			return intake.Result{}, nil
		}
		if letter.EscalationIssue != issue {
			return intake.Result{}, fmt.Errorf("controller escalation report %s has no prepared custody for %s", letter.Key, issue)
		}
	}
	if retiredNoticeHasEffect(notice) {
		err = h.settle(ctx, tx, issue, notice, letter.EscalationParent, id, letter.Key, time.Now().UTC())
	}
	if err == nil {
		pg.OnCommit(ctx, func() {
			h.log.Info("controller delivery report matched a retired notice", "issue", issue, "kind", notice.Kind, "key", letter.Key)
		})
	}
	return intake.Result{}, err
}
