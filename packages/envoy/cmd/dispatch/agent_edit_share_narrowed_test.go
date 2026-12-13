package main

// This file links the boundary-state reader used by TestAgentEditShareCountsAndSharesTheFlaggedEdits.
// It imports docs.TreesAtVersions and agentEditNarrowedFlag directly, so job.sh's copySkipped
// keeps it out of comparison checkouts that do not provide those symbols.

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Install the contained-verbatim boundary reader for the share test.
func init() {
	agentEditShareNarrowedStates = agentEditShareNarrowedStatesAt
}

// agentEditShareNarrowedStatesAt reads artifactID at cursors through docs.TreesAtVersions and
// classifies each state with agentEditNarrowedFlag.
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
