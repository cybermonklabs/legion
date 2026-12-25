package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const parkedDecisionSource = "parked-decision"

func keptJSON(kept *record.KeptDecisions) ([]byte, error) {
	if kept == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, fmt.Errorf("encode the decisions a start's task names: %w", err)
	}
	return encoded, nil
}

func (r *outbox) parkDecision(ctx context.Context, issue, root string, notice record.Notice, key string, row int64) error {
	decision, ok := record.SpecDecision(notice.Kind)
	if !ok {
		return nil
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "root", root, "key", key}
	now := r.now().UTC()
	outcome, fresh, recorded, replaced := record.RelayNone, false, false, false
	var superseded *workflow.Supersession
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		pg.OnCommit(ctx, func() {
			switch {
			case !fresh:
				r.log.Info("outbox parked decision handled before under this key", args...)
			case !recorded:
				r.log.Info("outbox parked decision not relayed: its root has no record", args...)
			case superseded != nil && superseded.By == nil:
				r.log.Info("outbox parked decision not relayed: the gate no longer holds the approval it reports",
					append(args, "version", notice.Version)...)
			case superseded != nil:
				r.log.Info("outbox parked decision not relayed: the person's approval followed it",
					append(args, "version", notice.Version, "approved", superseded.By.Version)...)
			case replaced:
				r.log.Info("outbox parked decision not relayed: a newer changes request of its document replaced it", append(args, "ref", notice.Ref, "version", notice.Version)...)
			case outcome == record.RelaySent:
				r.log.Info("outbox parked decision sent to the controller", args...)
			case outcome == record.RelayKept:
				r.log.Info("outbox parked decision kept for its root's start, which waits for its slot", args...)
			case outcome == record.RelayNoPerson, outcome == record.RelayNoPersonWaiting:
				r.log.Info("outbox parked decision not relayed: it names no person", append(args, "ref", notice.Ref)...)
			case outcome == record.RelayNotParked:
				r.log.Info("outbox parked decision not relayed: its root is not parked", args...)
			default:
				r.log.Info("outbox parked decision not relayed: its tree hears it", args...)
			}
		})
		marked, err := r.records.MarkProcessed(ctx, tx, parkedDecisionSource, key)
		if err != nil || !marked {
			return err
		}
		fresh = true
		stored, err := r.records.Issue(ctx, tx, root)
		if err != nil || stored == nil {
			return err
		}
		recorded = true
		gates, err := r.records.GatesOf(ctx, tx, issue)
		if err != nil {
			return err
		}
		if superseded = workflow.NoticeSuperseded(gates, r.gatedSteps, issue, notice, decision); superseded != nil {
			return nil
		}
		if decision == record.DecisionDesignChangesRequested {
			if replaced = workflow.ChangesSuperseded(gates, issue, notice); replaced {
				return nil
			}
		}
		at := notice.Review.At
		if at.IsZero() {
			at = now
		}
		outcome, err = record.RelayParkedDecision(ctx, tx, r.records, issue, *stored, true,
			record.ParkedDecision{Ref: notice.Ref, Decision: decision, Actor: notice.Actor, At: at, Seq: notice.Review.Seq,
				Artifact: notice.Artifact, Version: notice.Version},
			notice, r.gatedSteps)
		return err
	}); err != nil {
		return fmt.Errorf("send the controller the decision %s carried on %s: %w", key, issue, err)
	}
	return nil
}

const keptPodControllerSource = "workspace-kept-controller"

func diskNotice(kind record.NoticeKind) bool {
	return kind == record.WorkspaceKeptNotice || kind == record.WorkspaceTakenNotice
}

func (r *outbox) tellControllerOfKeptPod(ctx context.Context, issue string, row int64, notice record.Notice, key string,
	architect claim.Token, why string) error {
	if !diskNotice(notice.Kind) {
		return nil
	}
	copied, err := record.NewOutboxRow(issue, record.ControllerNotice(notice), r.now().UTC())
	if err != nil {
		return fmt.Errorf("the controller's copy of the %s notice of %s is a row the outbox refuses: %w", notice.Kind, issue, err)
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "architect", architect, "because", why, "key", key}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, keptPodControllerSource, key)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			if !fresh {
				r.log.Info("outbox disk notice handed to the controller before under this key", args...)
				return
			}
			r.log.Info("outbox disk notice sent to the controller: no architect will hear it", args...)
		})
		if !fresh {
			return nil
		}
		return r.records.Enqueue(ctx, tx, copied)
	}); err != nil {
		return fmt.Errorf("send the controller the %s notice of %s: %w", notice.Kind, issue, err)
	}
	return nil
}

