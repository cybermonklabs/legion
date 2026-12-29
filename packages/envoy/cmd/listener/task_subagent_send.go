package main

import (
	"context"
	"errors"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/nats-io/nats.go"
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
