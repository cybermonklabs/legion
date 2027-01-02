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
		if wrongLastSequenceAtZero(err) {
			return false, fmt.Errorf("kvask: ask a read of %s: the store could not read the ask's key, so whether an ask waits is unknown (the stream answered %q)", request.Head, err.Error())
		}
		if errors.Is(err, jetstream.ErrKeyExists) {
			return false, nil
		}
		return false, fmt.Errorf("kvask: ask a read of %s: %w", request.Head, err)
	}
	return true, nil
}

const wrongLastSequenceZero = "wrong last sequence: 0"

func wrongLastSequenceAtZero(err error) bool {
	apiErr, ok := errors.AsType[*jetstream.APIError](err)
	return ok && apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence && apiErr.Description == wrongLastSequenceZero
}
