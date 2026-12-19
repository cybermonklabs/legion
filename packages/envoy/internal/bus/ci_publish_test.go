package bus

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// ciTestEnvelope is a completed workflow_job's CI-lane envelope, keyed on a delivery GUID.
var ciTestEnvelope = contracts.Envelope{
	EventID: "event-ci", Source: "github", SourceEventID: "72d3162e-cc78-11e3-81ab-4c9367dc0958",
	Topic: "notifications.ci.example-org.example-repo.workflow_job", DedupeKey: "github.72d3162e-cc78-11e3-81ab-4c9367dc0958",
	IssuedAt: 1, PayloadSummary: "workflow_job completed", TraceID: "trace-ci",
}

// ciCountedClient is countedClient with the CI events stream on the test's server, at one copy,
// with its publisher's off switch on: each send goes where no stream captures it, so it draws
// "no response from stream" while topology.CIEventsStream is there and captures the publish's subject, as
// a stream whose leader does not serve yet answers.
func ciCountedClient(t *testing.T) (*Client, *countedPublisher) {
	t.Helper()
	client, counted := countedClient(t)
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes = 1, 1<<20
			if _, err := client.JS().AddStream(&config); err != nil {
				t.Fatalf("make %s: %v", topology.CIEventsStream, err)
			}
		}
	}
	counted.off.Store(true)
	return client, counted
}

// A CI publish the server answers "no response from stream" while topology.CIEventsStream is there and
// captures its subject, as during a leader change of that stream, is sent again and stored: here
// the first send draws that answer and the publisher then sends to the publish's own subject.
func TestACIPublishNoStreamTookDuringALeaderChangeIsSentAgainAndStored(t *testing.T) {
	t.Parallel()
	client, counted := ciCountedClient(t)
	counted.after = func(n int, err error) {
		if n == 1 && errors.Is(err, nats.ErrNoStreamResponse) {
			counted.off.Store(false)
		}
	}
	ack, err := client.PublishCI(rowWait(t), ciTestEnvelope)
	sent := counted.messages()
	if err != nil {
		t.Fatalf("a CI publish no stream took, then sent to its own subject = %v (messages a send %v)", err, sent)
	}
	if ack.Sequence == 0 || ack.Duplicate || len(sent) < 2 {
		t.Fatalf("the publish was acknowledged %+v after %d sends, want a new message stored by a send after the first", ack, len(sent))
	}
}

// A CI publish that no stream takes however often it is sent ends within ciPublishBound, well
// inside the 10 s GitHub waits for a delivery's answer, with "no response from stream" and without
// ErrUnacknowledged, after a few sends.
func TestACIPublishNoStreamTakesEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	client, counted := ciCountedClient(t)
	began := time.Now()
	_, err := client.PublishCI(context.Background(), ciTestEnvelope)
	took, sent := time.Since(began), counted.messages()
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a CI publish no stream takes = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if took > ciPublishBound+500*time.Millisecond || len(sent) < 2 || len(sent) > 5 {
		t.Fatalf("the publish took %s and %d sends, want at most %s and two to five sends", took, len(sent), ciPublishBound)
	}
}

// A CI envelope whose payload alone is past the connected server's max payload is refused as too
// large by the payload's own check, which names the payload's size where the check of the encoded
// envelope names the envelope's; the route then stores its marker, as it does for any envelope too
// large to publish whole.
func TestACIPublishWhosePayloadIsPastTheMaxPayloadIsRefusedByItsPayloadCheck(t *testing.T) {
	t.Parallel()
	client, _ := ciCountedClient(t)
	item := ciTestEnvelope
	item.Payload = strings.Repeat("x", int(client.Connection().MaxPayload())+1)
	_, err := client.PublishCI(context.Background(), item)
	if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), fmt.Sprintf("a payload of %d bytes", len(item.Payload))) {
		t.Fatalf("a CI publish of a %d-byte payload = %v, want ErrTooLarge naming the payload's size", len(item.Payload), err)
	}
}

