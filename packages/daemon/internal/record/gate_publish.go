package record

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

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

func QueueGatePublication(ctx context.Context, store Store, tx pgx.Tx, steps []DesignStep, issue Issue, now time.Time) error {
	if issue.A2() {
		return nil
	}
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
