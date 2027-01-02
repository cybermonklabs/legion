package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type durableReadAnswer struct {
	info *natsgo.ConsumerInfo
	err  error
	took time.Duration
}

// A receive loop's read of its durable whose first request no server answers sends the request
// again a second later, and takes the repeat's answer: a take-over that loses one answer of NATS
// waits about a second for the durable, not the read's 10 s bound and the poll after it. Each row
// reads the durable through a proxy that keeps the first CONSUMER.INFO of it from the server and
// drops it, as a server lost with the active pod's node would, under a context with no deadline,
// as the take-over's read is. The rows cover both forms of the read: the plain one, and the one
// that takes the server's time with the answer for the bind's evidence. It catches a read that
// sends its request once and waits out its bound, and one that sends it again only near its end.
func TestADurableReadWhoseFirstRequestIsLostIsAnsweredByItsRepeat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		acquisition func() *bindAcquisition
	}{
		{"the plain read", func() *bindAcquisition { return nil }},
		{"the read that takes the server's time for the bind's evidence", func() *bindAcquisition { return (&bindEvidenceHolder{}).acquire() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			proxy := testnats.StartProxy(t, testnats.URL(t))
			client, err := bus.ConnectOwningStream([]string{proxy.URL()}, bus.WithReplicas(1))
			if err != nil {
				t.Fatalf("connect through the proxy: %v", err)
			}
			t.Cleanup(client.Close)
			const consumer = "listener-lost-durable-read"
			config := listenerDurableConfig(client, consumer)
			if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
				t.Fatalf("create the durable: %v", err)
			}
			subject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer
			before := len(proxy.Traffic().APIRequests)
			lost := proxy.Withhold(subject, "")
			t.Cleanup(lost.Release)

			answers := make(chan durableReadAnswer, 1)
			go func() {
				began := time.Now()
				info, err := readListenerDurable(t.Context(), client, consumer, row.acquisition(), "")
				answers <- durableReadAnswer{info: info, err: err, took: time.Since(began)}
			}()
			testwait.Receive(t, "the proxy to keep the read's first request from the server", lost.Held())
			lost.Drop()
			answer := testwait.Receive(t, "the read of the durable whose first request was lost", answers)

			var sent []time.Time
			for _, request := range proxy.Traffic().APIRequests[before:] {
				if request.Subject == subject {
					sent = append(sent, request.At)
				}
			}
			t.Logf("the read answered after %s; it sent %d requests, at %v after the first", answer.took.Round(time.Millisecond), len(sent), sinceFirst(sent))
			if answer.err != nil || answer.info == nil || answer.info.Name != consumer {
				t.Fatalf("the read whose first request was lost answered (%+v, %v) after %s, want the durable %s",
					answer.info, answer.err, answer.took.Round(time.Millisecond), consumer)
			}
			if len(sent) != 2 {
				t.Fatalf("the read sent %d requests (%v after the first), want the lost one and one repeat that the server answered", len(sent), sinceFirst(sent))
			}
			if gap := sent[1].Sub(sent[0]); gap < 900*time.Millisecond {
				t.Fatalf("the read sent its repeat %s after the lost request, want about a second after it", gap.Round(time.Millisecond))
			}
			if answer.took >= 3*time.Second {
				t.Fatalf("the read answered %s after it began, want its first repeat's answer, about a second after the lost request", answer.took.Round(time.Millisecond))
			}
		})
	}
}

// A read of the durable leaves each request it sent open until one is answered, so an answer to
// its first request that comes once the repeat has gone out is the read's, as it would have been
// had the read sent that request alone: a slow server's answer is not thrown away for a repeat the
// server has not answered. It catches a read that gives a request up when it sends the next one.
func TestADurableReadTakesItsFirstRequestsAnswerThatComesAfterTheRepeat(t *testing.T) {
	t.Parallel()
	want := &natsgo.ConsumerInfo{Name: "listener-slow-answer"}
	repeated := make(chan struct{})
	var sends atomic.Int32
	read := func(ctx context.Context) (*natsgo.ConsumerInfo, time.Time, error) {
		switch sends.Add(1) {
		case 1:
			select {
			case <-repeated:
				return want, time.Time{}, nil
			case <-ctx.Done():
				return nil, time.Time{}, ctx.Err()
			}
		case 2:
			close(repeated)
		}
		<-ctx.Done()
		return nil, time.Time{}, ctx.Err()
	}
	info, _, err := readDurableAgain(t.Context(), read)
	if err != nil || info != want {
		t.Fatalf("the read whose first request was answered after its repeat went out answered (%+v, %v), want that first answer %+v", info, err, want)
	}
	if sent := sends.Load(); sent != 2 {
		t.Fatalf("the read sent %d requests, want the first and the one repeat it had sent when the first was answered", sent)
	}
}

// A read of the durable that its first request answers with an error, the server's or a lost
// connection's, ends at once with that error and sends no repeat: the receive loop sees a missing
// durable or a lost connection as soon as before, and a repeat is only for a request no one
// answers. It catches a read that waits through error answers for one that succeeds.
func TestADurableReadEndsAtItsFirstErrorAnswer(t *testing.T) {
	t.Parallel()
	for _, answer := range []error{natsgo.ErrConsumerNotFound, natsgo.ErrConnectionClosed} {
		t.Run(answer.Error(), func(t *testing.T) {
			t.Parallel()
			var sends atomic.Int32
			read := func(context.Context) (*natsgo.ConsumerInfo, time.Time, error) {
				sends.Add(1)
				return nil, time.Time{}, answer
			}
			began := time.Now()
			info, _, err := readDurableAgain(t.Context(), read)
			took := time.Since(began)
			if !errors.Is(err, answer) || info != nil {
				t.Fatalf("the read whose first request was answered %v returned (%+v, %v), want that error", answer, info, err)
			}
			if sent := sends.Load(); sent != 1 || took >= 500*time.Millisecond {
				t.Fatalf("the read answered %v sent %d requests and returned after %s, want 1 request and a return within 500ms", answer, sent, took)
			}
		})
	}
}

func TestADurableReadWhoseRequestsAreAllHeldEndsWithItsContext(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 1+len(durableReadRepeatsAfter))
	release := make(chan struct{})
	defer close(release)
	read := func(context.Context) (*natsgo.ConsumerInfo, time.Time, error) {
		started <- struct{}{}
		<-release
		return &natsgo.ConsumerInfo{Name: "listener-held-read"}, time.Now(), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	answers := make(chan durableAnswer, 1)
	go func() {
		info, at, err := readDurableAgain(ctx, read)
		answers <- durableAnswer{info: info, at: at, err: err}
	}()
	testwait.Receive(t, "the read's first request to be held", started)
	cancel()
	answer, ended := testwait.Within(answers, time.Second)
	if !ended {
		t.Fatalf("the read whose every request was held had not returned a second after its context ended, want the context's end at once")
	}
	if !errors.Is(answer.err, context.Canceled) || answer.info != nil || !answer.at.IsZero() {
		t.Fatalf("the read whose every request was held past its context's end answered (%+v, %s, %v), want the context's end", answer.info, answer.at, answer.err)
	}
}

func sinceFirst(times []time.Time) []time.Duration {
	gaps := make([]time.Duration, len(times))
	for index, at := range times {
		gaps[index] = at.Sub(times[0]).Round(time.Millisecond)
	}
	return gaps
}
