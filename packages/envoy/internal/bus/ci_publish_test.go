package bus

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testCISigner signs the CI-lane publishes of this package's test clients (countedClient and the
// rows below), as the webhook listener's key signs its own.
var testCISigner = contracts.NewCISigner(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)))

// ciItem is a workflow_job envelope of acme/widgets for delivery.
func ciItem(delivery string) contracts.Envelope {
	return contracts.GithubWorkflowJobEnvelope(contracts.GithubEnvelopeInput{
		Event: contracts.GithubWorkflowJob, Delivery: delivery,
		Body:    map[string]any{"repository": map[string]any{"full_name": "acme/widgets"}},
		EventID: "event-" + delivery, TraceID: "trace-" + delivery,
	}, []byte(`{"repository":{"full_name":"acme/widgets"}}`))
}

// A CI-lane publish is stored signed by the client's key for its subject and its delivery, so a
// reader holding the key's id verifies the stored message as it reads it; the acknowledgement
// names CIEventsStream.
func TestACIPublishIsStoredSignedForItsSubjectAndDelivery(t *testing.T) {
	t.Parallel()
	client, _ := countedClient(t)
	if _, err := client.JS().AddStream(&nats.StreamConfig{
		Name: CIEventsStream, Subjects: []string{contracts.CITopicPrefix + ">"}, Storage: nats.MemoryStorage,
	}, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("make %s: %v", CIEventsStream, err)
	}
	item := ciItem("d-signed")
	ack, err := client.PublishCI(rowWait(t), item)
	if err != nil || ack.Stream != CIEventsStream || ack.Sequence == 0 {
		t.Fatalf("the CI publish = %+v, %v; want a new copy on %s", ack, err, CIEventsStream)
	}
	stored, err := client.JS().GetMsg(CIEventsStream, ack.Sequence, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("read %s at %d: %v", CIEventsStream, ack.Sequence, err)
	}
	keys, err := contracts.ParseCIVerifyKeys(testCISigner.KeyID())
	if err != nil {
		t.Fatal(err)
	}
	verified, err := contracts.VerifyCIMessage(keys, stored.Subject, stored.Header, stored.Data)
	if err != nil {
		t.Fatalf("the stored message does not verify: %v", err)
	}
	if verified.Delivery != "d-signed" || verified.Event != contracts.GithubWorkflowJob || verified.KeyID != testCISigner.KeyID() || stored.Subject != item.Topic {
		t.Errorf("verified %+v on %s, want delivery d-signed, event %s and key %s on %s", verified, stored.Subject, contracts.GithubWorkflowJob, testCISigner.KeyID(), item.Topic)
	}
}

// A client with no signing key publishes nothing on the CI lane: a reader would refuse the
// unsigned message, so the publish answers ErrCIUnsigned before anything is sent.
func TestACIPublishWithNoSigningKeySendsNothing(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if _, err := client.JS().AddStream(&nats.StreamConfig{
		Name: CIEventsStream, Subjects: []string{contracts.CITopicPrefix + ">"}, Storage: nats.MemoryStorage,
	}, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("make %s: %v", CIEventsStream, err)
	}
	if ack, err := client.PublishCI(rowWait(t), ciItem("d-unsigned")); !errors.Is(err, ErrCIUnsigned) || ack != (StoredAck{}) {
		t.Fatalf("a CI publish with no signing key = %+v, %v; want ErrCIUnsigned", ack, err)
	}
	info, err := client.JS().StreamInfo(CIEventsStream, nats.Context(rowWait(t)))
	if err != nil || info.State.Msgs != 0 {
		t.Fatalf("%s holds %v messages (%v), want none", CIEventsStream, info, err)
	}
}

