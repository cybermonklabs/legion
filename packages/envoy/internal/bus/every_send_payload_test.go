package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

type payloadSendPath struct {
	name, header           string
	window, request, relay bool
	send                   func(context.Context, *Client, string, contracts.Envelope, []byte) error
}

const everySendMsgID = "every-send-id"

// Every send path but the relay frame, which nats.go's own check refuses, refuses a message past its
// connection's max payload with its own check, before it waits or reads its context. nats.go refuses
// the same message with the same ErrTooLarge in the same words, so each path is asked under a
// condition where nats.go's refusal would not answer first: an ended context for the stored and core
// publishes, the stored forward and the raw write; nats.go's pending limit held for a window's send;
// for a window's request, a handshake held at its subscribe; and for the request and the stored
// forward, the account's count of subscriptions read across the refusal, which nats.go's refusal at
// the publish after the reply inbox's subscribe would move. A window whose deadline has passed,
// before the send or during its size read, answers ErrWindowDeadline instead.
//
//nolint:paralleltest // it changes readFloor, which every readWithin in the process reads.
func TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext(t *testing.T) {
	paths := []payloadSendPath{
		{
			name:   "stored-envelope",
			header: "NATS/1.0\r\nNats-Msg-Id: " + everySendMsgID + "\r\n\r\n",
			send: func(ctx context.Context, c *Client, subject string, item contracts.Envelope, _ []byte) error {
				_, err := c.PublishStoredAck(ctx, subject, item, everySendMsgID)
				return err
			},
		},
		{
			name: "core",
			send: func(ctx context.Context, c *Client, subject string, item contracts.Envelope, _ []byte) error {
				return c.PublishCoreContext(ctx, subject, item)
			},
		},
		{
			name:   "stored-forward",
			header: "NATS/1.0\r\nNats-Msg-Id: " + everySendMsgID + "\r\n\r\n",
			send: func(ctx context.Context, c *Client, subject string, item contracts.Envelope, _ []byte) error {
				pending, err := c.StartRequestStoredWithin(ctx, subject, item, everySendMsgID, Keep{})
				if err != nil {
					return err
				}
				_, err = pending.Wait()
				return err
			},
		},
		{
			name: "window-send", window: true,
			header: "NATS/1.0\r\nNats-Msg-Id: " + everySendMsgID + "\r\nNats-Expected-Stream: " + Stream + "\r\n\r\n",
		},
		{
			name: "window-request", window: true, request: true,
			header: "NATS/1.0\r\nNats-Msg-Id: " + everySendMsgID + "\r\nNats-Expected-Stream: " + Stream + "\r\n\r\n",
		},
		{
			name:   "raw-stored-write",
			header: "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n",
			send: func(ctx context.Context, c *Client, subject string, _ contracts.Envelope, data []byte) error {
				_, err := c.PublishCursorAt(ctx, subject, data, 0)
				return err
			},
		},
		{
			name: "relay-frame", relay: true,
			header: "NATS/1.0\r\nEnvoy-Subject: notifications.agent.ses_every_send\r\n\r\n",
			send: func(ctx context.Context, c *Client, subject string, _ contracts.Envelope, data []byte) error {
				consumers := &SessionConsumers{client: c}
				return consumers.Publish(ctx, &nats.Msg{
					Subject: subject, Reply: "_INBOX.every-send.token", Data: data,
					Header: nats.Header{"Envoy-Subject": {"notifications.agent.ses_every_send"}},
				})
			},
		},
	}
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			if path.window {
				if path.request {
					t.Run("live-before-handshake-and-subscribe", func(t *testing.T) { checkRequestPayloadBeforeSubscribe(t, path) })
				} else {
					t.Run("live-before-pending-stall", func(t *testing.T) { checkWindowPayloadBeforeStall(t, path) })
				}
				for _, state := range []string{"pinned-then-spent", "expires-during-size-read"} {
					t.Run(state, func(t *testing.T) { checkWindowPayloadDeadline(t, path, state) })
				}
				return
			}
			for _, variant := range payloadSendVariants(path) {
				t.Run(variant.name, func(t *testing.T) { checkOrdinaryPayloadRefusal(t, variant) })
			}
			if path.name == "stored-forward" {
				t.Run("live-before-subscribe", func(t *testing.T) { checkForwardPayloadBeforeSubscribe(t, path) })
			}
		})
	}
}

