package main

// The head's read of each boundary state's narrowed flag, which
// TestAgentEditShareCountsAndSharesTheFlaggedEdits asserts (agent_edit_share_test.go,
// agentEditShareNarrowedStates).
//
// This file is head only: it names docs.TreesAtVersions and agentEditNarrowedFlag, which only the
// head holds, so the edit-cost Job copies it onto no base tree (its copySkipped list).

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// At the head the share test classes each boundary state by the narrowed flag.
func init() {
	agentEditShareNarrowedStates = agentEditShareNarrowedStatesAt
}

// agentEditShareNarrowedStatesAt is agentEditShareNarrowedStates at the head: the stored trees of
// artifactID at cursors (docs.TreesAtVersions), each classed by agentEditNarrowedFlag.
func agentEditShareNarrowedStatesAt(ctx context.Context, database *store.Store, artifactID string, cursors []int64) ([]agentEditShareNarrowedState, error) {
	trees, err := docs.TreesAtVersions(ctx, database.Pool, artifactID, cursors)
	if err != nil {
		return nil, err
	}
	states := make([]agentEditShareNarrowedState, len(trees))
	for at, tree := range trees {
		flag := agentEditNarrowedFlag(tree)
		states[at] = agentEditShareNarrowedState{known: flag.known, flagged: flag.flagged}
	}
	return states, nil
}
