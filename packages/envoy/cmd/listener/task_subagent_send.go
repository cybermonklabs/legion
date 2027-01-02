package main

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

func isTaskSubagentAddress(address string) bool {
	return strings.HasPrefix(address, contracts.TaskSubagentPrefix)
}

func taskSubagentRegistered(ctx context.Context, registry *store.Registry, owner, alias string) (bool, error) {
	row, err := registry.ReadInterestFromLeader(ctx, owner)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil || row.Stopped {
		return false, err
	}
	subject := contracts.LegacyAgentSubject(alias)
	for _, topic := range row.Topics {
		if topic == subject {
			return true, nil
		}
		if twin, ok := contracts.LegacyTwin(topic); ok && twin == subject {
			return true, nil
		}
	}
	return false, nil
}

func (d *listenerDeps) taskSubagentSends(ctx context.Context, owner, alias string) (bool, error) {
	registered, err := taskSubagentRegistered(ctx, d.registry, owner, alias)
	if registered {
		return true, nil
	}
	parent := d.recipientOfSubagent(ctx, owner, d.recipientOf(ctx, owner, session.SessionEntry{}, nats.ErrKeyNotFound))
	if parent.path == onNewPath {
		return true, nil
	}
	return false, cmp.Or(err, parent.err)
}