func payloadSendVariants(path payloadSendPath) []payloadSendPath {
	variants := []payloadSendPath{path}
	if path.name == "stored-envelope" || path.name == "stored-forward" {
		// Each keep header the check weighs has a cell: the keep time and key on a kept send, and
		// the first-kept time, the ask for receipts and the owed receipt on a frame forwarded to a
		// role's holder.
		receipt := Keep{For: 3 * time.Hour, Key: "every-send-key", Since: time.UnixMilli(1700000000000), Receipts: true,
			Receipt: KeptReceipt{ID: "every-send-receipt", Key: "every-send-key", Role: "every-send-role"}}
		variants = append(variants,
			keptVariant(path, "kept", KeepFor(3*time.Hour, "every-send-key"),
				"Envoy-Keep-For: 3h0m0s\r\nEnvoy-Keep-Key: every-send-key\r\n"),
			keptVariant(path, "kept-with-receipt", receipt,
				"Envoy-Keep-For: 3h0m0s\r\nEnvoy-Keep-Key: every-send-key\r\nEnvoy-Keep-Since: 1700000000000\r\nEnvoy-Keep-Receipts: true\r\n"+
					"Envoy-Receipt-Id: every-send-receipt\r\nEnvoy-Receipt-Key: every-send-key\r\nEnvoy-Receipt-Role: every-send-role\r\n"))
	}
	// Each header a check weighs has a cell whose body fits only without it: the CI lane's stored
	// publish adds Nats-Expected-Stream, and a retained raw write adds a Nats-Msg-Id.
	switch path.name {
	case "stored-envelope":
		ci := path
		ci.name = "ci"
		ci.header = "NATS/1.0\r\nNats-Expected-Stream: " + topology.CIEventsStream + "\r\nNats-Msg-Id: " + everySendMsgID + "\r\n\r\n"
		ci.send = func(ctx context.Context, c *Client, _ string, item contracts.Envelope, _ []byte) error {
			_, err := c.PublishCI(ctx, item)
			return err
		}
		variants = append(variants, ci)
	case "raw-stored-write":
		retained := path
		retained.name = "retained"
		retained.header = "NATS/1.0\r\nNats-Msg-Id: " + everySendMsgID + "\r\n\r\n"
		retained.send = func(ctx context.Context, c *Client, subject string, _ contracts.Envelope, data []byte) error {
			_, err := c.PublishRetained(ctx, subject, data, everySendMsgID)
			return err
		}
		variants = append(variants, retained)
	}
	return variants
}

// keptVariant is path's send under keep, whose headers add lines to path's header.
func keptVariant(path payloadSendPath, name string, keep Keep, lines string) payloadSendPath {
	kept := path
	kept.name = name
	kept.header = strings.TrimSuffix(path.header, "\r\n") + lines + "\r\n"
	kept.send = func(ctx context.Context, c *Client, subject string, item contracts.Envelope, _ []byte) error {
		if path.name == "stored-envelope" {
			_, err := c.PublishStoredAckKeptFor(ctx, subject, item, everySendMsgID, keep)
			return err
		}
		pending, err := c.StartRequestStoredWithin(ctx, subject, item, everySendMsgID, keep)
		if err != nil {
			return err
		}
		_, err = pending.Wait()
		return err
	}
	return kept
}

