package main

import (
	"context"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/legionagents"
)

// currentCapabilities answers the capabilities that the live move view carries (INFRA-204): those
// of the session's authenticated registration, the known-session record that names
// RegistrationPrincipal, and only where the session's live entry, which the same request read from
// the bucket's leader, declares the same list. A registration writes the session's entry before
// its known-session record (subscribeHandler: registerSession, then answerRegistration), so a newer
// registration of the same principal reads for a while as the entry's new list beside the record's
// older one, and a registration whose record write failed leaves the older list in the record.
// Such a view carries none, never the older list: Dispatch reads a capability that is absent as
// one the session did not declare, so a move that needs it refuses until the two agree. A record
// copied under this session's key from another session is no source either, unless the live entry
// declares the same list.
func currentCapabilities(recorded, live []string) []string {
	if len(recorded) == 0 || !slices.Equal(recorded, live) {
		return nil
	}
	return slices.Clone(recorded)
}

// stoppedAnswerCapabilities answers the capabilities of the stopped answer worker's current Legion
// agent entry, the one under its session key, and whether that entry still names the worker's
// role (INFRA-204). A session's read (judgedEntry) reads that key already. A role's read answers
// the role's index copy (legionagents.Store.ByRoleToken), which a newer entry of the same session
// rewrites only after its session key (legionagents.Store.Put), so this reads the session key
// again rather than answer the copy's list. A session key that is gone, or that names another
// role or project than the copy, is no stopped answer worker.
func stoppedAnswerCapabilities(ctx context.Context, d *listenerDeps, target legionHandoffTarget, agent legionagents.Entry) ([]string, bool, error) {
	if target.roleToken == "" {
		return slices.Clone(agent.Capabilities), true, nil
	}
	agents := d.handoff.agents.store()
	if agents == nil {
		return nil, false, errLegionRegistryNotOpen
	}
	readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, legionRegistryReadBound())
	defer cancel()
	current, err := agents.Entry(readCtx, agent.SessionID)
	switch {
	case errors.Is(err, legionagents.ErrNotFound):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case current.RoleToken != agent.RoleToken || current.LegionProject != agent.LegionProject:
		return nil, false, nil
	}
	return slices.Clone(current.Capabilities), true, nil
}
