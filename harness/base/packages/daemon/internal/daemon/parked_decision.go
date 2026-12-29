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
	if err := store.TransactKept(ctx, r.pool, "write a settlement", write); err != nil {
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
		return record.MarkKeptTold(ctx, tx, r.records, key)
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
		stored, err := r.records.Issue(ctx, tx, root)
		if err != nil {
			return err
		}
		withheld, err := r.records.Processed(ctx, tx, record.KeptApprovalWithheldSource, key)
		if err != nil {
			return err
		}
		tree, named, earlierRun := root, *payload.CatchUp.Kept, false
		if stored != nil {
			tree, earlierRun = stored.Tree, payload.CatchUp.Generation < stored.TreeRun()
			withheld = withheld || !claim.IsTreeRoot(stored.Key, stored.Tree)
		}
		approval := named.KeptApproval
		if withheld || earlierRun {
			named.KeptApproval = record.KeptApproval{}
		}
		forgotten, err := r.records.ForgetKeptDecisions(ctx, tx, tree, named, row.ID)
		if err != nil {
			return err
		}
		if earlierRun && !withheld && approval.Approved > 0 {
			claimed, err := r.records.ForgetClaimedApproval(ctx, tx, root, approval, row.ID)
			if err != nil {
				return err
			}
			if claimed {
				forgotten.KeptApproval = approval
			}
		}
		if err := record.MarkKeptForgotten(ctx, tx, r.records, root, key, payload.CatchUp.Generation, forgotten); err != nil {
			return err
		}
		if withheld {
			if _, err := r.records.ReleaseKeptClaims(ctx, tx, row.ID); err != nil {
				return err
			}
		}
		if approval.Approved == 0 || tree != root {
			return nil
		}
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.CatchUpOnTheNextApproval(ctx, tx, tree, approval.Step, r.now().UTC())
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
		decisions, approvals, err := r.records.UnclaimedKept(ctx, tx, tree)
		if err != nil || len(decisions) == 0 && len(approvals) == 0 {
			return err
		}
		engine, err := r.workflowEngine()
		if err != nil {
			return err
		}
		return engine.CatchUpTheTreesOwed(ctx, tx, []string{tree}, r.now().UTC())
	})
}

func (r *outbox) endedUnread(ctx context.Context, row record.OutboxRow, notice record.Notice) (bool, error) {
	if notice.CatchUp.Kept == nil {
		return false, nil
	}
	_, key := notice.Published(row.ID)
	return store.ReadOnly(ctx, r.pool, "read whether a catch-up ended unread", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.Processed(ctx, tx, record.KeptUnreadSource, key)
	})
}

func (r *outbox) unreadKept(ctx context.Context, reported reportedNotice, reason string) error {
	source, _, _, ok := record.ParseOutboxKey(reported.key)
	if !ok {
		return fmt.Errorf("owe again what the catch-up of %s named: its key %q names no outbox row", reported.issue, reported.key)
	}
	key := record.OutboxKey(source)
	return r.writeSettlement(ctx, reported.issue, source, func(ctx context.Context, tx pgx.Tx) error {
		first, err := r.records.MarkProcessed(ctx, tx, record.KeptUnreadSource, key)
		if err != nil {
			return err
		}
		if err := r.records.ReleaseNoticeClaims(ctx, tx, reported.issue, source, *reported.notice.CatchUp.Kept); err != nil {
			return err
		}
		var forgotten record.KeptDecisions
		if first {
			if forgotten, err = r.forgottenFor(ctx, tx, reported.issue, key, *reported.notice.CatchUp); err != nil {
				return err
			}
		}
		return r.returnUnread(ctx, tx, reported.issue, reported.notice, forgotten, reason != listenerwire.ReasonRecipientRefused)
	})
}

func (r *outbox) forgottenFor(ctx context.Context, tx pgx.Tx, issue, key string, catchUp record.CatchUp) (record.KeptDecisions, error) {
	forgotten, unrecorded, err := record.KeptForgotten(ctx, tx, r.records, issue, key, catchUp)
	if err == nil && unrecorded {
		pg.OnCommit(ctx, func() {
			r.log.Warn("a catch-up ended unread, and no record says what the daemon forgot for it: all that it told is owed again",
				"issue", issue, "key", key, "decisions", len(forgotten.Decisions), "approval", forgotten.Approved)
		})
	}
	return forgotten, err
}

func (r *outbox) returnUnread(ctx context.Context, tx pgx.Tx, issue string, notice record.Notice, forgotten record.KeptDecisions, catchUp bool) error {
	engine, err := r.workflowEngine()
	if err != nil {
		return err
	}
	return engine.ReturnUnreadKept(ctx, tx, issue, *notice.CatchUp.Kept, forgotten, catchUp, r.now().UTC())
}