// A record another client stored first does not stand in for the listener's write: the stream's
// duplicate check would answer such a record in place of the listener's copy, every reader refuses
// it, and the delivery would be answered 2xx with no signed copy stored. Two ids such a record can
// take: the one the envelope names (github.<delivery>), which anyone computes, and the listener's
// own message id for the delivery, which a client that read an earlier copy's headers (a source of
// the stream, a recreated stream) holds. In the third row the client also has the listener sign
// and store a delivery whose id is the first delivery's id with the held record's sequence
// appended, so that a fallback id derived from that text would hold another delivery's signed
// copy. In each row the CI publish stores a copy of its own, signed for the delivery, and a resend
// of the same delivery is the stream's duplicate of that copy.
func TestAnUnsignedRecordUnderAnIDOfTheDeliveryDoesNotSuppressTheCIPublish(t *testing.T) {
	t.Parallel()
	observed := testCISigner.MessageID(ciItem("d-pre-stored").Topic, "d-pre-stored")
	for _, row := range []struct {
		name, id string
		spell    bool
	}{
		{"the envelope's id", "github.d-pre-stored", false},
		{"the listener's observed id", observed, false},
		{"the observed id, and a delivery that spells the fallback", observed, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, _ := countedClient(t)
			if _, err := client.JS().AddStream(&nats.StreamConfig{
				Name: CIEventsStream, Subjects: []string{contracts.CITopicPrefix + ">"}, Storage: nats.MemoryStorage, Duplicates: 2 * time.Minute,
			}, nats.Context(rowWait(t))); err != nil {
				t.Fatalf("make %s: %v", CIEventsStream, err)
			}
			item := ciItem("d-pre-stored")
			forged := &nats.Msg{Subject: item.Topic, Data: []byte(`{"forged":true}`), Header: nats.Header{nats.MsgIdHdr: []string{row.id}}}
			pre, err := client.JS().PublishMsg(forged, nats.Context(rowWait(t)))
			if err != nil || pre.Duplicate {
				t.Fatalf("pre-store the unsigned record: %+v, %v", pre, err)
			}
			if row.spell {
				spelled := ciItem("d-pre-stored@" + strconv.FormatUint(pre.Sequence, 10))
				if stored, err := client.PublishCI(rowWait(t), spelled); err != nil || stored.Duplicate {
					t.Fatalf("store the delivery %s: %+v, %v", spelled.SourceEventID, stored, err)
				}
			}
			keys, err := contracts.ParseCIVerifyKeys(testCISigner.KeyID())
			if err != nil {
				t.Fatal(err)
			}
			ack, err := client.PublishCI(rowWait(t), item)
			if err != nil || ack.Duplicate || ack.Sequence < 2 {
				t.Fatalf("the CI publish after an unsigned record under %s = %+v, %v; want a copy of its own", row.id, ack, err)
			}
			stored, err := client.JS().GetMsg(CIEventsStream, ack.Sequence, nats.Context(rowWait(t)))
			if err != nil {
				t.Fatalf("read %s at %d: %v", CIEventsStream, ack.Sequence, err)
			}
			if verified, err := contracts.VerifyCIMessage(keys, stored.Subject, stored.Header, stored.Data); err != nil || verified.Delivery != "d-pre-stored" {
				t.Fatalf("the copy at %d verifies as %+v, %v; want the delivery d-pre-stored", ack.Sequence, verified, err)
			}
			again, err := client.PublishCI(rowWait(t), item)
			if err != nil || !again.Duplicate || again.Sequence != ack.Sequence {
				t.Fatalf("a resend of d-pre-stored = %+v, %v; want the stream's duplicate of sequence %d", again, err, ack.Sequence)
			}
		})
	}
}

// An acknowledgement that names another stream, or CIEventsStream at no sequence, names no copy
// CIEventsStream holds, whatever sent it: here a core subscriber on the CI subject, with no CI
// stream on the server. The publish fails wrapping ErrCINotStored, so the webhook route answers
// it 503, and so does every other caller of the publish.
func TestACIPublishAcknowledgedFromNoCopyOnTheCIStreamFails(t *testing.T) {
	t.Parallel()
	for _, ack := range []string{`{"stream":"` + Stream + `","seq":7}`, `{"stream":"` + CIEventsStream + `","seq":0}`} {
		t.Run(ack, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			client, err := ConnectOwningStream([]string{url}, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), WithCISigner(testCISigner))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			responder := testnats.Connect(t, url)
			t.Cleanup(responder.Close)
			if _, err := responder.Subscribe(contracts.CITopicPrefix+">", func(m *nats.Msg) { _ = m.Respond([]byte(ack)) }); err != nil {
				t.Fatalf("subscribe the responder: %v", err)
			}
			if err := responder.FlushWithContext(rowWait(t)); err != nil {
				t.Fatalf("flush the responder: %v", err)
			}
			got, err := client.PublishCI(rowWait(t), ciItem("d-no-copy"))
			if !errors.Is(err, ErrCINotStored) || got != (StoredAck{}) {
				t.Fatalf("a CI publish answered %s = %+v, %v; want ErrCINotStored", ack, got, err)
			}
		})
	}
}

