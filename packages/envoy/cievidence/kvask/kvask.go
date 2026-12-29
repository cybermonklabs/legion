package kvask

import (
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/nats-io/nats.go/jetstream"
)

func Ask(ctx context.Context, kv jetstream.KeyValue, request cievidence.ReadRequest) (bool, error) {
	value, err := cievidence.EncodeReadRequest(request)
	if err != nil {
		return false, err
	}
	if _, err := kv.Create(ctx, cievidence.AskKey(request.Head), value); err != nil {
		if errors.Is(err, jetstream.ErrKeyExists) {
			return false, nil
		}
		return false, fmt.Errorf("kvask: ask a read of %s: %w", request.Head, err)
	}
	return true, nil
}
