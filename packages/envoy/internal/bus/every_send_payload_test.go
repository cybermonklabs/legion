//go:build testhooks

package bus

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type payloadSendPath struct {
	name, header string
	send         func(context.Context, *Client, string, contracts.Envelope) error
}

const everySendMsgID = "every-send-id"

func TestEverySendHoldsItsSizeCheckUnderEachHeaderAndWindowDeadline(t *testing.T) {
	t.Parallel()
	receipt := Keep{For: 3 * time.Hour, Key: "every-send-key", Since: time.UnixMilli(1700000000000), Receipts: true,
		Receipt: KeptReceipt{ID: "every-send-receipt", Key: "every-send-key", Role: "every-send-role"}}
	const msgIDLine = "NATS/1.0\r\nNats-Msg-Id: " + everySendMsgID + "\r\n"
	const keptLines = "Envoy-Keep-For: 3h0m0s\r\nEnvoy-Keep-Key: every-send-key\r\n"
	const receiptLines = keptLines + "Envoy-Keep-Since: 1700000000000\r\nEnvoy-Keep-Receipts: true\r\n" +
		"Envoy-Receipt-Id: every-send-receipt\r\nEnvoy-Receipt-Key: every-send-key\r\nEnvoy-Receipt-Role: every-send-role\r\n"
	forward := func(keep Keep) func(context.Context, *Client, string, contracts.Envelope) error {
		return func(ctx context.Context, c *Client, subject string, item contracts.Envelope) error {
			pending, err := c.StartRequestStoredWithin(ctx, subject, item, everySendMsgID, keep)
			if err != nil {
				return err
			}
			_, err = pending.Wait()
			return err
		}
	}
	for _, path := range []payloadSendPath{
		{
			name:   "stored-envelope-kept-with-receipt",
			header: msgIDLine + receiptLines + "\r\n",
			send: func(ctx context.Context, c *Client, subject string, item contracts.Envelope) error {
				_, err := c.PublishStoredAckKeptFor(ctx, subject, item, everySendMsgID, receipt)
				return err
			},
		},
		{
			name:   "ci",
			header: "NATS/1.0\r\nNats-Expected-Stream: " + topology.CIEventsStream + "\r\nNats-Msg-Id: " + everySendMsgID + "\r\n\r\n",
			send: func(ctx context.Context, c *Client, _ string, item contracts.Envelope) error {
				_, err := c.PublishCI(ctx, item)
				return err
			},
		},
		{name: "stored-forward-kept", header: msgIDLine + keptLines + "\r\n", send: forward(KeepFor(3*time.Hour, "every-send-key"))},
		{name: "stored-forward-kept-with-receipt", header: msgIDLine + receiptLines + "\r\n", send: forward(receipt)},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			checkOrdinaryPayloadRefusal(t, path)
		})
	}
	for _, request := range []bool{false, true} {
		name := "window-send"
		if request {
			name = "window-request"
		}
		t.Run(name+"/deadline-passes-during-size-check", func(t *testing.T) {
			t.Parallel()
			checkWindowPayloadDeadline(t, request)
		})
	}
}

func checkOrdinaryPayloadRefusal(t *testing.T, path payloadSendPath) {
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	limit := int(client.Connection().MaxPayload())
	if limit <= len(path.header) {
		t.Fatalf("advertised max payload = %d, want room for the %d-byte header", limit, len(path.header))
	}
	for _, state := range []string{"cancelled", "expired"} {
		for _, size := range []struct {
			name string
			body int
		}{{"body-over-limit", limit + 1}, {"headers-over-limit", limit - len(path.header) + 1}} {
			t.Run(state+"/"+size.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(testwait.Context(t))
				cancel()
				if state == "expired" {
					ctx, cancel = context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
					defer cancel()
				}
				subject := contracts.LegacyAgentSubject("ses_every_send_" + path.name)
				item := contracts.Envelope{EventID: "every-send", SourceEventID: everySendMsgID, Topic: subject, IssuedAt: 1}
				sizeEnvelopeJSON(t, &item, size.body)
				err := path.send(ctx, client, subject, item)
				if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
					t.Fatalf("an oversized send answered %v, want ErrTooLarge and ErrRefused", err)
				}
				if want := sizeText(size.body+len(path.header), limit); !strings.Contains(err.Error(), want) {
					t.Fatalf("size refusal = %v, want it to name %q", err, want)
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("size refusal = %v, want the size verdict without the context's error", err)
				}
			})
		}
	}
}

func checkWindowPayloadDeadline(t *testing.T, request bool) {
	windowClock := clocktest.New(time.Unix(0, 0))
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1), WithWindowClock(windowClock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	const subject = "notifications.agent.ses_every_send_deadline"
	item := contracts.Envelope{EventID: "every-send-deadline", SourceEventID: everySendMsgID, Topic: subject, IssuedAt: 1}
	sizeEnvelopeJSON(t, &item, int(client.Connection().MaxPayload())+1)
	deadline := windowClock.Now().Add(time.Minute)
	send := func(w *window) error {
		if request {
			return payloadWindowImmediate(t, w.Request(subject, item, RequestOptions{MsgID: everySendMsgID, Timeout: heldBound}))
		}
		return payloadWindowImmediate(t, w.PublishStoredAsync(subject, item, everySendMsgID, nil))
	}

	live := client.WindowUntil(func() time.Time { return deadline }).(*window)
	if err := send(live); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("control: the oversized send on a live window = %v, want ErrTooLarge", err)
	}

	passing := client.WindowUntil(func() time.Time { return deadline }).(*window)
	passed := func() { windowClock.Set(deadline.Add(time.Millisecond)) }
	passing.sizeCheckAnswered.Store(&passed)
	if err := send(passing); !errors.Is(err, ErrWindowDeadline) || errors.Is(err, ErrTooLarge) || errors.Is(err, ErrRefused) {
		t.Fatalf("the oversized send on a window whose deadline passed during its size check = %v, want ErrWindowDeadline without ErrTooLarge or ErrRefused", err)
	}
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