func checkOrdinaryPayloadRefusal(t *testing.T, path payloadSendPath) {
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	limit := int(client.Connection().MaxPayload())
	// Under a live context nats.go's refusal answers in the same words, so only an ended context
	// tells a path's own check from it; the relay frame has no check of its own and runs live.
	states := []string{"cancelled", "expired"}
	if path.relay {
		states = []string{"live"}
	}
	for _, state := range states {
		for _, size := range payloadOverflowSizes(path) {
			t.Run(state+"/"+size, func(t *testing.T) {
				raiseReadFloorToTheGiveUp(t)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				if state == "cancelled" {
					cancel()
				} else if state == "expired" {
					cancel()
					ctx, cancel = context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
				}
				defer cancel()
				subject := contracts.LegacyAgentSubject("ses_every_send_" + path.name)
				if path.relay {
					subject = DeliverSubject("ses_every_send")
				} else if path.name == "core" {
					subject = "every-send.core"
				}
				item, data, physical := payloadPastLimit(t, path, subject, limit, size)
				err := path.send(ctx, client, subject, item, data)
				requirePayloadRefusal(t, err, physical, limit, path.relay)
			})
		}
	}
}

func payloadOverflowSizes(path payloadSendPath) []string {
	if path.header == "" {
		return []string{"body-over-limit"}
	}
	return []string{"body-over-limit", "headers-over-limit"}
}

func payloadPastLimit(t *testing.T, path payloadSendPath, subject string, limit int, size string) (contracts.Envelope, []byte, int) {
	t.Helper()
	if limit <= len(path.header) {
		t.Fatalf("advertised max payload = %d, want room for the %d-byte header", limit, len(path.header))
	}
	body := limit + 1
	if size == "headers-over-limit" {
		body = limit - len(path.header) + 1
		if body > limit || len(path.header) == 0 {
			t.Fatalf("header-only overflow has a %d-byte body and %d-byte header against %d", body, len(path.header), limit)
		}
	}
	item := contracts.Envelope{EventID: "every-send", SourceEventID: everySendMsgID, Topic: subject, IssuedAt: 1}
	data := sizeEnvelopeJSON(t, &item, body)
	return item, data, body + len(path.header)
}

func requirePayloadRefusal(t *testing.T, err error, size, limit int, relay bool) {
	t.Helper()
	if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
		t.Fatalf("an oversized send answered %v, want ErrTooLarge and ErrRefused", err)
	}
	want := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", size, limit)
	if relay {
		want = fmt.Sprintf("a frame of %d bytes, headers included, against the server's max payload of %d bytes", size, limit)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("size refusal = %v, want it to name %q", err, want)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrWindowDeadline) {
		t.Fatalf("size refusal = %v, want the size verdict without a context or window error", err)
	}
}

func payloadWindowSend(w *window, path payloadSendPath, subject string, item contracts.Envelope) <-chan error {
	if path.request {
		return w.Request(subject, item, RequestOptions{MsgID: everySendMsgID, Timeout: heldBound})
	}
	return w.PublishStoredAsync(subject, item, everySendMsgID)
}

func payloadWindowImmediate(t *testing.T, outcome <-chan error) error {
	t.Helper()
	select {
	case err := <-outcome:
		return err
	default:
		t.Fatal("send returned before its refusal was in the outcome channel")
		return nil
	}
}

