package workflow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const parkedResumeOption = "Resume"

// ApplyParkedDecision records the next action beside the relay. The ask ID
// binds a selection to this issue and park, not to other daemon questions.
func ApplyParkedDecision(ctx context.Context, tx pgx.Tx, records record.Store, root record.Issue,
	decision record.ParkedDecision, selection string, steps []record.DesignStep, now time.Time) error {
	if !record.PersonActor(decision.Actor) || decision.Ref == "" || !record.ParkedTree(root) || !dispatch.Parked(root.Status) ||
		!claim.IsTreeRoot(root.Key, root.Tree) || !root.HandedOver || root.LastDispatchSeq <= 0 {
		return nil
	}
	askID, onRootAsk := strings.CutPrefix(decision.Ref, itemRef(root.Key, "ask", ""))
	fromDaemonAsk := onRootAsk && record.DaemonPersonAsk(askID)
	if fromDaemonAsk && (decision.Decision != record.DecisionAskAnswered || selection != parkedResumeOption) {
		return nil
	}
	pending, err := records.PersonHandoverPending(ctx, tx, root.Key)
	if err != nil || pending {
		return err
	}
	park, err := records.ParkedResume(ctx, tx, root)
	if err != nil {
		return err
	}
	if park.Seq == 0 {
		if fromDaemonAsk {
			return nil
		}
		// Older parks have no recorded wait. The current observation fences the
		// confirmation we ask for, without guessing what the root waited on.
		park.Seq = root.LastDispatchSeq
		if err := records.PutParkedResume(ctx, tx, root, park); err != nil {
			return err
		}
	}
	if decision.Seq > 0 && decision.Seq <= park.Seq && decision.Issue == root.Key && decision.Decision != record.DecisionCarriedGateOpened {
		return nil
	}
	episode := fmt.Sprintf("%s:%d:%d", root.Key, root.Generation, park.Seq)
	askSource := "parked-resume-ask:" + episode
	resume, gate := false, ""
	if fromDaemonAsk {
		if decision.Seq <= park.Seq {
			return nil
		}
		resume, err = records.Processed(ctx, tx, askSource, askID)
		if err != nil || !resume {
			return err
		}
	} else if resume, err = parkedWaitOpened(ctx, tx, records, root, park, decision, steps); err != nil {
		return err
	} else if resume {
		gate = park.Gate
	}
	if resume {
		held, err := record.OperatorHoldsTree(ctx, records, tx, root)
		if err != nil || held {
			return err
		}
		fresh, err := records.MarkProcessed(ctx, tx, "parked-resume", fmt.Sprintf("%s:%s:%d", episode, decision.Ref, decision.Seq))
		if err != nil || !fresh {
			return err
		}
		if fromDaemonAsk {
			if err := records.AddParkedDecision(ctx, tx, decision); err != nil {
				return err
			}
		}
		row, err := record.NewOutboxRow(root.Key, record.ParkedResumeStatusWrite(root.Status, park.Seq, gate), now)
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}
	ask := record.PersonAsk{Question: fmt.Sprintf("%s is parked. Set it to todo to resume it?", root.Key),
		Options: []string{parkedResumeOption, "Keep it parked"}, Urgency: "med", Episode: "parked-resume:" + episode + ":" + decision.Ref}
	id := dispatchwire.KeyedDaemonAskID(root.Key, ask.RequestKey(root.Key)).String()
	if _, err := records.MarkProcessed(ctx, tx, askSource, id); err != nil {
		return err
	}
	return record.EnqueuePersonAsk(ctx, records, tx, root.Key, ask, now)
}

func parkedWaitOpened(ctx context.Context, tx pgx.Tx, records record.Store, root record.Issue, park record.ParkedResume,
	decision record.ParkedDecision, steps []record.DesignStep) (bool, error) {
	if park.Gate == "" || park.GateVersion <= 0 || decision.Issue != root.Key || decision.Artifact != park.Gate ||
		decision.Version < park.GateVersion || decision.Seq <= 0 {
		return false, nil
	}
	carried := decision.Decision == record.DecisionCarriedGateOpened
	if !carried && decision.Decision != record.DecisionDesignApproved {
		return false, nil
	}
	if carried && park.At.IsZero() {
		return false, nil
	}
	gates, err := records.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return false, err
	}
	for step, gate := range gates {
		if gate.ArtifactID != park.Gate || gate.Carried != carried || !record.TakesStep(steps, step) || !record.GateOpen(gate) {
			continue
		}
		approval := gate.ApprovedByPerson()
		if approval != nil && approval.Version == decision.Version && approval.Mark.Seq == decision.Seq &&
			(!carried || approval.Mark.At.After(park.At)) {
			return true, nil
		}
	}
	return false, nil
}