// nats-server answers a full DiscardNew stream and a closed store with the same code, 10077, and
// tells them apart only by the description. A CI-lane publish names the first ErrCIStreamFull, which
// the webhook route answers 503 with Retry-After and counts full, and leaves the second the
// server's own error, which the route counts failed. It runs the answer through storedRefusal
// first, the mapping sendStored makes, so a change there that stops naming a full stream fails
// this. A message past the stream's largest is ErrTooLarge, and an unanswered earlier send of the
// call stays ErrUnacknowledged under the name.
func TestACIPublishTellsAFullStreamFromAClosedStore(t *testing.T) {
	t.Parallel()
	full := &nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: maxBytesExceeded}
	closed := &nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: "store is closed"}
	tooLarge := &nats.APIError{Code: 400, ErrorCode: jsStreamMessageExceedsMaximum, Description: "message size exceeds maximum allowed"}
	for _, row := range []struct {
		name                 string
		err                  error
		full, large, unacked bool
	}{
		{name: "a full stream", err: full, full: true},
		{name: "a full stream after an unanswered send", err: fmt.Errorf("%w: %w", ErrUnacknowledged, full), full: true, unacked: true},
		{name: "a closed store", err: closed},
		{name: "a message past the stream's largest", err: tooLarge, large: true},
		{name: "no stream answered", err: fmt.Errorf("%w: %w", ErrUnacknowledged, nats.ErrNoStreamResponse), unacked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := ciRefusal(storedRefusal(row.err))
			if errors.Is(got, ErrCIStreamFull) != row.full || errors.Is(got, ErrStreamFull) {
				t.Errorf("%v: names ErrCIStreamFull %t and ErrStreamFull %t, want %t and false", got, errors.Is(got, ErrCIStreamFull), errors.Is(got, ErrStreamFull), row.full)
			}
			if errors.Is(got, ErrTooLarge) != row.large || errors.Is(got, ErrRefused) != row.large {
				t.Errorf("%v: names ErrTooLarge %t and ErrRefused %t, want %t", got, errors.Is(got, ErrTooLarge), errors.Is(got, ErrRefused), row.large)
			}
			if errors.Is(got, ErrUnacknowledged) != row.unacked {
				t.Errorf("%v: names ErrUnacknowledged %t, want %t", got, errors.Is(got, ErrUnacknowledged), row.unacked)
			}
			var apiErr *nats.APIError
			if _, answered := row.err.(*nats.APIError); answered && !errors.As(got, &apiErr) {
				t.Errorf("%v: no longer matches the server's *nats.APIError", got)
			}
		})
	}
}

// A CI-lane publish the server answers "no response from stream" while CIEventsStream is there and
// captures its subject, as during that stream's leader change, is sent again and stored. The read
// after the answer is of the stream the publish expects, CIEventsStream; the notification stream,
// which captures no CI subject, would stop it after one send, so every workflow_job delivered during
// the change would be answered 503. offSubjectClient sends the first send where no stream captures
// it, and its switch is turned off inside that send, so the next one reaches the CI stream.
func TestACIPublishNoStreamTookIsSentAgainWhileTheCIStreamCapturesIt(t *testing.T) {
	t.Parallel()
	client, counted := offSubjectClient(t)
	if _, err := client.JS().AddStream(&nats.StreamConfig{
		Name: CIEventsStream, Subjects: []string{contracts.CITopicPrefix + ">"}, Storage: nats.MemoryStorage,
	}, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("make %s: %v", CIEventsStream, err)
	}
	counted.after = func(n int, err error) {
		if n == 1 && errors.Is(err, nats.ErrNoStreamResponse) {
			counted.off.Store(false)
		}
	}
	item := ciItem("d-leader-change")
	ack, err := client.PublishCI(rowWait(t), item)
	sent := counted.messages()
	if err != nil {
		t.Fatalf("a CI publish no stream took, then sent to its own subject = %v (messages a send %v)", err, sent)
	}
	if ack.Sequence == 0 || ack.Duplicate || len(sent) < 2 {
		t.Fatalf("the CI publish was acknowledged %+v after %d sends, want a new message stored by a send after the first", ack, len(sent))
	}
	stored, err := client.JS().GetMsg(CIEventsStream, ack.Sequence, nats.Context(rowWait(t)))
	if err != nil || stored.Subject != item.Topic {
		t.Fatalf("%s at %d holds %v (%v), want the publish on %s", CIEventsStream, ack.Sequence, stored, err, item.Topic)
	}
}