func checkWindowPayloadBeforeStall(t *testing.T, path payloadSendPath) {
	const pendingLimit = 4000
	proxy := testnats.StartProxy(t, testnats.URL(t))
	windowClock := clocktest.New(time.Unix(0, 0))
	client, err := ConnectOwningStream([]string{proxy.URL()}, answered(t, WithReplicas(1), WithWindowClock(windowClock), WithSizeCheckClock(clocktest.Held()), WithPublishAcknowledgementClock(clocktest.Held()))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	t.Cleanup(proxy.Restore)
	deadline := windowClock.Now().Add(time.Hour)
	w := client.WindowUntil(func() time.Time { return deadline }).(*window)
	const subject = "notifications.agent.ses_every_send_pending"
	limit := int(client.Connection().MaxPayload())
	proxy.FreezeServerReplies()
	for range pendingLimit {
		outcome := w.PublishStoredAsync(subject, contracts.Envelope{Topic: subject}, "")
		select {
		case err := <-outcome:
			t.Fatalf("pending-limit control answered %v before the acknowledgements were released", err)
		default:
		}
	}
	if pending := client.JS().PublishAsyncPending(); pending != pendingLimit {
		t.Fatalf("pending-limit control holds %d publishes, want %d", pending, pendingLimit)
	}
	for _, size := range payloadOverflowSizes(path) {
		t.Run(size, func(t *testing.T) {
			item, _, physical := payloadPastLimit(t, path, subject, limit, size)
			var outcome <-chan error
			testwait.Returns(t, "the oversized window send at the pending limit", func() { outcome = payloadWindowSend(w, path, subject, item) })
			requirePayloadRefusal(t, payloadWindowImmediate(t, outcome), physical, limit, false)
			if pending := client.JS().PublishAsyncPending(); pending != pendingLimit {
				t.Errorf("refused send changed the pending count to %d, want %d", pending, pendingLimit)
			}
		})
	}
	item := contracts.Envelope{Topic: subject}
	sizeEnvelopeJSON(t, &item, limit-len(path.header))
	outcome := payloadWindowSend(w, path, subject, item)
	if err := payloadWindowImmediate(t, outcome); !errors.Is(err, ErrUnavailable) || !errors.Is(err, nats.ErrTooManyStalledMsgs) {
		t.Fatalf("control: send exactly at the physical limit = %v, want the pending-limit stall", err)
	}
}

func checkRequestPayloadBeforeSubscribe(t *testing.T, path payloadSendPath) {
	srv, uri := testnats.Start(t)
	direct := testnats.Connect(t, uri)
	account := testnats.ConnAccount(t, direct)
	monitorTransport := &http.Transport{}
	t.Cleanup(monitorTransport.CloseIdleConnections)
	monitorClient := &http.Client{Transport: monitorTransport}
	hold := testnats.StartHandshakeHold(t, uri)
	windowClock := clocktest.New(time.Unix(0, 0))
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1), WithWindowClock(windowClock), WithSizeCheckClock(clocktest.Held()))...)
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	conn := client.Connection()
	limit := int(conn.MaxPayload())
	for _, size := range payloadOverflowSizes(path) {
		t.Run(size, func(t *testing.T) {
			deadline := windowClock.Now().Add(time.Hour)
			w := client.WindowUntil(func() time.Time { return deadline }).(*window)
			const subject = "notifications.agent.ses_every_send_request"
			item, _, physical := payloadPastLimit(t, path, subject, limit, size)
			if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush before the subscription count: %v", err)
			}
			before := payloadSubscriptionInserts(t, monitorClient, srv.MonitorURL(), account)
			entered, proceed := make(chan struct{}), make(chan struct{})
			proceedOnce := sync.OnceFunc(func() { close(proceed) })
			t.Cleanup(proceedOnce)
			subscribed := func() {
				close(entered)
				<-proceed
			}
			w.requestSubscribed.Store(&subscribed)
			outcomes := make(chan (<-chan error), 1)
			go func() { outcomes <- payloadWindowSend(w, path, subject, item) }()
			var outcome <-chan error
			seamRan := false
			select {
			case <-entered:
				seamRan = true
				hold.HoldReconnectUntilEnded(t, conn)
				proceedOnce()
				outcome = testwait.Receive(t, "the request during the held handshake", outcomes)
				releaseUntilConnected(t, hold, conn)
			case outcome = <-outcomes:
			case <-testwait.Context(t).Done():
				t.Fatal("oversized request neither returned nor subscribed before the shared give-up")
			}
			if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush after the refused request: %v", err)
			}
			if after := payloadSubscriptionInserts(t, monitorClient, srv.MonitorURL(), account); after != before {
				t.Errorf("refused request subscribed before its size check: account num_inserts = %d, want unchanged %d", after, before)
			}
			if seamRan {
				t.Error("refused request reached requestSubscribed and its held handshake")
			}
			requirePayloadRefusal(t, payloadWindowImmediate(t, outcome), physical, limit, false)
		})
	}
}

