package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
)

// LegacyRelayRetirementReader owns the connection for the one retirement-key read Dispatch may make.
type LegacyRelayRetirementReader struct {
	client *Client
}

// ConnectLegacyRelayRetirementReader opens the reader using the existing bus credentials.
func ConnectLegacyRelayRetirementReader(urls []string, options ...ConnectOption) (*LegacyRelayRetirementReader, error) {
	client, err := Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &LegacyRelayRetirementReader{client: client}, nil
}

// Read accepts only a canonical put with the writer's stored expectation and no source header.
// Server-injected replies lack that expectation or retain direct-get headers that the parser rejects.
func (r *LegacyRelayRetirementReader) Read(ctx context.Context) (listenerwire.LegacyRelayRetirementRecord, bool, error) {
	answer, err := r.client.RequestCore(ctx, listenerwire.LegacyRelayRetirementDirectGetSubject(), r.client.Connection().NewInbox(), nil)
	if err != nil {
		return listenerwire.LegacyRelayRetirementRecord{}, false, fmt.Errorf("bus: read the legacy relay retirement key: %w", err)
	}
	return legacyRelayRetirementAnswer(answer)
}

// Close closes the reader's connection.
func (r *LegacyRelayRetirementReader) Close() error {
	r.client.Close()
	return nil
}

func legacyRelayRetirementAnswer(answer *nats.Msg) (listenerwire.LegacyRelayRetirementRecord, bool, error) {
	stored, err := directGetMessage(answer, listenerwire.LegacyRelayRetirementStream, "$KV."+listenerwire.LegacyRelayRetirementBucket+"."+listenerwire.LegacyRelayRetirementKey)
	switch {
	case errors.Is(err, ErrNoMessage):
		return listenerwire.LegacyRelayRetirementRecord{}, false, nil
	case err != nil:
		return listenerwire.LegacyRelayRetirementRecord{}, false, fmt.Errorf("bus: the legacy relay retirement key answered %w", err)
	}
	header := nats.Header(stored.Header)
	if operation := header.Values(kvOperationHeader); len(operation) > 0 {
		return listenerwire.LegacyRelayRetirementRecord{}, false, fmt.Errorf("bus: the legacy relay retirement key holds a non-put operation (%q)", operation)
	}
	if len(header.Values(nats.ExpectedLastSubjSeqHdr)) == 0 {
		return listenerwire.LegacyRelayRetirementRecord{}, false, fmt.Errorf("bus: the legacy relay retirement key holds no writer expectation (%s)", nats.ExpectedLastSubjSeqHdr)
	}
	if source := header.Values("Nats-Stream-Source"); len(source) > 0 {
		return listenerwire.LegacyRelayRetirementRecord{}, false, fmt.Errorf("bus: the legacy relay retirement key holds a sourced record (%q)", source)
	}
	record, err := listenerwire.DecodeLegacyRelayRetirementRecord(stored.Data)
	if err != nil {
		return listenerwire.LegacyRelayRetirementRecord{}, false, fmt.Errorf("bus: the legacy relay retirement key holds an invalid record: %w", err)
	}
	return record, true, nil
}
