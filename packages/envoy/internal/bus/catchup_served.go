package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ServedAnswer is what a read of catch-up's served key answers.
type ServedAnswer uint8

const (
	// ServedAbsent is a key the bucket holds no message for, or whose last message is a delete or
	// purge marker.
	ServedAbsent ServedAnswer = iota
	// ServedPresent is catch-up's own marker.
	ServedPresent
)

// ServedReader owns a client dedicated to Dispatch's read of catch-up's served key.
type ServedReader struct {
	client *Client
}

// ConnectServedReader makes the reader's client with options.
func ConnectServedReader(urls []string, options ...ConnectOption) (*ServedReader, error) {
	client, err := Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &ServedReader{client: client}, nil
}

// Read sends one subject-form direct get of the served key's last message
// (listenerwire.CatchupServedDirectGetSubject) and waits for its answer within ctx (RequestCore).
// It answers ServedPresent only for catch-up's marker: the message a direct get answers
// (directGetMessage), naming the bucket's stream and the key's subject, a put that holds the
// Nats-Expected-Last-Subject-Sequence catch-up's KV create or update sent, which the stream keeps,
// with no Nats-Stream-Source, and a body that decodes as the marker. A record the server stores as
// its own answer to a request whose reply names the key's subject lacks the expectation, or carries
// the headers of a copy beside the ones this read's direct get adds (testnats' serverwrite.go). It
// answers ServedAbsent for the server's own "no message" and for a delete or purge marker, and an
// error for anything else.
func (r *ServedReader) Read(ctx context.Context) (ServedAnswer, error) {
	answer, err := r.client.RequestCore(ctx, listenerwire.CatchupServedDirectGetSubject(), r.client.Connection().NewInbox(), nil)
	if err != nil {
		return ServedAbsent, fmt.Errorf("bus: read catch-up's served key: %w", err)
	}
	return servedAnswer(answer)
}

// Close closes the reader's client.
func (r *ServedReader) Close() error {
	r.client.Close()
	return nil
}

// servedAnswer judges msg, the answer of the served key's direct get.
func servedAnswer(msg *nats.Msg) (ServedAnswer, error) {
	stored, err := directGetMessage(msg, "KV_"+native.ContextRecordsBucket, "$KV."+native.ContextRecordsBucket+"."+listenerwire.CatchupServedKey)
	switch {
	case errors.Is(err, ErrNoMessage):
		return ServedAbsent, nil
	case err != nil:
		return ServedAbsent, fmt.Errorf("bus: catch-up's served key answered %w", err)
	}
	header := nats.Header(stored.Header)
	switch header.Get(kvOperationHeader) {
	case kvDeleteMarker, kvPurgeMarker:
		return ServedAbsent, nil
	}
	if len(header.Values(nats.ExpectedLastSubjSeqHdr)) == 0 {
		return ServedAbsent, fmt.Errorf("bus: catch-up's served key holds a record with no %s, which catch-up's store sends", nats.ExpectedLastSubjSeqHdr)
	}
	if source := header.Values("Nats-Stream-Source"); len(source) > 0 {
		return ServedAbsent, fmt.Errorf("bus: catch-up's served key holds a sourced record (%q)", source)
	}
	if _, err := listenerwire.DecodeCatchupServedMarker(stored.Data); err != nil {
		return ServedAbsent, fmt.Errorf("bus: catch-up's served key holds no marker: %w", err)
	}
	return ServedPresent, nil
}
