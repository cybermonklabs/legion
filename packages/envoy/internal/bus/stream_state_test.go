package bus

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Client.StreamID answers the stream's identity (StreamIDMetadataKey), and ErrNoStreamID once the
// stream carries none, as SessionConsumers.StreamID answers it: a caller that names a cursor by
// the identity never takes "" for one. The same client answers the identity before the key is
// removed, which is the control that the read sees a stream's metadata at all. With "" answered for
// a stream with no identity, as the identity, the second read fails this test.
func TestClientStreamIDAnswersErrNoStreamIDForAStreamWithNoIdentity(t *testing.T) {
	// The keeper puts the stream's identity back every defaultKeepInterval, which would undo the
	// removal below between the update and the second read, so it runs once an hour here.
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithKeepInterval(time.Hour))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	js := client.JS()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	want := info.Config.Metadata[StreamIDMetadataKey]
	if id, err := client.StreamID(ctx); err != nil || id == "" || id != want {
		t.Fatalf("StreamID = %q, %v; want the stream's identity %q", id, err, want)
	}

	unidentified := info.Config
	unidentified.Metadata = maps.Clone(info.Config.Metadata)
	delete(unidentified.Metadata, StreamIDMetadataKey)
	if _, err := js.UpdateStream(&unidentified); err != nil {
		t.Fatalf("remove the stream's identity: %v", err)
	}
	if id, err := client.StreamID(ctx); !errors.Is(err, ErrNoStreamID) || id != "" {
		t.Fatalf("StreamID of a stream with no identity = %q, %v; want \"\" and ErrNoStreamID", id, err)
	}
}

// Client.StreamEnd answers the stream's identity and the last sequence it stored, from one stream
// info: the identity as the metadata holds it and the last sequence as the stream's own state
// holds it, the second moving to the sequence of a message stored after the first read. A stream
// that carries no identity answers an empty one and no error, with its last sequence still read.
func TestClientStreamEndAnswersTheIdentityAndTheLastSequence(t *testing.T) {
	// The keeper would put the identity back between the update and the read below.
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithKeepInterval(time.Hour))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	js := client.JS()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	want := info.Config.Metadata[StreamIDMetadataKey]
	if end, err := client.StreamEnd(ctx); err != nil || want == "" || end.ID != want || end.LastSeq != info.State.LastSeq {
		t.Fatalf("StreamEnd = %+v, %v; want identity %q and last sequence %d", end, err, want, info.State.LastSeq)
	}
	ack, err := js.Publish(KeptRoleSubject("stream-end"), []byte("a copy"))
	if err != nil {
		t.Fatalf("store a message: %v", err)
	}
	if end, err := client.StreamEnd(ctx); err != nil || end.ID != want || end.LastSeq != ack.Sequence {
		t.Fatalf("StreamEnd after a message stored at %d = %+v, %v; want identity %q and last sequence %d", ack.Sequence, end, err, want, ack.Sequence)
	}

	unidentified := info.Config
	unidentified.Metadata = maps.Clone(info.Config.Metadata)
	delete(unidentified.Metadata, StreamIDMetadataKey)
	if _, err := js.UpdateStream(&unidentified); err != nil {
		t.Fatalf("remove the stream's identity: %v", err)
	}
	if end, err := client.StreamEnd(ctx); err != nil || end.ID != "" || end.LastSeq != ack.Sequence {
		t.Fatalf("StreamEnd of a stream with no identity = %+v, %v; want no identity, no error and last sequence %d", end, err, ack.Sequence)
	}
}