const unheardTellingSource = "refresh-held-unheard"

type tellingRow struct {
	row    record.OutboxRow
	retain bool
}

func (r *outbox) writeUnheardTelling(ctx context.Context, issue string, row int64, notice record.Notice, key string,
	architect claim.Token, why string, own *tellingRow) error {
	if notice.Kind != record.RefreshHeldNotice {
		return nil
	}
	held, _, err := claim.ResolveSlot(r.project, issue, notice.Role, notice.Claim)
	if err != nil {
		return fmt.Errorf("the held claim of the %s notice of %s: %w", notice.Kind, issue, err)
	}
	args := []any{"row", row, "issue", issue, "role", notice.Role, "claim", held, "architect", architect, "because", why, "key", key}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		settled, err := r.settleRefreshFamily(ctx, tx, issue, key, own, own == nil || !own.retain)
		if err != nil || settled {
			return err
		}
		fresh, err := r.records.MarkProcessed(ctx, tx, unheardTellingSource, key)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			if !fresh {
				r.log.Debug("outbox refresh-held telling written on its issue before under this key", args...)
				return
			}
			r.log.Info("outbox refresh-held telling written on its issue and sent to the alert route: its architect did not take it", args...)
		})
		if !fresh {
			return nil
		}
		root, err := r.heldIsRoot(ctx, tx, held, notice.Role, issue)
		if err != nil {
			return err
		}
		words := unheardTellingWords(notice.Reason, architect, why, heldOperatorActs(held, root))
		now := r.now().UTC()
		for _, payload := range []record.OutboxPayload{record.MessagePost{Body: words}, record.ControllerNotice{Kind: record.RefreshHeldAlertNotice,
			Role: notice.Role, Claim: notice.Claim, Reason: words, HeldSince: notice.HeldSince}} {
			written, err := record.NewOutboxRow(issue, payload, now)
			if err != nil {
				return fmt.Errorf("the %s row of the telling is one the outbox refuses: %w", payload.OutboxKind(), err)
			}
			if err := r.records.Enqueue(ctx, tx, written); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("write the %s notice of %s on the issue and alert it: %w", notice.Kind, issue, err)
	}
	return nil
}

const acceptedTellingSource = "refresh-held-accepted"
const terminalTellingSource = "refresh-held-terminal"

func refreshTellingOf(row record.OutboxRow) (record.Notice, string, error) {
	if row.Kind != record.OutboxKindNotice {
		return record.Notice{}, "", nil
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return record.Notice{}, "", err
	}
	notice, ok := payload.(record.Notice)
	if !ok || notice.Kind != record.RefreshHeldNotice {
		return record.Notice{}, "", nil
	}
	_, key := notice.Published(row.ID)
	return notice, key, nil
}