// ciStreamClient is countedClient with the CI events stream on the test's server as its topology
// row declares it, at one copy and a byte limit the test server holds, its publisher sending each
// publish to the publish's own subject.
func ciStreamClient(t *testing.T) *Client {
	t.Helper()
	client, counted := ciCountedClient(t)
	counted.off.Store(false)
	return client
}

// plantCI stores body on ciTestEnvelope's topic under msgID, as a copy another user planted there,
// and returns the sequence the CI events stream stored it at.
func plantCI(t *testing.T, client *Client, msgID, body string) uint64 {
	t.Helper()
	msg := nats.NewMsg(ciTestEnvelope.Topic)
	msg.Header.Set(nats.MsgIdHdr, msgID)
	msg.Data = []byte(body)
	ack, err := client.JS().PublishMsg(msg, nats.Context(rowWait(t)))
	if err != nil || ack.Duplicate {
		t.Fatalf("plant %q under %q = %+v, %v, want a new copy", body, msgID, ack, err)
	}
	return ack.Sequence
}

// A PublishCI the stream answers as a duplicate of a copy another user planted under the envelope's
// id is settled by a republish: SettleCIDuplicate stores the envelope again under the message id
// that names its source event and the planted copy's sequence (contracts.CIRepublishMsgID), and
// reports that it republished. The same publish again meets the planted copy, republishes under the
// same id, and is answered a duplicate of its own republished copy, which stands.
func TestASettledCIDuplicateRepublishesPastAPlantedCopy(t *testing.T) {
	t.Parallel()
	client := ciStreamClient(t)
	planted := plantCI(t, client, ciTestEnvelope.SourceEventID, "plant")
	settle := func() StoredAck {
		ack, err := client.PublishCI(rowWait(t), ciTestEnvelope)
		if err != nil || !ack.Duplicate || ack.Sequence != planted {
			t.Fatalf("the publish = %+v, %v, want a duplicate of the planted copy at %d", ack, err, planted)
		}
		settled, republished, err := client.SettleCIDuplicate(rowWait(t), ciTestEnvelope, ack)
		if err != nil || !republished {
			t.Fatalf("the settle = %+v, %t, %v, want a republish", settled, republished, err)
		}
		return settled
	}
	first := settle()
	if first.Duplicate || first.Sequence <= planted {
		t.Fatalf("the republish was answered %+v, want a new copy after %d", first, planted)
	}
	stored, err := client.StoredCI(rowWait(t), first.Sequence)
	if err != nil {
		t.Fatalf("read the republished copy at %d: %v", first.Sequence, err)
	}
	want := contracts.CIRepublishMsgID(ciTestEnvelope.SourceEventID, planted)
	if stored.MsgID != want || stored.Subject != ciTestEnvelope.Topic {
		t.Fatalf("the republished copy is on %s under id %q, want %s under %q", stored.Subject, stored.MsgID, ciTestEnvelope.Topic, want)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil || !reflect.DeepEqual(item, ciTestEnvelope) {
		t.Fatalf("the republished copy holds %+v (%v), want the envelope as published", item, err)
	}
	if again := settle(); !again.Duplicate || again.Sequence != first.Sequence {
		t.Fatalf("the same publish again settled at %+v, want a duplicate of its own republished copy at %d", again, first.Sequence)
	}
}

// A duplicate answer to the bus's own resend after a lost connection (Resent) is checked as every
// other: a copy planted under the envelope's id is republished past, and the copy the publish's
// first send stored is its own and stands, with no republish. Mutant: a Resent duplicate taken as
// the publisher's own unread (the planted row republishes nothing).
func TestAResentCIDuplicateIsCheckedAsEveryOther(t *testing.T) {
	t.Parallel()
	t.Run("a copy planted while the connection was down", func(t *testing.T) {
		t.Parallel()
		client := ciStreamClient(t)
		planted := plantCI(t, client, ciTestEnvelope.SourceEventID, "plant")
		settled, republished, err := client.SettleCIDuplicate(rowWait(t), ciTestEnvelope, StoredAck{Sequence: planted, Duplicate: true, Resent: true})
		if err != nil || !republished || settled.Duplicate {
			t.Fatalf("the settle = %+v, %t, %v, want a republish stored anew", settled, republished, err)
		}
	})
	t.Run("the copy the first send stored", func(t *testing.T) {
		t.Parallel()
		client := ciStreamClient(t)
		first, err := client.PublishCI(rowWait(t), ciTestEnvelope)
		if err != nil || first.Duplicate {
			t.Fatalf("the first publish = %+v, %v, want a new copy", first, err)
		}
		resent := StoredAck{Sequence: first.Sequence, Duplicate: true, Resent: true}
		settled, republished, err := client.SettleCIDuplicate(rowWait(t), ciTestEnvelope, resent)
		if err != nil || republished || settled != resent {
			t.Fatalf("the settle = %+v, %t, %v, want the Resent answer to stand with no republish", settled, republished, err)
		}
	})
}

// A settle that meets a planted copy under the envelope's id and under each republish id it sends,
// three copies in all, fails with ErrPlantedDuplicate, and the stream holds nothing of the envelope.
// The test plants three, not maxPlantedChecks, so a bound of four fails it. Mutant: one check more
// (the fourth republish id is free, so the settle stores it).
func TestASettleThatMeetsAPlantedCopyAtEveryCheckFails(t *testing.T) {
	t.Parallel()
	client := ciStreamClient(t)
	planted := []uint64{plantCI(t, client, ciTestEnvelope.SourceEventID, "plant 1")}
	for n := 2; n <= 3; n++ {
		planted = append(planted, plantCI(t, client, contracts.CIRepublishMsgID(ciTestEnvelope.SourceEventID, planted[len(planted)-1]), fmt.Sprintf("plant %d", n)))
	}
	ack, err := client.PublishCI(rowWait(t), ciTestEnvelope)
	if err != nil || !ack.Duplicate {
		t.Fatalf("the publish = %+v, %v, want a duplicate of the first planted copy", ack, err)
	}
	if settled, republished, err := client.SettleCIDuplicate(rowWait(t), ciTestEnvelope, ack); !errors.Is(err, ErrPlantedDuplicate) {
		t.Fatalf("the settle = %+v, %t, %v, want ErrPlantedDuplicate", settled, republished, err)
	}
	info, err := client.JS().StreamInfo(topology.CIEventsStream, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("read %s: %v", topology.CIEventsStream, err)
	}
	if info.State.Msgs != uint64(len(planted)) {
		t.Fatalf("%s holds %d messages, want the %d planted copies alone", topology.CIEventsStream, info.State.Msgs, len(planted))
	}
}

// The stream keeps a message id in its duplicate window after the message itself is gone, as when a
// planted copy is discarded at the stream's byte limit (nats-server v2.15.4 drops a dedupe entry only
// when its window passes), so a publish can be answered a duplicate of a sequence the stream no
// longer holds. That is no copy of the publisher's own: the settle publishes the envelope again
// under the republish id of that sequence and stores it. Mutant: a missing copy taken as the
// publisher's own (the settle republishes nothing).
func TestADuplicateOfACopyTheStreamNoLongerHoldsIsRepublished(t *testing.T) {
	t.Parallel()
	client := ciStreamClient(t)
	const gone = 99
	settled, republished, err := client.SettleCIDuplicate(rowWait(t), ciTestEnvelope, StoredAck{Sequence: gone, Duplicate: true})
	if err != nil || !republished || settled.Duplicate {
		t.Fatalf("the settle = %+v, %t, %v, want a republish stored anew", settled, republished, err)
	}
	stored, err := client.StoredCI(rowWait(t), settled.Sequence)
	if want := contracts.CIRepublishMsgID(ciTestEnvelope.SourceEventID, gone); err != nil || stored.MsgID != want {
		t.Fatalf("the republished copy is under %q (%v), want %q", stored.MsgID, err, want)
	}
}

// A copy is the publisher's own only where nothing but its envelope's event id, trace id and time
// differs from the publish: one change each of a header a direct get or a republish writes, the
// message id, the subject, the body, the payload or the dedupe key makes it foreign. Mutants: the
// header check, the subject check or the envelope comparison removed (each fails its row), and a
// copy never taken as the publisher's own (the own rows fail).
func TestACICopyIsThePublishersOwnOnlyWhereNothingElseDiffers(t *testing.T) {
	t.Parallel()
	own := func(change func(stored *StoredMessage, item *contracts.Envelope)) StoredMessage {
		item := ciTestEnvelope
		stored := StoredMessage{Sequence: 7, Subject: item.Topic, MsgID: item.SourceEventID, Header: nats.Header{nats.MsgIdHdr: []string{item.SourceEventID}}}
		if change != nil {
			change(&stored, &item)
		}
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Data == nil {
			stored.Data = data
		}
		return stored
	}
	for _, row := range []struct {
		name    string
		change  func(stored *StoredMessage, item *contracts.Envelope)
		foreign bool
	}{
		{"the publisher's own copy", nil, false},
		{"an earlier attempt with its own event id, trace id and time", func(_ *StoredMessage, item *contracts.Envelope) {
			item.EventID, item.TraceID, item.IssuedAt = "earlier-event", "earlier-trace", 42
		}, false},
		{"a direct get's header", func(stored *StoredMessage, _ *contracts.Envelope) {
			stored.Header.Set(nats.JSStream, "KV_envoy_interests")
		}, true},
		{"another message id", func(stored *StoredMessage, _ *contracts.Envelope) {
			stored.MsgID = "0f8fad5b-d9cb-469f-a165-70867728950e"
		}, true},
		{"another subject", func(stored *StoredMessage, _ *contracts.Envelope) { stored.Subject = "notifications.agent.ses_plant" }, true},
		{"a body that is no envelope", func(stored *StoredMessage, _ *contracts.Envelope) { stored.Data = []byte("plant") }, true},
		{"another payload", func(_ *StoredMessage, item *contracts.Envelope) { item.Payload = `{"action":"completed"}` }, true},
		{"another dedupe key", func(_ *StoredMessage, item *contracts.Envelope) {
			item.DedupeKey = "github.0f8fad5b-d9cb-469f-a165-70867728950e"
		}, true},
	} {
		why := foreignCICopy(own(row.change), ciTestEnvelope, ciTestEnvelope.SourceEventID)
		if (why != "") != row.foreign {
			t.Errorf("%s: foreignCICopy = %q, want foreign %t", row.name, why, row.foreign)
		}
	}
}

// StoredCI reads the message the CI events stream holds at a sequence with every header it was
// stored with, the headers its publisher wrote among them, and a sequence the stream holds no
// message at is nats.ErrMsgNotFound.
func TestStoredCIReadsTheCopyAtItsSequenceWithEveryHeader(t *testing.T) {
	t.Parallel()
	client := ciStreamClient(t)
	msg := nats.NewMsg(ciTestEnvelope.Topic)
	msg.Header.Set(nats.MsgIdHdr, ciTestEnvelope.SourceEventID)
	msg.Header.Set(nats.JSStream, "KV_example")
	msg.Data = []byte("not an envelope")
	ack, err := client.JS().PublishMsg(msg, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("publish the copy: %v", err)
	}
	stored, err := client.StoredCI(rowWait(t), ack.Sequence)
	if err != nil {
		t.Fatalf("read the copy at %d: %v", ack.Sequence, err)
	}
	if stored.Sequence != ack.Sequence || stored.Subject != ciTestEnvelope.Topic || string(stored.Data) != "not an envelope" ||
		stored.MsgID != ciTestEnvelope.SourceEventID || stored.Header.Get(nats.JSStream) != "KV_example" {
		t.Fatalf("the copy read back = %+v, want the message as published, its headers included", stored)
	}
	if _, err := client.StoredCI(rowWait(t), ack.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("a read past the last sequence = %v, want nats.ErrMsgNotFound", err)
	}
}

// nats.go decodes a header block only up to its first blank line, while nats-server reads a
// Nats-Msg-Id anywhere in the block and writes a direct get's four headers after the ones the
// message was stored with. So a user who publishes a message whose block is
// "NATS/1.0\r\nNats-Msg-Id: <id>\r\n\r\n\r\n" and has a direct get of it answered on the lane stores a
// copy the stream counts under <id> and whose Nats-Stream a Go reader cannot see. StoredCI reads
// such a block as one that does not decode, with no headers and no message id, so the copy is not
// the publisher's own even where its body is the publisher's envelope, and SettleCIDuplicate
// publishes again. Control: the stream answers the publish under <id> as a duplicate of that copy,
// so the plant took. Mutant: the block taken as nats.go decodes it (the settle takes the copy as its
// own and publishes nothing).
func TestAHeaderBlockWithABlankLineBeforeItsEndIsNoCopyOfThePublishersOwn(t *testing.T) {
	t.Parallel()
	client := ciStreamClient(t)
	source := nats.StreamConfig{Name: "PLANT_SOURCE", Subjects: []string{"plant.>"}, AllowDirect: true, Storage: nats.MemoryStorage, MaxBytes: 1 << 20}
	if _, err := client.JS().AddStream(&source, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("make %s: %v", source.Name, err)
	}
	body, err := json.Marshal(ciTestEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	rawHeaderPublish(t, testnats.URL(t), "plant.copy", "NATS/1.0\r\nNats-Msg-Id: "+ciTestEnvelope.SourceEventID+"\r\n\r\n\r\n", body)
	conn := client.Connection()
	if err := conn.PublishRequest("$JS.API.DIRECT.GET."+source.Name, ciTestEnvelope.Topic, []byte(`{"seq":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, topology.CIEventsStream+" to store the direct get's copy", func() (error, bool) {
		info, err := client.JS().StreamInfo(topology.CIEventsStream, nats.Context(rowWait(t)))
		return err, err == nil && info.State.Msgs == 1
	})
	ack, err := client.PublishCI(rowWait(t), ciTestEnvelope)
	if err != nil || !ack.Duplicate {
		t.Fatalf("the publish = %+v, %v, want a duplicate of the planted copy", ack, err)
	}
	if stored, err := client.StoredCI(rowWait(t), ack.Sequence); err != nil || stored.MsgID != "" || stored.Header != nil {
		t.Errorf("the planted copy read back with id %q and headers %v (%v), want neither", stored.MsgID, stored.Header, err)
	}
	if settled, republished, err := client.SettleCIDuplicate(rowWait(t), ciTestEnvelope, ack); err != nil || !republished || settled.Duplicate {
		t.Fatalf("the settle = %+v, %t, %v, want a republish stored anew", settled, republished, err)
	}
}

// rawHeaderPublish connects to address, a nats:// URL with its user and password, over plain TCP,
// and publishes body on subject with header as its header block, written byte for byte, which a
// nats.go client cannot send: it builds a block from a map.
func rawHeaderPublish(t *testing.T, address, subject, header string, body []byte) {
	t.Helper()
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", parsed.Host, 10*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", parsed.Host, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	if line, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(line, "INFO ") {
		t.Fatalf("the server's first line = %q, %v, want its INFO", line, err)
	}
	password, _ := parsed.User.Password()
	connect, err := json.Marshal(map[string]any{"user": parsed.User.Username(), "pass": password, "headers": true, "verbose": false, "pedantic": false, "protocol": 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s\r\nHPUB %s %d %d\r\n%s%s\r\nPING\r\n", connect, subject, len(header), len(header)+len(body), header, body); err != nil {
		t.Fatal(err)
	}
	for {
		line, err := reader.ReadString('\n')
		switch {
		case err != nil:
			t.Fatalf("read the server's answer to the raw publish: %v", err)
		case strings.HasPrefix(line, "-ERR"):
			t.Fatalf("the server refused the raw publish: %s", strings.TrimSpace(line))
		case line == "PONG\r\n":
			return
		}
	}
}
