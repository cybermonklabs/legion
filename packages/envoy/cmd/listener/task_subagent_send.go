package main

import (
	"context"
	"errors"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

func isTaskSubagentAddress(address string) bool {
	return strings.HasPrefix(address, contracts.TaskSubagentPrefix)
}

// The row authorizes an individual address, not an interest pattern that could match it.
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
