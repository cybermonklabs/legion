package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

type RestingRoot struct {
	Key   string
	Phase phase.Phase
	Steps []DesignStep
}

func RestingRoots(ctx context.Context, tx pgx.Tx, store Store, ancestor string) ([]RestingRoot, error) {
	resting, err := RestingRootsOn(ctx, tx, store, []string{ancestor})
	return resting[ancestor], err
}

func restingRoots(gates []DesignGate, rootOf func(key string) (*Issue, error)) ([]RestingRoot, error) {
	var roots []RestingRoot
	read, live := "", false
	for _, gate := range gates {
		if gate.Issue != read {
			read = gate.Issue
			root, err := rootOf(gate.Issue)
			if err != nil {
				return nil, err
			}
			if live = root != nil && InWorkflow(*root); live {
				roots = append(roots, RestingRoot{Key: root.Key, Phase: root.Phase})
			}
		}
		if live {
			roots[len(roots)-1].Steps = append(roots[len(roots)-1].Steps, gate.Step.OrSpec())
		}
	}
	return roots, nil
}

func RestingRootsOn(ctx context.Context, tx pgx.Tx, store Store, ancestors []string) (map[string][]RestingRoot, error) {
	if len(ancestors) == 0 {
		return nil, nil
	}
	gates, err := store.GatesRestingOn(ctx, tx, ancestors...)
	if err != nil || len(gates) == 0 {
		return nil, err
	}
	keys := make([]string, 0, len(gates))
	for _, gate := range gates {
		keys = append(keys, gate.Issue)
	}
	rows, err := store.IssuesByKey(ctx, tx, slices.Compact(keys))
	if err != nil {
		return nil, err
	}
	records := make(map[string]Issue, len(rows))
	for _, row := range rows {
		records[row.Key] = row
	}
	rootOf := func(key string) (*Issue, error) {
		if root, recorded := records[key]; recorded {
			return &root, nil
		}
		return nil, nil
	}
	resting := make(map[string][]RestingRoot, len(ancestors))
	for _, ancestor := range ancestors {
		on := slices.DeleteFunc(slices.Clone(gates), func(gate DesignGate) bool { return !gate.RestsOnIssue(ancestor) })
		roots, err := restingRoots(on, rootOf)
		if err != nil {
			return nil, err
		}
		if len(roots) > 0 {
			resting[ancestor] = roots
		}
	}
	return resting, nil
}
