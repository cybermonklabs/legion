package bus

import (
	"io"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

const publishersBeside = 8

const timedInFlight = 100

const windowBenchPayload = `{"id":4711,"type":"comment.created","issue_key":"INFRA-1",` +
	`"project":"INFRA","actor":{"kind":"session","id":"ses_window_bench"},` +
	`"payload":{"id":"9b1c2f4e-5d6a-4b7c-8e9f-0a1b2c3d4e5f","body":"The window sends a lane's ` +
	`events as one batch, and the stream stores them in order and never past a missing message.",` +
	`"reply_to":"","ask_id":""},"created_at":"2026-12-23T15:53:40.123456Z","quiet":false}`

// BenchmarkAWindowSendBesideConcurrentPublishes is the work a send of a pinned window does on the
// goroutine that issues it, to the call's return and not to the stream's answer, while
// publishersBeside other windows of the same client publish without pause. Its rows split that
// work: the whole send (window.send), the send's own steps without its size check against the
// limit the window keeps (window.sendMessage, then window.writeMessage), and the read of the
// connection's max payload a window makes once.
//
// A row's ns/op is the time spent inside the timed call alone, read around each call: the
// envelope's making, the wait for room among the unanswered sends and the hand-off of the answer
// to the goroutine that reads it are left out. Each run of a row purges the stream first, so no
// run sends into a fuller store than another, and every envelope is one the stream has not seen,
// so it stores each and skips none as a repeat.
func BenchmarkAWindowSendBesideConcurrentPublishes(b *testing.B) {
	client, err := ConnectOwningStream([]string{testnats.URL(b)},
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		b.Fatalf("connect owning the stream: %v", err)
	}
	b.Cleanup(client.Close)
	var made atomic.Uint64
	next := func() contracts.Envelope { return windowBenchEnvelope(made.Add(1)) }

	b.Run("the window's send", func(b *testing.B) {
		timeWindowSends(b, client, next, func(w *window, item contracts.Envelope) (sendOutcome, error) {
			return w.send(item.Topic, item, StoredMsgID(item), nil)
		})
	})
	b.Run("without the max-payload read", func(b *testing.B) {
		timeWindowSends(b, client, next, func(w *window, item contracts.Envelope) (sendOutcome, error) {
			msg, err := w.sendMessage(item.Topic, item, StoredMsgID(item), nil)
			if err != nil {
				return nil, err
			}
			if err := w.pinToSend(); err != nil {
				return nil, err
			}
			return w.writeMessage(msg)
		})
	})
	b.Run("the max-payload read alone", func(b *testing.B) {
		stop := besidePublishes(b, client, next)
		defer stop()
		var spent time.Duration
		for b.Loop() {
			began := time.Now()
			limit := client.payloadLimit()
			spent += time.Since(began)
			if limit <= 0 {
				b.Fatalf("the max-payload read = %d, want the server's max payload", limit)
			}
		}
		reportTimed(b, spent)
	})
}

func timeWindowSends(b *testing.B, client *Client, next func() contracts.Envelope, send func(*window, contracts.Envelope) (sendOutcome, error)) {
	stop := besidePublishes(b, client, next)
	defer stop()
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		b.Fatalf("pin the timed window: %v", err)
	}
	answers := make(chan sendOutcome, timedInFlight)
	var reader sync.WaitGroup
	reader.Go(func() {
		failed := false
		for answer := range answers {
			if _, _, err := answer(); err != nil && !failed {
				failed = true
				b.Errorf("the stream's answer to a timed send: %v", err)
			}
		}
	})
	defer func() {
		close(answers)
		reader.Wait()
	}()
	var spent time.Duration
	for b.Loop() {
		item := next()
		began := time.Now()
		answer, err := send(w, item)
		spent += time.Since(began)
		if err != nil {
			b.Fatalf("a timed send of %s: %v", item.EventID, err)
		}
		answers <- answer
	}
	reportTimed(b, spent)
}

func besidePublishes(b *testing.B, client *Client, next func() contracts.Envelope) (stop func()) {
	b.Helper()
	if err := client.JS().PurgeStream(Stream); err != nil {
		b.Fatalf("purge the stream: %v", err)
	}
	done := make(chan struct{})
	var publishers sync.WaitGroup
	for range publishersBeside {
		publishers.Go(func() {
			w := client.WindowUntil(nil)
			for {
				select {
				case <-done:
					return
				default:
				}
				item := next()
				if err := <-w.PublishAsync(item); err != nil {
					b.Errorf("a publish beside the timed calls, of %s: %v", item.EventID, err)
					return
				}
			}
		})
	}
	return func() {
		close(done)
		publishers.Wait()
	}
}

func reportTimed(b *testing.B, spent time.Duration) {
	b.ReportMetric(float64(spent.Nanoseconds())/float64(b.N), "ns/op")
}

func windowBenchEnvelope(n uint64) contracts.Envelope {
	id := "dispatch-" + strconv.FormatUint(n, 10)
	return contracts.Envelope{
		EventID: id, Source: "dispatch", SourceEventID: strconv.FormatUint(n, 10),
		Topic: contracts.LegacyDispatchIssueSubject("INFRA-1", "comment.created"), DedupeKey: id,
		IssuedAt: 1798041220123, PayloadSummary: "INFRA-1: a comment was posted", Payload: windowBenchPayload, TraceID: id,
	}
}
