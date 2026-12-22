package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Some historical rows identify the condition only in their reason. Recognize
// the state-only variants explicitly so an unfamiliar reason keeps its evidence.
func retiredControllerNotice(notice record.ControllerNotice) (kind string, retired bool) {
	reason := notice.Reason
	switch notice.Kind {
	case record.TickNotice, record.TriageNotice, record.TodoNotice, record.SlotFreeNotice,
		record.ProjectPausedNotice, record.ProjectResumedNotice, "worker-died":
		return "", true
	case "held", record.ArchitectEscalationNotice:
		return "escalation", true
	case record.ClosedCheckFailedNotice, record.MergeUnreadNotice:
		return string(notice.Kind), true
	case record.ParkedDecisionNotice:
		return "stale-handover", notice.Decision == record.DecisionDesignApproved && strings.HasPrefix(reason, refusedHandoverPrefix)
	case record.IntakeGaveUpNotice, record.MemoryGuardKillNotice, record.ProviderErrorsNotice,
		record.WorkspaceNoReaderNotice, record.WorkspaceKeptNotice, record.WorkspaceTakenNotice:
		return string(notice.Kind), true
	case record.CoreObligationControllerNotice:
		return "core-obligation-config", true
	case record.ArchitectStalledNotice:
		switch {
		case strings.HasPrefix(reason, "the root is slow before its gate: "):
			return "", true
		case strings.HasPrefix(reason, "the architect took nothing: "):
			return "architect-took-nothing", true
		case strings.HasPrefix(reason, "the architect's claim cannot be reached: "):
			return "architect-unreachable", true
		}
	case record.PodWaitHeldNotice:
		switch {
		case strings.Contains(reason, " Only the update round of the pod ends this wait. ") ||
			strings.HasPrefix(reason, "Only the update round of the pod ends this wait. "):
			return "", true
		case strings.Contains(reason, "Resume or stop that claim. Then the daemon replaces or removes the pod"):
			return "idle-suspension-held", true
		case strings.Contains(reason, "The idle release of this deployment is off (idle_minutes: 0)"):
			return "idle-release-disabled", true
		case strings.Contains(reason, "No role runs in the pod, so the daemon keeps the pod and opens no update round for it."):
			return "idle-release-declined", true
		case strings.Contains(reason, "The daemon keeps the pod and opens no update round of it while that read stands."):
			return "update-workspace-declined", true
		}
	case record.UpdateStalledNotice:
		detail := strings.TrimPrefix(reason, "The bound of the update round is past. ")
		switch {
		case strings.HasPrefix(detail, "The claims of the issue record two pods. A replacement is in flight,") ||
			strings.HasPrefix(detail, "The pod replacement waits for a role's machine, which was deciding something"):
			return "", true
		case strings.HasPrefix(detail, "No claim of the issue records a process in the pod of the round."):
			return "update-no-process", true
		case strings.HasPrefix(detail, "The daemon cannot read the pod of the round from the runtime."):
			return "update-pod-unread", true
		case strings.HasPrefix(detail, "The pod replacement failed."):
			return "update-replacement-failed", true
		case strings.HasPrefix(detail, "A project's pause held pod ") && strings.Contains(detail, "The round kept the pod and its disk, and ended."):
			return "update-kept-after-pause", true
		case strings.HasSuffix(detail, "The round waits for a resume of one of these agents."):
			return "update-podless-suspended", true
		case strings.HasSuffix(detail, "The daemon does not replace the pod until a resume lifts each of these suspensions."):
			return "update-suspended", true
		}
	default:
		return "", false
	}
	return string(notice.Kind), true
}

func convertRetiredNotice(ctx context.Context, tx pgx.Tx, issue string, notice record.ControllerNotice,
	kind string, id int64, createdAt time.Time, key string,
) error {
	if kind == "" {
		return nil
	}
	records := record.NewStore()
	switch notice.Kind {
	case "held", record.ArchitectEscalationNotice:
		for _, target := range [...]intake.EscalationTarget{intake.EscalationParent, intake.EscalationPerson, intake.EscalationOperator} {
			routed, err := records.Processed(ctx, tx, record.RoutedEscalationReceiptPrefix+string(target), key)
			if err != nil || routed {
				return err
			}
		}
	case record.ClosedCheckFailedNotice:
		check, result := legacyClosedCheckResult(issue, notice.Reason)
		if result != "" {
			return workflow.EnqueueClosedCheckFailedAsk(ctx, tx, records, issue, check, result, createdAt)
		}
		return record.EnqueuePersonAsk(ctx, records, tx, issue, record.PersonAsk{
			Question: "Legion recorded a failed check after this issue closed. Is this a defect to fix?\n\n" + notice.Reason,
			Options:  []string{"Fix it in a new issue", "Not a defect"},
			Urgency:  "med",
			Episode:  "retired-closed-check:" + key,
		}, createdAt)
	case record.MergeUnreadNotice:
		pending, err := records.PendingMergeRead(ctx, tx, issue)
		// An old notice does not reopen a finished read or stand in for a later read.
		if err != nil || pending == nil || pending.ID >= id || pending.Read.Progress.State == "" {
			return err
		}
		return workflow.EnqueueMergeUnreadAsk(ctx, tx, records, *pending, createdAt)
	case record.ParkedDecisionNotice:
		return convertRefusedHandover(ctx, tx, records, issue, notice, createdAt)
	}
	if notice.Kind == record.IntakeGaveUpNotice {
		counted, err := record.IntakeGiveUpNoticeAlreadyCounted(ctx, tx, issue, id, notice.Count)
		if err != nil || counted {
			return err
		}
	}
	if notice.Kind == record.WorkspaceNoReaderNotice {
		if err := store.EndConvertedNoReaderNoticeTx(ctx, tx, id); err != nil {
			return err
		}
	}
	_, err := records.RecordOperatorFault(ctx, tx, record.OperatorFault{
		Kind: kind, Issue: issue, Dedupe: "retired-controller/" + key, NoticeRow: &id,
		Evidence: notice, OpenedAt: createdAt,
	}, notice.Reason != "")
	return err
}

