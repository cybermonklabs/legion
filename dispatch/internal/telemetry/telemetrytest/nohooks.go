//go:build !testhooks

package telemetrytest

import (
	"errors"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
)

// OutboxEnvelope answers an error: this build does not hold outbox.Envelope.
func OutboxEnvelope(model.Event, string) (contracts.Envelope, []string, error) {
	return contracts.Envelope{}, nil, errors.New("this test needs the outbox's envelope: run it with -tags testhooks")
}
