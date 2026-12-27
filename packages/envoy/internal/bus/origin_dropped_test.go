package bus

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASendSaysThatItsCopyWentOutWithoutItsOriginWhereItMayBeStored(t *testing.T) {
	t.Parallel()
	const maxPayload, msgID = 4096, "origin-dropped"
	answers := func(text string) func(*nats.Msg) {
		return func(msg *nats.Msg) { _ = msg.Respond([]byte(text)) }
	}
	silent := func(*nats.Msg) {}
	forward := func(ctx context.Context, client *Client, item contracts.Envelope, keep Keep) (StoredAck, error) {
		pending, err := client.StartRequestStoredWithin(ctx, item.Topic, item, msgID, keep)
		if err != nil {
			return StoredAck{}, err
		}
		return pending.Wait()
	}
	store := func(ctx context.Context, client *Client, item contracts.Envelope, keep Keep) (StoredAck, error) {
		return client.PublishStoredAckKeptFor(ctx, item.Topic, item, msgID, keep)
	}
	const short = 700 * time.Millisecond
	for at, row := range []struct {
		name    string
		send    func(context.Context, *Client, contracts.Envelope, Keep) (StoredAck, error)
		answer  func(*nats.Msg)
		window  time.Duration
		before  func(*testnats.Proxy)
		taken   func(*testnats.Proxy)
		fits    bool
		dropped bool
		want    error
	}{
		{name: "a forward the stream stored", send: forward, answer: answers(`{"stream":"S","seq":7}`), dropped: true},
		{name: "a forward with no answer in its window", send: forward, answer: silent, window: short, dropped: true, want: ErrForwardNotStored},
		{name: "a forward whose connection was lost after the send", send: forward, answer: silent, taken: (*testnats.Proxy).Cut, dropped: true, want: ErrRequestLostWithConnection},
		{name: "a forward whose flush got no answer", send: forward, answer: silent, window: short, before: (*testnats.Proxy).FreezeServerReplies, dropped: true, want: context.DeadlineExceeded},
		{name: "a forward the stream refused", send: forward, answer: answers(`{"error":{"code":503,"err_code":10077,"description":"no"}}`), want: ErrForwardNotStored},
		{name: "a forward nobody listens to", send: forward, want: nats.ErrNoResponders},
		{name: "a forward with its origin and no answer", send: forward, answer: silent, window: short, fits: true, want: ErrForwardNotStored},
		{name: "a store with no answer in its window", send: store, answer: silent, window: short, dropped: true, want: ErrUnacknowledged},
		{name: "a store the stream refused", send: store, answer: answers(`{"error":{"code":503,"err_code":10077,"description":"no"}}`), want: errAnyRefusal},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1), WithMaxPayloadCap(maxPayload))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(proxy.Restore)
			item := contracts.Envelope{EventID: msgID, Source: "agent", Topic: "test.origin.dropped." + strconv.Itoa(at), PayloadSummary: "a sized copy"}
			keep := ForwardKeep("test.first."+strings.Repeat("f", 200), Keep{})
			bare, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if !row.fits {
				item.Payload = strings.Repeat("m", maxPayload-len(bare)-MessageBytes(&nats.Msg{Header: withMsgID(nil, msgID)})-64)
			}
			taken := make(chan nats.Header, 4)
			if row.answer != nil {
				listener := testnats.Connect(t, url)
				if _, err := listener.Subscribe(item.Topic, func(msg *nats.Msg) {
					taken <- msg.Header
					if row.taken != nil {
						row.taken(proxy)
					}
					row.answer(msg)
				}); err != nil {
					t.Fatal(err)
				}
				if err := listener.Flush(); err != nil {
					t.Fatal(err)
				}
			}
			ctx := testwait.Context(t)
			if row.window != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, row.window)
				defer cancel()
			}
			if row.before != nil {
				row.before(proxy)
			}
			ack, err := row.send(ctx, client, item, keep)
			switch {
			case row.want == nil && err != nil, row.want == errAnyRefusal && (err == nil || errors.Is(err, ErrUnacknowledged)),
				row.want != nil && row.want != errAnyRefusal && !errors.Is(err, row.want):
				t.Fatalf("the send ended with %v, want %v", err, row.want)
			}
			if ack.OriginDropped != row.dropped {
				t.Errorf("the send answered %+v with %v; want a copy without its origin reported: %t", ack, err, row.dropped)
			}
			if row.answer == nil {
				return
			}
			if header := testwait.Receive(t, "the copy at its listener", taken); (header.Get("Envoy-Origin-Subject") != "") != row.fits {
				t.Errorf("the copy went out with headers %v, want its origin on it: %t", header, row.fits)
			}
		})
	}
}

var errAnyRefusal = errors.New("a refusal that leaves nothing stored")