// checkForwardPayloadBeforeSubscribe sends each oversized forward under a live context on a server
// of its own, whose account's subscription count no other test moves.
func checkForwardPayloadBeforeSubscribe(t *testing.T, path payloadSendPath) {
	srv, uri := testnats.Start(t)
	direct := testnats.Connect(t, uri)
	account := testnats.ConnAccount(t, direct)
	monitorTransport := &http.Transport{}
	t.Cleanup(monitorTransport.CloseIdleConnections)
	monitorClient := &http.Client{Transport: monitorTransport}
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	limit := int(conn.MaxPayload())
	for _, size := range payloadOverflowSizes(path) {
		t.Run(size, func(t *testing.T) {
			subject := contracts.LegacyAgentSubject("ses_every_send_forward_count")
			item, data, physical := payloadPastLimit(t, path, subject, limit, size)
			if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush before the subscription count: %v", err)
			}
			before := payloadSubscriptionInserts(t, monitorClient, srv.MonitorURL(), account)
			err := path.send(testwait.Context(t), client, subject, item, data)
			if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush after the refused forward: %v", err)
			}
			if after := payloadSubscriptionInserts(t, monitorClient, srv.MonitorURL(), account); after != before {
				t.Errorf("refused forward subscribed before its size check: account num_inserts = %d, want unchanged %d", after, before)
			}
			requirePayloadRefusal(t, err, physical, limit, false)
		})
	}
}

func payloadSubscriptionInserts(t *testing.T, client *http.Client, monitor, account string) uint64 {
	t.Helper()
	endpoint := monitor + "/subsz?acc=" + url.QueryEscape(account)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatalf("make subscription-count request: %v", err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("read subscription inserts: %v", err)
	}
	defer response.Body.Close()
	var stats struct {
		NumInserts *uint64 `json:"num_inserts"`
	}
	if err := json.NewDecoder(response.Body).Decode(&stats); err != nil || response.StatusCode != http.StatusOK || stats.NumInserts == nil {
		t.Fatalf("subscription inserts: HTTP %d, num_inserts %v, decode %v", response.StatusCode, stats.NumInserts, err)
	}
	return *stats.NumInserts
}

func checkWindowPayloadDeadline(t *testing.T, path payloadSendPath, state string) {
	raiseReadFloorToTheGiveUp(t)
	windowClock := clocktest.New(time.Unix(0, 0))
	client, hold := heldHandshakeClient(t, answered(t, WithReplicas(1), WithWindowClock(windowClock), WithSizeCheckClock(clocktest.Held()))...)
	deadline := windowClock.Now().Add(time.Minute)
	w := client.WindowUntil(func() time.Time { return deadline }).(*window)
	var pinned error
	testwait.Returns(t, "pin the live window with its probe", func() { pinned = w.Probe(publishAcknowledgementTimeout) })
	if pinned != nil || w.conn == nil {
		t.Fatalf("control: pin the live window = %v, connection %p", pinned, w.conn)
	}
	const subject = "notifications.agent.ses_every_send_deadline"
	item, _, _ := payloadPastLimit(t, path, subject, int(w.conn.MaxPayload()), "body-over-limit")
	outcomes := make(chan (<-chan error), 1)
	if state == "pinned-then-spent" {
		windowClock.Set(deadline)
		go func() { outcomes <- payloadWindowSend(w, path, subject, item) }()
	} else {
		release := hold.HoldWriteLockUnfrozen(t, w.conn)
		go func() { outcomes <- payloadWindowSend(w, path, subject, item) }()
		windowClock.AwaitArmedAt(t, "the size read's bound at the window deadline", deadline)
		windowClock.Set(deadline.Add(time.Millisecond))
		release()
	}
	outcome := testwait.Receive(t, "the oversized send on the expired window", outcomes)
	err := payloadWindowImmediate(t, outcome)
	if !errors.Is(err, ErrWindowDeadline) || errors.Is(err, ErrTooLarge) || errors.Is(err, ErrRefused) {
		t.Fatalf("oversized send on a window %s = %v, want ErrWindowDeadline without ErrTooLarge or ErrRefused", state, err)
	}
}
