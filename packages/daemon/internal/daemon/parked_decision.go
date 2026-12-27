package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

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

func (r *outbox) settleTold(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if payload.CatchUp == nil || payload.CatchUp.Kept == nil {
		return nil
	}
	root := row.Issue
	_, key := payload.Published(row.ID)
	return r.writeSettlement(ctx, root, row.ID, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || !told {
			return err
		}
		if unread, err := r.records.Processed(ctx, tx, record.KeptUnreadSource, key); err != nil || unread {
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
	})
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

func (r *outbox) unreadKept(ctx context.Context, reported reportedNotice, reason string) error {
	source, _, _, ok := record.ParseOutboxKey(reported.key)
	if !ok {
		return fmt.Errorf("owe again what the catch-up of %s named: its key %q names no outbox row", reported.issue, reported.key)
	}
	engine, err := r.workflowEngine()
	if err != nil {
		return err
	}
	key, named := record.OutboxKey(source), *reported.notice.CatchUp.Kept
	return r.writeSettlement(ctx, reported.issue, source, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := r.records.MarkProcessed(ctx, tx, record.KeptUnreadSource, key); err != nil {
			return err
		}
		stored, err := r.records.Issue(ctx, tx, reported.issue)
		if err != nil || stored == nil {
			return err
		}
		trees := []string{stored.Tree}
		for _, mark := range named.Decisions {
			owner, err := r.records.Issue(ctx, tx, mark.Issue)
			if err != nil {
				return err
			}
			if owner == nil {
				continue
			}
			if err := r.records.AddParkedDecision(ctx, tx, mark.Parked()); err != nil {
				return err
			}
			if !slices.Contains(trees, owner.Tree) {
				trees = append(trees, owner.Tree)
			}
		}
		withheld, err := r.records.Processed(ctx, tx, record.KeptApprovalWithheldSource, key)
		if err != nil {
			return err
		}
		stands, err := engine.KeptApprovalStands(ctx, tx, stored.Tree, named.KeptApproval)
		if err != nil {
			return err
		}
		if stands && !withheld {
			if err := r.records.OweApprovalAgain(ctx, tx, stored.Tree, named.KeptApproval); err != nil {
				return err
			}
		}
		owed, err := r.treesStillOwed(ctx, tx, engine, trees)
		if err != nil || len(owed) == 0 || reason == listenerwire.ReasonRecipientRefused {
			return err
		}
		return engine.CatchUpTheTreesOwed(ctx, tx, owed, r.now().UTC())
	})
}

func (r *outbox) treesStillOwed(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, trees []string) ([]string, error) {
	var owed []string
	for _, tree := range trees {
		root, err := r.records.Issue(ctx, tx, tree)
		if err != nil {
			return nil, err
		}
		if root == nil {
			continue
		}
		task, _, err := engine.ParkedDecisionTask(ctx, tx, *root)
		if err != nil {
			return nil, err
		}
		if task != "" {
			owed = append(owed, tree)
		}
	}
	return owed, nil
}
