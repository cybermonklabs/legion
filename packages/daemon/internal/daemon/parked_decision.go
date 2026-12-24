package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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

// parkDecisionIn hands the person's spec decision a notice reports to the one rule for a decision
// It marks key processed in the caller's settlement transaction, after the settlement has locked
// the kept decisions before its logical key. Its commit hook wakes the notice's lane. It does
func (r *outbox) parkDecisionIn(ctx context.Context, tx pgx.Tx, issue, root string, notice record.Notice, key string, row int64) error {
	decision, ok := record.SpecDecision(notice.Kind)
	if !ok {
		return nil
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "root", root, "key", key}
	now := r.now().UTC()
	outcome, fresh, recorded, replaced := record.RelayNone, false, false, false
	var superseded *workflow.Supersession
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
	// The decision is kept at Dispatch's mark of the review it reports (record.Notice.Review),
	// so a later approval is weighed against it by Dispatch's order and not by this clock;
	// this clock places it only where the notice carries no time of the review (one an
	// earlier release queued, or a Dispatch event that gave none). It is kept with the
	// document reviewed and its version (record.Notice.Artifact and Version), as its relay
	// carries them, so the kept decision and the relay are asked the same question of the
	// same review.
	at := notice.Review.At
	if at.IsZero() {
		at = now
	}
	outcome, err = record.RelayParkedDecision(ctx, tx, r.records, issue, *stored, true,
		record.ParkedDecision{Ref: notice.Ref, Decision: decision, Actor: notice.Actor, At: at, Seq: notice.Review.Seq,
			Artifact: notice.Artifact, Version: notice.Version},
		notice, r.gatedSteps)
	return err
}

const keptPodControllerSource = "workspace-kept-controller"

func diskNotice(kind record.NoticeKind) bool {
	return kind == record.WorkspaceKeptNotice || kind == record.WorkspaceTakenNotice
}

// tellControllerOfKeptPodIn hands a notice of an issue pod's disk (diskNotice) whose owning
// architect will not hold its role again, for why, to the project's controller. The daemon counts
// a kept pod told when it queues the notice (store's recordDecline), and keeps the pod until a read
// finds it clean. A workspace-taken notice is the one word of a disk that is gone, so neither may
// finish with nobody told: the controller gets a notice of its own with the notice's words
// It does nothing for a kind that is no disk notice, as parkDecisionIn does nothing for a kind that
func (r *outbox) tellControllerOfKeptPodIn(ctx context.Context, tx pgx.Tx, issue string, row int64, notice record.Notice, key string,
	architect claim.Token, why string) error {
	if !diskNotice(notice.Kind) {
		return nil
	}
	copied, err := record.NewOutboxRow(issue, record.ControllerNotice(notice), r.now().UTC())
	if err != nil {
		return fmt.Errorf("the controller's copy of the %s notice of %s is a row the outbox refuses: %w", notice.Kind, issue, err)
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "architect", architect, "because", why, "key", key}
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
}

// endUndeliveredNotice writes what a run of a notice row writes before the row finishes
// undelivered because nobody will hold its architect's role: a person's spec decision relayed to
// the controller and kept for the root, and a disk notice's copy for the controller. The relay's
// applicable kept-decision locks precede the logical key and leased row, matching a generation
// clear's decision-before-notice order. The relay, controller copy and logical end commit under
// the lease that ran the row; a deleted row or a lease another run holds writes none of them.
func (r *outbox) endUndeliveredNotice(ctx context.Context, row record.OutboxRow, root string, payload, notice record.Notice, key string,
	architect claim.Token, why string) error {
	_, spec := record.SpecDecision(payload.Kind)
	if !spec && !diskNotice(notice.Kind) {
		return nil
	}
	return r.leasedSettle(ctx, row, settleLocks{kept: spec}, func(ctx context.Context, tx pgx.Tx) error {
		state, err := record.NoticeSendState(ctx, tx, cmp.Or(payload.ResendOf, row.ID))
		if err != nil {
			return err
		}
		if state.Ended {
			return record.ErrNoticeEnded
		}
		if err := r.parkDecisionIn(ctx, tx, row.Issue, root, payload, key, row.ID); err != nil {
			return fmt.Errorf("send the controller the decision %s carried on %s: %w", key, row.Issue, err)
		}
		if err := r.tellControllerOfKeptPodIn(ctx, tx, row.Issue, row.ID, notice, key, architect, why); err != nil {
			return fmt.Errorf("send the controller the %s notice of %s: %w", notice.Kind, row.Issue, err)
		}
		return r.records.EndNotice(ctx, tx, row, r.clockNow())
	})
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
	_, key := payload.Published(row.ID)
	var told bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		told, err = r.records.Processed(ctx, tx, record.KeptToldSource, key)
		return err
	}); err != nil || !told {
		if err != nil {
			return fmt.Errorf("tell the decisions the catch-up of %s named: %w", row.Issue, err)
		}
		return nil
	}
	if err := r.leasedSettle(ctx, row, settleLocks{kept: true}, func(ctx context.Context, tx pgx.Tx) error {
		return r.settleToldIn(ctx, tx, row, payload)
	}); err != nil {
		return fmt.Errorf("tell the decisions the catch-up of %s named: %w", row.Issue, err)
	}
	return nil
}

// settleToldIn is settleTold's telling of a catch-up that names kept decisions, inside tx, which
// already holds the row under its lease: settleTold's (leasedSettle), or the finish of an ended
// catch-up that settles it beside its fenced end (finishEndedNotice). Its caller names the
// catch-up in its error.
func (r *outbox) settleToldIn(ctx context.Context, tx pgx.Tx, row record.OutboxRow, payload record.Notice) error {
	_, key := payload.Published(row.ID)
	told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
	if err != nil || !told {
		return err
	}
	tree, err := r.treeOfIssue(ctx, tx, row.Issue)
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
}

func (r *outbox) treeOfIssue(ctx context.Context, tx pgx.Tx, issue string) (string, error) {
	stored, err := r.records.Issue(ctx, tx, issue)
	if err != nil || stored == nil {
		return issue, err
	}
	return stored.Tree, nil
}

// supersededKeptIn hands what outbox row's catch-up named over to a fresh catch-up once a newer
// one has superseded it, so that it will never publish: the newer catch-up was composed from what
// over: settleTold tells it when the row finishes here. It runs inside tx, which holds the row
// under the lease that ran it behind the settlement's locks for a hand-over (leasedSettle,
// lockSettlement): the run of a superseded catch-up (deliverNotice), the finish of an ended
// catch-up (finishEndedNotice) and the re-hold of a superseded receipt timeout (reholdNotice).
func (r *outbox) supersededKeptIn(ctx context.Context, tx pgx.Tx, row int64, key string) error {
	told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
	if err != nil || told {
		return err
	}
	engine, err := r.workflowEngine()
	if err != nil {
		return err
	}
	return engine.HandOverKept(ctx, tx, row, r.now().UTC())
}

// spentKeptIn hands over what a catch-up named once its re-holds are spent (noticeReholdDelays):
// claims, when there is any. The caller holds fact serialization and the applicable kept-decision
// locks before its logical key. A telling already made hands nothing over: settleTold tells it.
func (r *outbox) spentKeptIn(ctx context.Context, tx pgx.Tx, root string, claims int64, key string) error {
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
}
