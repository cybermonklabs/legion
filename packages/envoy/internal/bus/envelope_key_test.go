package bus

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A GitHub or Slack envelope keeps the listener's publication id, ForwardMsgID over its dedupe key
// and its topic, wherever the whole header block the publish sends under it fits in the 65,535
// bytes nats-server stores; only one whose block would pass that takes the token key. The cases are
// named by the block's size under the listener's key, which is that key and the framing nats.go
// writes around its one header: the version line, the header's name, its colon and space, its line
// end, and the blank line that ends the block. Each envelope is published on a real server and its
// Nats-Msg-Id read back from the stored message, whose dedupe key and source event id still carry
// the raw id; and a raw publish under the listener's key of the case past the bound shows the server
// refuses it.
func TestTheBusDerivesTheTokenKeyOnlyWhereTheKeyWouldNotFit(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	topic := contracts.SlackSubject("T061EG9RZ", "C123ABC456", "message")
	const framing = len("NATS/1.0\r\n") + len(nats.MsgIdHdr) + len(": ") + len("\r\n") + len("\r\n")
	for _, c := range []struct {
		name      string
		block     int
		tokenForm bool
	}{
		{name: "a header block of 65,535 bytes under the listener's key keeps that key", block: 65535},
		{name: "a header block of 65,536 bytes under the listener's key takes the token key", block: 65536, tokenForm: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			listenerKey := func(id string) string { return "slack." + id + ":" + topic }
			idLength := c.block - framing - len(listenerKey(""))
			id := strings.Repeat("e", idLength-1) + string(rune('0'+c.block%10))
			if got := framing + len(listenerKey(id)); got != c.block {
				t.Fatalf("the case's block is %d bytes, want %d", got, c.block)
			}
			item := contracts.Envelope{
				EventID:        "event-" + c.name,
				Source:         "slack",
				SourceEventID:  id,
				Topic:          topic,
				DedupeKey:      "slack." + id,
				IssuedAt:       contracts.NowMillis(),
				PayloadSummary: "a Slack event whose event_id is long",
				TraceID:        "trace-" + c.name,
			}
			ack, err := client.PublishAckWithin(testwait.Context(t), item)
			if err != nil {
				t.Fatalf("publish: %v", err)
			}
			if ack.Duplicate {
				t.Fatalf("the first publish of the case was answered a duplicate")
			}
			stored, err := client.JS().GetMsg(Stream, ack.Sequence)
			if err != nil {
				t.Fatalf("read the stored envelope at %d: %v", ack.Sequence, err)
			}
			want := listenerKey(id)
			if c.tokenForm {
				want = "slack:token:" + SenderToken(id) + ":" + topic
			}
			if got := stored.Header.Get(nats.MsgIdHdr); got != want {
				t.Fatalf("the stored Nats-Msg-Id is %.80q… (%d bytes), want %.80q… (%d bytes)", got, len(got), want, len(want))
			}
			if c.tokenForm && TokenMsgID("slack", id, topic) != want {
				t.Fatalf("TokenMsgID is %q, want %q", TokenMsgID("slack", id, topic), want)
			}
			var held contracts.Envelope
			if err := json.Unmarshal(stored.Data, &held); err != nil {
				t.Fatalf("decode the stored envelope: %v", err)
			}
			if held.DedupeKey != "slack."+id || held.SourceEventID != id {
				t.Fatalf("the stored envelope's dedupe key (%d bytes) and source event id (%d bytes) are not the raw id's", len(held.DedupeKey), len(held.SourceEventID))
			}
			again, err := client.PublishAckWithin(testwait.Context(t), item)
			if err != nil {
				t.Fatalf("publish again: %v", err)
			}
			if !again.Duplicate || again.Sequence != ack.Sequence {
				t.Fatalf("the same envelope published again was answered %+v, want a duplicate of %d", again, ack.Sequence)
			}
			if !c.tokenForm {
				return
			}
			conn := testnats.Connect(t, url)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			raw := &nats.Msg{Subject: topic, Header: nats.Header{}, Data: stored.Data}
			raw.Header.Set(nats.MsgIdHdr, listenerKey(id))
			_, err = js.PublishMsg(raw, nats.Context(testwait.Context(t)))
			var refusal *nats.APIError
			if !errors.As(err, &refusal) {
				t.Fatalf("the server took a header block of %d bytes under the listener's key: %v", c.block, err)
			}
		})
	}
}