func legacyClosedCheckResult(issue, reason string) (check, result string) {
	detail, ok := strings.CutPrefix(reason, issue+" closed on its checks, and check ")
	if !ok {
		return "", ""
	}
	detail, ok = strings.CutSuffix(detail, ". Legion opens and reopens nothing for it. Route the fail as you route any defect.")
	const separator = " then recorded a fail: result "
	sep := strings.LastIndex(detail, separator)
	if !ok || sep < 1 {
		return "", ""
	}
	return detail[:sep], detail[sep+len(separator):]
}

const refusedHandoverPrefix = "the approval, at Dispatch event "

func convertRefusedHandover(ctx context.Context, tx pgx.Tx, records record.Store, issue string, notice record.ControllerNotice, now time.Time) error {
	if notice.Root != issue {
		return fmt.Errorf("stale handover for %s names a different root %s", issue, notice.Root)
	}
	root, err := records.Issue(ctx, tx, issue)
	if err != nil || root == nil || root.Tree != issue {
		return err
	}
	status := root.DispatchStatus
	if status == "" {
		status = root.Status
	}
	if !dispatch.Parked(status) {
		return nil
	}
	approvalText, rest, _ := strings.Cut(strings.TrimPrefix(notice.Reason, refusedHandoverPrefix),
		", came before a change of "+issue+"'s status: its status changed after the approval, by event ")
	laterText, _, _ := strings.Cut(rest, ", so Legion did not queue "+issue+" as the person's handover; ")
	approval, approvalErr := strconv.ParseInt(approvalText, 10, 64)
	later, laterErr := strconv.ParseInt(laterText, 10, 64)
	if approvalErr != nil || laterErr != nil || approval <= 0 || later <= approval {
		return fmt.Errorf("read the approval and later status event of the stale handover for %s", issue)
	}
	return workflow.EnqueueStaleHandoverAsk(ctx, tx, records, issue, status, notice.Version, approval, later, now)
}

func (r *outbox) convertQueuedControllerNotice(ctx context.Context, row record.OutboxRow, notice record.ControllerNotice) (bool, error) {
	kind, retired := retiredControllerNotice(notice)
	if !retired || kind == "" {
		return retired, nil
	}
	if notice.Kind == record.WorkspaceNoReaderNotice {
		ctx = pg.InClass(ctx, pg.ClassFacts)
	}
	return true, store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		leased, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		if err != nil || !leased {
			return err
		}
		return convertRetiredNotice(ctx, tx, row.Issue, notice, kind, row.ID, row.CreatedAt, record.OutboxPublishKey(row.ID, row.CreatedAt))
	})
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
			if kind, retired := retiredControllerNotice(controller); !retired || kind != "" {
				return fmt.Errorf("held controller todo row %d does not settle without a fault", row.ID)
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
}

func (h controllerNoticeDeadLetters) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	letter, ok := fact.(intake.ControllerNoticeDeadLetter)
	if !ok {
		return intake.Result{}, nil
	}
	id, createdAt, ok := record.ParseOutboxKey(letter.Key)
	if !ok || createdAt.IsZero() {
		h.noteUnmatched(ctx, letter.Key, "the key does not identify a publication time")
		return intake.Result{}, nil
	}
	// A dead letter contains text for the sender, not the notice. The full, time-bearing key
	// must identify a publish of this project, since restored stores can reuse an outbox ID.
	var issue string
	var payload []byte
	err := tx.QueryRow(ctx, `select issue, payload from published_controller_notices
		where project = $1 and id = $2 and payload->>'key' = $3`, h.project, id, letter.Key).Scan(&issue, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		h.noteUnmatched(ctx, letter.Key, "no retained publication matches this project's full key")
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
	kind, handled := retiredControllerNotice(notice)
	if !handled {
		return intake.Result{}, nil
	}
	if err := convertRetiredNotice(ctx, tx, issue, notice, kind, id, createdAt, letter.Key); err != nil {
		return intake.Result{}, err
	}
	pg.OnCommit(ctx, func() {
		h.log.Info("controller delivery report matched a retired notice", "issue", issue, "kind", notice.Kind, "key", letter.Key)
	})
	return intake.Result{}, nil
}

func (h controllerNoticeDeadLetters) noteUnmatched(ctx context.Context, key, reason string) {
	pg.OnCommit(ctx, func() {
		h.log.Warn("could not match a controller delivery report", "project", h.project, "key", key, "reason", reason)
	})
}
