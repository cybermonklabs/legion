// Package kvask writes the CI evidence contract's read request for a head into the CI store
// (cievidence.BucketName) over a JetStream KV handle. It is apart from cievidence, which imports
// only the standard library, so a program that reads the contract builds no code that writes the
// store.
package kvask

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
)

// Ask puts request at its key (cievidence.AskKey) in kv, a handle of cievidence.BucketName, where
// no request for its head waits, and answers whether it put one. A request that waits is kept as
// it is, and Ask answers false; a request that was answered and deleted is asked again. Every other
// failure of the put is Ask's error, as is a request the contract refuses
// (cievidence.EncodeReadRequest).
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
