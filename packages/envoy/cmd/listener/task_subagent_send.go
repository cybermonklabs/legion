package main

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

func isTaskSubagentAddress(address string) bool {
	return strings.HasPrefix(address, contracts.TaskSubagentPrefix)
}

func (d *listenerDeps) sendsForSubagent(ctx context.Context, r *http.Request, owner, alias string) (bool, error) {
	registered, err := taskSubagentRegistered(ctx, d.registry, owner, alias)
	if registered || err != nil {
		return registered, err
	}
	if _, proved := brokerCaller(r); !proved {
		return false, nil
	}
	entry, state := d.sessions.Lookup(owner)
	var unregistered error
	if !notGone(state) {
		unregistered = nats.ErrKeyNotFound
	}
	away := d.recipientOf(ctx, owner, entry, unregistered)
	return away.path == onNewPath, away.err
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
