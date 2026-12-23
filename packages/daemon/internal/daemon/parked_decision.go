package daemon

import (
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

const unheardPodNoticeSource = "workspace-kept-controller"

func podNotice(kind record.NoticeKind) bool {
	switch kind {
	case record.WorkspaceKeptNotice, record.WorkspaceTakenNotice, record.WorkspaceNoReaderNotice,
		record.UpdateStalledNotice, record.PodWaitHeldNotice:
		return true
	}
	return false
}

func (r *outbox) writeUnheardPodNotice(ctx context.Context, issue string, row int64, notice record.Notice, key string,
	architect claim.Token, why string) error {
	if !podNotice(notice.Kind) {
		return nil
	}
	message, err := record.NewOutboxRow(issue, record.MessagePost{Body: unheardPodNoticeWords(issue, notice, architect, why)}, r.now().UTC())
	if err != nil {
		return fmt.Errorf("the message of the %s notice of %s is a row the outbox refuses: %w", notice.Kind, issue, err)
	}
	args := []any{"row", row, "kind", notice.Kind, "issue", issue, "architect", architect, "because", why, "key", key}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, unheardPodNoticeSource, key)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			if !fresh {
				r.log.Info("outbox pod notice handled before under this key", args...)
				return
			}
			r.log.Info("outbox pod notice written on its issue: its architect cannot take it", args...)
		})
		if !fresh {
			return nil
		}
		return r.records.Enqueue(ctx, tx, message)
	}); err != nil {
		return fmt.Errorf("write the %s notice of %s on the issue: %w", notice.Kind, issue, err)
	}
	return nil
}

func unheardPodNoticeWords(issue string, notice record.Notice, architect claim.Token, why string) string {
	return fmt.Sprintf("The daemon did not give a %s notice of this issue's pod to the issue's architect %s. "+
		"That architect cannot take it: %s. "+
		"So the daemon writes the notice here, for a person.\n\n"+
		"The notice is written for the architect. Do its steps in the place of the architect:\n"+
		"- Where the notice says to ask a person, you are that person. Decide here.\n"+
		"- If the architect is suspended, resume it: `legion claims resume --claim %s`. It then takes its notices again.\n"+
		"- To record that the workspace of the pod may go, run `legion issue confirm-pod-release %s --pod-uid <uid> --reason '<why>' --operator-token-file <file>`. "+
		"Do this only after the work on the pod is safe.\n"+
		"- To have the pod replaced, ask the project's controller for a `replace_pod` of %s.\n"+
		"- Do not delete the pod or its Sandbox.\n\n"+
		"The notice:\n\n%s",
		notice.Kind, architect, why, architect, issue, issue, notice.Reason)
}

func architectCannotTake(held supervise.ClaimView, issue string, notice record.Notice) string {
	if !podNotice(notice.Kind) || held.Issue != issue {
		return ""
	}
	if pod := podOf(held.AwaitsPod); pod != "" && (notice.Update == nil || notice.Update.Pod == "" || notice.Update.Pod == pod) {
		return fmt.Sprintf("its own launch waits for the update round of the pod %s, and only that round lets it start", pod)
	}
	if held.State == supervise.StateSuspended && held.Holder().Holds() {
		return fmt.Sprintf("the %s suspended it, and that suspension holds the update rounds of the pod", held.Holder())
	}
	return ""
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
