package cipherclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

type senderTimeouts struct {
	*clocktest.Fake
	requested chan time.Duration
	released  atomic.Int64
}

func (c *senderTimeouts) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	c.requested <- bound
	bounded, cancel := c.Fake.WithTimeout(ctx, bound)
	return bounded, func() {
		c.released.Add(1)
		cancel()
	}
}

type senderHeldBody struct {
	ctx     context.Context
	reading chan context.Context
	closed  atomic.Bool
}

func (b *senderHeldBody) Read([]byte) (int, error) {
	b.reading <- b.ctx
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *senderHeldBody) Close() error {
	b.closed.Store(true)
	return nil
}

type senderObservedBody struct {
	io.Reader
	ctx              context.Context
	read             bool
	closed           bool
	endedBeforeClose error
}

func (b *senderObservedBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	b.read = true
	return b.Reader.Read(p)
}

func (b *senderObservedBody) Close() error {
	b.closed = true
	b.endedBeforeClose = b.ctx.Err()
	return nil
}

func TestTheInjectedSenderBoundHoldsThroughTheResponseBody(t *testing.T) {
	t.Parallel()
	for _, earlierParent := range []bool{false, true} {
		t.Run(map[bool]string{false: "sender deadline", true: "earlier parent"}[earlierParent], func(t *testing.T) {
			fake := clocktest.Held()
			timers := &senderTimeouts{Fake: fake, requested: make(chan time.Duration, 1)}
			body := &senderHeldBody{reading: make(chan context.Context, 1)}
			transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				if r.Body != nil {
					_ = r.Body.Close()
				}
				if r.Header.Get("DPoP") == "" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
					t.Error("sender lost its signed form request")
				}
				body.ctx = r.Context()
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body, Request: r}, nil
			})
			client, err := NewWithTimeouts(Config{BrokerURL: cipheraddr.New("https://broker.example"), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: transport}}, timers)
			if err != nil {
				t.Fatal(err)
			}
			parent := testwait.Context(t)
			if earlierParent {
				var cancel context.CancelFunc
				parent, cancel = fake.WithTimeout(parent, 3*time.Second)
				defer cancel()
			}
			result := make(chan error, 1)
			go func() {
				_, _, err := client.send(parent, url.Values{"grant_type": {GrantTypeTokenExchange}})
				result <- err
			}()
			readCtx := testwait.Receive(t, "the sender to read the response body", body.reading)
			if got := testwait.Receive(t, "the sender's requested span", timers.requested); got != 30*time.Second {
				t.Fatalf("sender requested %s; want 30s", got)
			}
			if readCtx.Err() != nil || timers.released.Load() != 0 || body.closed.Load() {
				t.Fatal("the sender released the span or body at headers")
			}
			span := 30 * time.Second
			if earlierParent {
				span = 3 * time.Second
			}
			fake.Advance(span)
			if err := testwait.Receive(t, "the sender's canceled body read", result); err == nil || !errors.Is(err, readCtx.Err()) {
				t.Fatalf("send = %v; want the wrapped body context error %v", err, readCtx.Err())
			}
			if !body.closed.Load() || timers.released.Load() != 1 || len(fake.Armed()) != 0 {
				t.Fatalf("closed=%t releases=%d timers=%v", body.closed.Load(), timers.released.Load(), fake.Armed())
			}
		})
	}
}

func TestTheInjectedSenderReleasesOnTransportFailureAndParentCancellation(t *testing.T) {
	t.Parallel()
	for _, cancelParent := range []bool{false, true} {
		t.Run(map[bool]string{false: "transport error", true: "parent cancellation"}[cancelParent], func(t *testing.T) {
			fake := clocktest.Held()
			timers := &senderTimeouts{Fake: fake, requested: make(chan time.Duration, 1)}
			entered := make(chan context.Context, 1)
			failed := errors.New("exchange transport failed")
			transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				entered <- r.Context()
				if cancelParent {
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				return nil, failed
			})
			client, err := NewWithTimeouts(Config{BrokerURL: cipheraddr.New("https://broker.example"), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: transport}}, timers)
			if err != nil {
				t.Fatal(err)
			}
			parent, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			result := make(chan error, 1)
			go func() { _, _, err := client.send(parent, nil); result <- err }()
			ctx := testwait.Receive(t, "the exchange transport", entered)
			want := failed
			if cancelParent {
				cancel()
				want = context.Canceled
			}
			if err := testwait.Receive(t, "send's error", result); !errors.Is(err, want) {
				t.Fatalf("send = %v; want wrapped %v", err, want)
			}
			if ctx.Err() == nil || timers.released.Load() != 1 || len(fake.Armed()) != 0 {
				t.Fatalf("context=%v releases=%d timers=%v", ctx.Err(), timers.released.Load(), fake.Armed())
			}
		})
	}
}