// A CI-lane publish while CIEventsStream is absent is sent once and fails with "no response from
// stream" without ErrUnacknowledged, the answer the webhook route gives 503 for, whether the
// user's grant holds the read of that stream's info or not. Under the webhook listener's grant as a
// hub renders it (testnats.WebhookListenerGrant), the read after that answer is answered "stream
// not found", the meta leader's stream names list no stream for the subject, and nothing is
// refused. Under the same grant without the read, the server refuses it, and the read returns at
// once as ErrPublishDenied (refusedBy, through the client's own JetStream context) while the
// connection logs the refusal as one ERROR line naming $JS.API.STREAM.INFO.ENVOY_CI_EVENTS. A
// refusal is a grant that lacks the read, which sending again cannot change, so the publish ends
// after that send. Before, streamWillNotTake read that ErrPublishDenied as no reason to stop, so the
// publish was sent again until its bound with an ERROR line at each send; the context ends at the
// second send, so that fails here at once.
func TestACIPublishUnderTheWebhookListenersGrantWithNoCIStreamIsSentOnce(t *testing.T) {
	t.Parallel()
	info := jsAPI("STREAM.INFO", CIEventsStream)
	withoutRead := testnats.WebhookListenerGrant(t, "box-a")
	held := len(withoutRead.Publish.Allow)
	withoutRead.Publish.Allow = slices.DeleteFunc(withoutRead.Publish.Allow, func(subject string) bool { return subject == info })
	if len(withoutRead.Publish.Allow) != held-1 {
		t.Fatalf("the webhook listener grant fixture holds no %s to remove", info)
	}
	for _, row := range []struct {
		name     string
		grant    testnats.Grant
		refusals int
	}{
		{name: "the webhook listener's grant", grant: testnats.WebhookListenerGrant(t, "box-a")},
		{name: "that grant without the CI stream's info read", grant: withoutRead, refusals: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: row.grant})
			logs := captureLogs()
			client, err := ConnectOwningStream([]string{server.URL()},
				WithEnvironment(testnats.SeedOnly(seed)),
				WithLogger(logs.logger),
				WithReplicas(1),
				WithKeepInterval(time.Hour),
				WithStreamSubjectsRefresh(time.Hour),
				WithCISigner(testCISigner),
			)
			if err != nil {
				t.Fatalf("connect as the granted user: %v", err)
			}
			t.Cleanup(client.Close)
			counted := &countedPublisher{JetStreamContext: client.JS(), conn: client.Conn}
			client.mu.Lock()
			client.js = counted
			client.mu.Unlock()
			ctx, end := context.WithCancel(rowWait(t))
			defer end()
			counted.after = func(n int, _ error) {
				if n >= 2 {
					end()
				}
			}
			item := ciItem("d-no-ci-stream")
			_, err = client.PublishCI(ctx, item)
			if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
				t.Fatalf("a CI publish with %s absent = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", CIEventsStream, err)
			}
			if sent := counted.messages(); !slices.Equal(sent, []uint64{1}) {
				t.Fatalf("messages the connection sent during each send = %v, want [1]: one send, not sent again", sent)
			}
			// The connection hands its lines to the logger on a goroutine of its own, so a refusal's
			// line is awaited; one send made one read, so no second line can follow it.
			refusalLines := func() (int, bool) {
				count := 0
				for _, record := range logs.records(t) {
					if text, _ := record["error"].(string); record["level"] == "ERROR" && strings.Contains(text, strconv.Quote(info)) {
						count++
					}
				}
				return count, count >= row.refusals
			}
			if got := testwait.Until(t, fmt.Sprintf("%d ERROR lines naming %s", row.refusals, info), refusalLines); got != row.refusals {
				t.Fatalf("%d ERROR lines name %s, want %d:\n%s", got, info, row.refusals, logs.String())
			}
		})
	}
}
