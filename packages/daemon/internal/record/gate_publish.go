package record

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// GateDocuments returns the issue's step-to-document pairs in DesignSteps' order, not the order a
// tree is gated in (TreeSteps), so two reads of the same gates compare pair by pair. An empty set
// clears the documents Dispatch holds. Retired decisions rows are excluded by the store's gate
// reads.
//
// Each pair says whether it holds the issue's tree (DesignGateDocument.Holds): whether the steps
// that tree is gated on (TreeSteps over steps, the deployment's list, and gates, the issue's own
// rows) name its step. The rule is the daemon's alone, so Dispatch is told the answer rather than
// left to work it out from the project's list, which does not name a criteria row a root
// registered beside a deployment that gates spec and not criteria. A caller gives the deployment's
// steps, never a tree's, since this applies TreeSteps itself.
func GateDocuments(steps []DesignStep, gates map[DesignStep]DesignGate) []DesignGateDocument {
	gated := TreeSteps(steps, gates)
	documents := make([]DesignGateDocument, 0, len(gates))
	for step, gate := range gates {
		documents = append(documents, DesignGateDocument{Step: step, ArtifactID: gate.ArtifactID,
			Holds: new(slices.Contains(gated, step))})
	}
	order := DesignSteps()
	slices.SortFunc(documents, func(a, b DesignGateDocument) int {
		return slices.Index(order, a.Step) - slices.Index(order, b.Step)
	})
	return documents
}

// PublishChangedGates publishes changed documents and gate state in the gate write's transaction.
// A tree's members read the root's gate, so an opening or closing is published to each member.
//
// The enqueue goes through the store the caller holds, which is what tells the issue's board lane
// on commit that a publication is due (the daemon's projectRecords), and it is here rather than
// inside Postgres.PutGate because PutGate is also what every test seed writes a gate with: an
// enqueue there would queue a publication under each of them.
func PublishChangedGates(ctx context.Context, store Store, tx pgx.Tx, steps []DesignStep, issue string,
	before map[DesignStep]DesignGate, now time.Time) error {
	after, err := store.GatesOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	owner, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	if owner == nil {
		return store.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue, Gates: GateDocuments(steps, after)}, now)
	}
	if owner.Tree != issue {
		if slices.EqualFunc(GateDocuments(steps, after), GateDocuments(steps, before), samePair) {
			return nil
		}
		return QueueGatePublication(ctx, store, tx, steps, *owner, now)
	}
	beforeOpen := (TreeGate{Steps: steps, Rows: before}).Open()
	afterOpen := (TreeGate{Steps: steps, Rows: after}).Open()
	documents := GateDocuments(steps, after)
	if beforeOpen == afterOpen && slices.EqualFunc(documents, GateDocuments(steps, before), samePair) {
		return nil
	}
	if err := store.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue, Gates: documents, Open: new(afterOpen)}, now); err != nil {
		return err
	}
	if beforeOpen == afterOpen {
		return nil
	}
	members, err := store.TreeIssues(ctx, tx, issue)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(members))
	for _, member := range members {
		if member.Key != issue && member.DispatchStatus != DoneStatus {
			keys = append(keys, member.Key)
		}
	}
	memberGates, err := store.Gates(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := store.EnqueueDesignGates(ctx, tx, DesignGatesPublish{
			Issue: key, Gates: GateDocuments(steps, memberGates[key]), Open: new(afterOpen),
		}, now); err != nil {
			return err
		}
	}
	return nil
}

// QueueGatePublication publishes the issue's documents and its tree's evaluated gate.
func QueueGatePublication(ctx context.Context, store Store, tx pgx.Tx, steps []DesignStep, issue Issue, now time.Time) error {
	gates, err := store.GatesOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var open *bool
	root, err := store.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	if root != nil {
		rootGates := gates
		if root.Key != issue.Key {
			rootGates, err = store.GatesOf(ctx, tx, root.Key)
			if err != nil {
				return err
			}
		}
		open = new((TreeGate{Steps: steps, Rows: rootGates}).Open())
	}
	return store.EnqueueDesignGates(ctx, tx, DesignGatesPublish{
		Issue: issue.Key, Gates: GateDocuments(steps, gates), Open: open,
	}, now)
}

func samePair(a, b DesignGateDocument) bool {
	return a.Step == b.Step && a.ArtifactID == b.ArtifactID
}
