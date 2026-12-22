package bus

import (
	"context"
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

func (a ServedAnswer) String() string {
	if a == ServedPresent {
		return "present"
	}
	return "absent"
}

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
// It answers ServedPresent only for catch-up's marker: a put that holds the
// Nats-Expected-Last-Subject-Sequence catch-up's KV create or update sent, which the stream keeps;
// exactly one value of each header the direct get adds, naming the bucket's stream and the key's
// subject; no Nats-Stream-Source and no status; and a body that decodes as the marker. A record the
// server stores as its own answer to a request whose reply names the key's subject lacks the
// expectation, or carries the headers of a copy beside the ones this read's direct get adds
// (testnats' serverwrite.go). It answers ServedAbsent for the server's own "no message" and for a
// delete or purge marker, and an error for anything else.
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

// servedDirectGetHeaders are the headers a direct get adds to the message it answers with, and
// the value the stream and the subject must hold.
var servedDirectGetHeaders = []struct{ name, want string }{
	{nats.JSStream, "KV_" + native.ContextRecordsBucket},
	{nats.JSSubject, "$KV." + native.ContextRecordsBucket + "." + listenerwire.CatchupServedKey},
	{nats.JSSequence, ""},
	{nats.JSTimeStamp, ""},
}

// servedAnswer judges msg, the answer of the served key's direct get.
func servedAnswer(msg *nats.Msg) (ServedAnswer, error) {
	header := msg.Header
	if status := header.Get("Status"); status != "" {
		if status == "404" && !holdsADirectGetHeader(header) {
			return ServedAbsent, nil
		}
		return ServedAbsent, fmt.Errorf("bus: catch-up's served key answered status %s %q", status, header.Get("Description"))
	}
	switch header.Get(kvOperationHeader) {
	case kvDeleteMarker, kvPurgeMarker:
		return ServedAbsent, nil
	}
	if len(header.Values(nats.ExpectedLastSubjSeqHdr)) == 0 {
		return ServedAbsent, fmt.Errorf("bus: catch-up's served key holds a record with no %s, which catch-up's store sends", nats.ExpectedLastSubjSeqHdr)
	}
	for _, added := range servedDirectGetHeaders {
		values := header.Values(added.name)
		if len(values) != 1 || added.want != "" && values[0] != added.want {
			return ServedAbsent, fmt.Errorf("bus: catch-up's served key answered %s %q", added.name, values)
		}
	}
	if source := header.Values("Nats-Stream-Source"); len(source) > 0 {
		return ServedAbsent, fmt.Errorf("bus: catch-up's served key holds a sourced record (%q)", source)
	}
	if _, err := listenerwire.DecodeCatchupServedMarker(msg.Data); err != nil {
		return ServedAbsent, fmt.Errorf("bus: catch-up's served key holds no marker: %w", err)
	}
	return ServedPresent, nil
}

func holdsADirectGetHeader(header nats.Header) bool {
	for _, added := range servedDirectGetHeaders {
		if len(header.Values(added.name)) > 0 {
			return true
		}
	}
	return false
}
