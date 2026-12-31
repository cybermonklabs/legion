package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAKeylessReaderConfirmsAKeyedDirectSendAndPreservesItsFirstHandling(t *testing.T) {
	t.Parallel()
	urls := []string{testnats.URL(t)}
	writer, err := ConnectOwningStream(urls, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	reader, err := Connect(urls, WithEnvironment(lookupOf(nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	ctx := testwait.Context(t)
	const session = "ses_keyed_direct"
	const message = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	item := contracts.AgentSendEnvelope(session, message+":steer", contracts.Message{Source: "dispatch", Text: "direct body"})
	ack, err := writer.PublishEnrolledDirectSend(ctx, item.Topic, item, KeyedMsgID(item, item.Topic), listenerwire.DirectSend{MessageID: message, Attempt: 1}, epoch)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := reader.JS().GetMsg(Stream, ack.Sequence, nats.Context(ctx))
	if err != nil || !canonicalStorageID(raw.Header.Get(nats.MsgIdHdr)) {
		t.Fatalf("direct send did not use keyed storage: %v", err)
	}
	streamID, err := reader.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempt, pub := DirectSendOnFrame(session, streamID, SessionMessage{Subject: raw.Subject, Header: raw.Header, StreamSeq: ack.Sequence})
	if err := writer.RecordDirectSendOrigin(ctx, attempt, pub); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if err := writer.RecordDirectSendHandling(ctx, attempt, pub, key, token, at); err != nil {
		t.Fatal(err)
	}
	if err := writer.RecordDirectSendHandling(ctx, attempt, pub, key, token, at); err != nil {
		t.Fatalf("same-body retry: %v", err)
	}
	if err := writer.RecordDirectSendHandling(ctx, attempt, pub, key, token, at.Add(time.Second)); !errors.Is(err, ErrCursorMoved) {
		t.Fatalf("a new time replaced the first handling: %v", err)
	}
	got, event, err := reader.DirectSendReceivedAt(ctx, session, message, 1, key, token)
	if err != nil || !got.Equal(at) || event != item.EventID {
		t.Fatalf("keyless confirmation = %v %q %v", got, event, err)
	}
	for _, subject := range []string{DirectSendReceiptPrefix + "origin." + attempt.suffix(), DirectSendReceiptPrefix + "handled." + attempt.suffix() + "." + pub.suffix()} {
		stored, err := reader.LastStoredMessage(ctx, subject)
		if err != nil || !canonicalStorageID(stored.MsgID) || stored.MsgID == subject {
			t.Fatalf("clear direct record ID %q: %v", stored.MsgID, err)
		}
	}
	for _, wrong := range []struct {
		session, key, token string
		attempt             int
	}{
		{session, "26e7bc18-8092-4c8f-aec8-25f9528cbe7e", token, 1},
		{session, key, "ZYXWVUTSRQPONMLKJIHGFEDCBA", 1},
		{session, key, token, 2},
		{"ses_another", key, token, 1},
	} {
		bounded, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
		got, event, _ := reader.DirectSendReceivedAt(bounded, wrong.session, message, wrong.attempt, wrong.key, wrong.token)
		cancel()
		if !got.IsZero() || event != "" {
			t.Fatalf("mismatched coordinates acquired a receipt: %v %q", got, event)
		}
	}
}

func TestKeylessDirectRecordsRejectMissingMalformedAndServerWrittenIDs(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, WithEnvironment(lookupOf(nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	pub := DirectSendPublication{StreamID: "test-stream", Sequence: 1, EventID: "test-event", Epoch: epoch}
	data, err := json.Marshal(pub)
	if err != nil {
		t.Fatal(err)
	}
	for index, id := range []string{"", storageIDPrefix, storageIDPrefix + strings.Repeat("A", 64), storageIDPrefix + strings.Repeat("a", 63), "unrelated"} {
		subject := fmt.Sprintf("%sorigin.ses_controls.%d.1", DirectSendReceiptPrefix, index)
		if _, err := client.JS().PublishMsg(&nats.Msg{Subject: subject, Data: data, Header: msgIDHeader(physicalMessageID(id))}); err != nil {
			t.Fatal(err)
		}
		if _, found, err := readDirectSendRecord[DirectSendPublication](ctx, client.LastStoredMessage, subject); err == nil || found {
			t.Fatalf("bad ID %q was accepted", id)
		}
	}
	const source = "$KV.keyed_record_source.record"
	if _, err := EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: "keyed_record_source"}); err != nil {
		t.Fatal(err)
	}
	canonical := storageIDPrefix + strings.Repeat("a", 64)
	if _, err := client.JS().Publish(source, data, nats.MsgId(canonical)); err != nil {
		t.Fatal(err)
	}
	for index, noHeader := range []bool{false, true} {
		subject := fmt.Sprintf("%sorigin.ses_server.%d.1", DirectSendReceiptPrefix, index)
		request := `{"last_by_subj":"` + source + `","no_hdr":` + fmt.Sprint(noHeader) + `}`
		if err := client.Conn.PublishRequest("$JS.API.DIRECT.GET.KV_keyed_record_source", subject, []byte(request)); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the server's direct-get answer to reach the record lane", func() (bool, bool) {
			_, err := client.LastStoredMessage(ctx, subject)
			return err == nil, err == nil
		})
		if _, found, err := readDirectSendRecord[DirectSendPublication](ctx, client.LastStoredMessage, subject); err == nil || found {
			t.Fatalf("server-written record (no_hdr %t) was accepted", noHeader)
		}
	}
	for _, bad := range []StoredMessage{
		{Subject: "wrong", Sequence: 1, MsgID: canonical, Data: data},
		{Subject: source, MsgID: canonical, Data: data},
		{Subject: source, Sequence: 1, MsgID: canonical, Data: []byte("{")},
	} {
		if _, found, err := readDirectSendRecord[DirectSendPublication](ctx, func(context.Context, string) (StoredMessage, error) { return bad, nil }, source); err == nil || found {
			t.Fatalf("invalid stored coordinates were accepted: %+v", bad)
		}
	}
}