func TestOrdinaryAndNilInjectedSendersKeepTheProductionDeadline(t *testing.T) {
	t.Parallel()
	for _, injected := range []bool{false, true} {
		t.Run(map[bool]string{false: "New", true: "NewWithTimeouts nil"}[injected], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var sent context.Context
				var body *senderObservedBody
				started := time.Now()
				transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
					_ = r.Body.Close()
					sent = r.Context()
					deadline, ok := sent.Deadline()
					if !ok || !deadline.Equal(started.Add(30*time.Second)) {
						t.Errorf("sender's deadline is %s, present=%t; want its 30s production bound", deadline, ok)
					}
					body = &senderObservedBody{ctx: sent, Reader: strings.NewReader(`{}`)}
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body, Request: r}, nil
				})
				cfg := Config{BrokerURL: cipheraddr.New("https://broker.example"), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: transport}}
				client, err := New(cfg)
				if injected {
					client, err = NewWithTimeouts(cfg, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := client.send(context.Background(), nil); err != nil {
					t.Fatal(err)
				}
				if body == nil || !body.read || !body.closed || body.endedBeforeClose != nil {
					t.Fatalf("sender response body = %+v; want read and closed before cancellation", body)
				}
				if sent == nil || sent.Err() != context.Canceled {
					t.Fatalf("sender context was not released after the body: %v", sent)
				}
			})
		})
	}
}

func TestAnArmedTokenWaitingOnAHeldTradeReturnsWithItsCanceledParent(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	trading, release := make(chan context.Context, 1), make(chan struct{})
	var trades atomic.Int64
	transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		if trades.Add(1) == 1 {
			trading <- r.Context()
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: r,
			Body: io.NopCloser(strings.NewReader(`{"access_token":"$EXAMPLE_TOKEN","token_type":"DPoP","expires_in":3600}`))}, nil
	})
	client, err := NewWithTimeouts(Config{BrokerURL: cipheraddr.New("https://broker.example"), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: transport}}, fake)
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		token *Token
		err   error
	}
	firstParent := testwait.Context(t)
	releaseFirst := sync.OnceFunc(func() { close(release) })
	firstReturned := make(chan struct{})
	var first answer
	t.Cleanup(func() {
		releaseFirst()
		testwait.ReceiveInCleanup(t, "the first Token to return once its held trade is released", firstReturned)
	})
	go func() {
		defer close(firstReturned)
		first.token, first.err = client.Token(firstParent)
	}()
	trade := testwait.Receive(t, "the first Token's cold trade to reach the broker", trading)

	parent, cancel := context.WithCancel(testwait.Context(t))
	second := make(chan answer, 1)
	go func() {
		token, err := client.Token(parent)
		second <- answer{token, err}
	}()
	cancel()
	got := testwait.Receive(t, "the second Token to return with its canceled parent while the first trade is held", second)
	if got.token != nil || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("the second Token = %+v, %v; want its parent's cancellation", got.token, got.err)
	}
	select {
	case <-firstReturned:
		t.Fatalf("the first Token = %+v, %v before its trade was released; want it still waiting on the broker", first.token, first.err)
	default:
	}
	if trade.Err() != nil || trades.Load() != 1 {
		t.Fatalf("the held trade's context is %v and the broker saw %d trades; want the first trade alone, still live", trade.Err(), trades.Load())
	}

	releaseFirst()
	testwait.Receive(t, "the first Token to return once its trade is released", firstReturned)
	if first.err != nil || first.token == nil || first.token.AccessToken != "$EXAMPLE_TOKEN" {
		t.Fatalf("the first Token = %+v, %v; want the held trade's token", first.token, first.err)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("the released trade left sender timers armed at %v", armed)
	}
	testwait.Returns(t, "a later Token to take the gate the canceled wait gave up", func() {
		if token, err := client.Token(t.Context()); err != nil || token.AccessToken != "$EXAMPLE_TOKEN" || trades.Load() != 1 {
			t.Errorf("a later Token = %+v, %v after %d trades; want the token in hand and no other trade", token, err, trades.Load())
		}
	})
}