func (r *outbox) settleRefreshFamily(ctx context.Context, tx pgx.Tx, issue, key string, own *tellingRow, terminal bool) (bool, error) {
	source, _, ok := record.ParseOutboxKey(key)
	if !ok {
		return false, fmt.Errorf("the refresh-held telling has invalid key %q", key)
	}
	if err := record.LockRefreshTelling(ctx, tx, key); err != nil {
		return false, err
	}
	rows, err := record.RefreshTellingRows(ctx, tx, issue, source)
	if err != nil {
		return false, err
	}
	if own != nil {
		if _, err := record.RoleNoticeAccepted(ctx, tx, own.row); err != nil {
			if errors.Is(err, record.ErrOutboxLeaseLost) {
				return false, wait.Routine(wait.Errorf("the refresh-held telling is another run's: %w", err))
			}
			return false, err
		}
	}
	accepted, err := r.records.Processed(ctx, tx, acceptedTellingSource, key)
	if err != nil {
		return false, err
	}
	for _, member := range rows {
		row := member.Row
		_, owed := r.owedNotice(row)
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return false, err
		}
		accepted = accepted || member.Accepted || owed
	}
	if accepted {
		if _, err := r.records.MarkProcessed(ctx, tx, acceptedTellingSource, key); err != nil {
			return false, err
		}
	}
	ended, err := r.records.Processed(ctx, tx, terminalTellingSource, key)
	if err != nil {
		return false, err
	}
	if !accepted && !ended && !terminal {
		return false, nil
	}
	if terminal && !accepted && !ended {
		if _, err := r.records.MarkProcessed(ctx, tx, terminalTellingSource, key); err != nil {
			return false, err
		}
	}
	if accepted && own != nil {
		pg.OnCommit(ctx, func() {
			r.log.Info("outbox refresh-held telling settled under its recorded acceptance",
				"row", own.row.ID, "issue", own.row.Issue)
		})
	}
	if own != nil {
		if err := r.records.FinishLeasedOutbox(ctx, tx, own.row.ID, own.row.LeaseToken); err != nil {
			return false, err
		}
	}
	if err := record.RetireRefreshTelling(ctx, tx, issue, source, r.now().UTC()); err != nil {
		return false, err
	}
	return accepted || ended, nil
}

func (r *outbox) finishTakenTelling(ctx context.Context, row record.OutboxRow) (bool, error) {
	_, key, err := refreshTellingOf(row)
	if err != nil {
		return false, err
	}
	var settled bool
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		settled, err = r.settleRefreshFamily(ctx, tx, row.Issue, key, &tellingRow{row: row, retain: true}, false)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("read whether the architect of %s took its %s notice: %w", row.Issue, record.RefreshHeldNotice, err)
	}
	return settled, nil
}

func (r *outbox) publishRefreshTelling(ctx context.Context, row record.OutboxRow, topic, message string, payload any, key string) (string, bool, error) {
	if err := r.heldBack(ctx, topic, key); err != nil {
		return "", false, err
	}
	message, payload, key, err := r.firstPublish(ctx, row, message, payload, key)
	if err != nil {
		return "", true, err
	}
	if before, sent := r.sentBefore(ctx, row); sent {
		return before.holder, false, nil
	}
	_, telling, err := refreshTellingOf(row)
	if err != nil {
		return "", true, err
	}
	var holder string
	var published error
	var settled bool
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		settled, err = r.settleRefreshFamily(ctx, tx, row.Issue, telling, &tellingRow{row: row, retain: true}, false)
		if err != nil || settled {
			return err
		}
		holder, published = r.notices.Publish(ctx, topic, message, payload, key)
		if published == nil {
			r.recordRoleNotice(ctx, row, topic, message, holder, false, payload, key, nil)
			_, err = r.records.MarkProcessed(ctx, tx, acceptedTellingSource, telling)
			return err
		}
		return nil
	})
	if err != nil {
		return "", true, err
	}
	return holder, settled, published
}

func (r *outbox) heldIsRoot(ctx context.Context, tx pgx.Tx, held claim.Token, role claim.Role, issue string) (bool, error) {
	if view := r.supervisedClaim(held); view.State != "" {
		return claim.IsTreeArchitect(view.Role, view.Issue, view.Tree), nil
	}
	recorded, err := r.records.Issue(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	return recorded != nil && claim.IsTreeArchitect(role, issue, recorded.Tree), nil
}

func unheardTellingWords(reason string, architect claim.Token, why string, acts []string) string {
	took := "No architect that owns this issue took this notice."
	if architect != "" {
		took = "The architect that owns this issue (" + string(architect) + ") did not take this notice."
	}
	return reason + "\n\n" + took + " Reason: " + why + ".\n\n" +
		"The operator of the daemon can end the hold. Do one of these:\n\n- " + strings.Join(acts, "\n- ")
}

func (r *outbox) settleKept(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, gave bool) error {
	if payload.Kept == nil {
		return nil
	}
	root := payload.Tree
	token, err := claim.NewToken(r.project, root, claim.RoleArchitect)
	if err != nil {
		return fmt.Errorf("derive the architect of %s: %w", root, err)
	}
	view, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return err
	}
	held := view.Claim
	if gave || slices.Contains(held.DeliveredRows, row.ID) {
		return nil
	}
	r.log.Info("outbox start finished without giving its claim the task; the decisions it named are handed over", "row", row.ID,
		"root", root, "generation", payload.Generation, "launch", held.Generation)
	return r.handOverKept(ctx, root, row.ID)
}

func (r *outbox) handOverKept(ctx context.Context, root string, row int64) error {
	return r.writeSettlement(ctx, root, row, func(ctx context.Context, tx pgx.Tx) error {
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.HandOverKept(ctx, tx, row, r.now().UTC())
	})
}

func (r *outbox) workflowEngine() (*workflow.Engine, error) {
	if r.engine == nil {
		return nil, errors.New("the outbox holds no workflow engine, so it writes no hand-over's catch-up")
	}
	return r.engine, nil
}

func (r *outbox) writeSettlement(ctx context.Context, root string, row int64, write func(context.Context, pgx.Tx) error) error {
	if err := r.settleUnderFacts(ctx, write); err != nil {
		return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", row, root, err)
	}
	return nil
}

func (r *outbox) settleUnderFacts(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
	if err := store.TransactScoped(ctx, r.pool, "write a settlement", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return write(ctx, tx)
	}); err != nil {
		return err
	}
	return nil
}

func (r *outbox) toldKept(ctx context.Context, root, key string) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.MarkProcessed(ctx, tx, record.KeptToldSource, key)
		return err
	}); err != nil {
		return fmt.Errorf("record that the catch-up of %s told the decisions it named: %w", root, err)
	}
	return nil
}

func (r *outbox) withheldKept(ctx context.Context, root, key string) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || told {
			return err
		}
		_, err = r.records.MarkProcessed(ctx, tx, record.KeptApprovalWithheldSource, key)
		return err
	}); err != nil {
		return fmt.Errorf("record that the catch-up of %s withholds the kept approval it claims: %w", root, err)
	}
	return nil
}

func (r *outbox) settleTold(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if payload.CatchUp == nil || payload.CatchUp.Kept == nil {
		return nil
	}
	root := row.Issue
	_, key := payload.Published(row.ID)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || !told {
			return err
		}
		tree, err := r.treeOfIssue(ctx, tx, root)
		if err != nil {
			return err
		}
		named := *payload.CatchUp.Kept
		withheld, err := r.records.Processed(ctx, tx, record.KeptApprovalWithheldSource, key)
		if err != nil {
			return err
		}
		if withheld {
			named.KeptApproval = record.KeptApproval{}
		}
		if err := r.records.ForgetKeptDecisions(ctx, tx, tree, named, row.ID); err != nil || !withheld {
			return err
		}
		_, err = r.records.ReleaseKeptClaims(ctx, tx, row.ID)
		return err
	}); err != nil {
		return fmt.Errorf("tell the decisions the catch-up of %s named: %w", root, err)
	}
	return nil
}

func (r *outbox) treeOfIssue(ctx context.Context, tx pgx.Tx, issue string) (string, error) {
	stored, err := r.records.Issue(ctx, tx, issue)
	if err != nil || stored == nil {
		return issue, err
	}
	return stored.Tree, nil
}

func (r *outbox) supersededKept(ctx context.Context, root string, row int64, key string) error {
	return r.writeSettlement(ctx, root, row, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || told {
			return err
		}
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.HandOverKept(ctx, tx, row, r.now().UTC())
	})
}

func (r *outbox) spentKept(ctx context.Context, root string, claims int64, key string) error {
	return r.writeSettlement(ctx, root, claims, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || told {
			return err
		}
		if claims != 0 {
			engine, err := r.workflowEngine()
			if err != nil {
				return err
			}
			return engine.HandOverKept(ctx, tx, claims, r.now().UTC())
		}
		tree, err := r.treeOfIssue(ctx, tx, root)
		if err != nil {
			return err
		}
		decisions, approval, err := r.records.UnclaimedKept(ctx, tx, tree)
		if err != nil || len(decisions) == 0 && approval.Approved == 0 {
			return err
		}
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.CatchUpTheTreesOwed(ctx, tx, []string{tree}, r.now().UTC())
	})
}
