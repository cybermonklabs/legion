package onepassword_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// A refusal still makes a client call, so the fake and Postgres both count it.
// Delay advances the same clock that the store uses for the next reload tick.
type listRefusals struct {
	onepassword.Client
	clock *clocktest.Fake
	left  int
	delay time.Duration
	calls int
}

func (c *listRefusals) List(ctx context.Context) ([]onepassword.Overview, error) {
	c.calls++
	items, err := c.Client.List(ctx)
	if err == nil && c.left > 0 {
		c.left--
		c.clock.Advance(c.delay)
		return nil, fmt.Errorf("%w: transient List refusal", onepassword.ErrDenied)
	}
	return items, err
}

func TestATransientReloadFailureDoesNotBlockHealthyValueReads(t *testing.T) {
	for _, blip := range []bool{false, true} {
		t.Run(fmt.Sprintf("blip_%t", blip), func(t *testing.T) {
			r := newBudgetRig(t, 900)
			ctx := context.Background()
			client := &listRefusals{Client: r.fake, clock: r.clock}
			s := onepassword.New(client, testVault, onepassword.NewBudget(r.db, 900, r.clock.Now, nil), r.clock.Now)
			source := onepassword.Source(testVault, r.ids[0])
			failedReads, failedReloads := 0, 0
			first, last := time.Duration(-1), time.Duration(-1)
			for at := time.Duration(0); at < 30*time.Minute; at += 10 * time.Second {
				if at == 10*time.Minute && blip {
					client.left = 1
				}
				if at%(5*time.Minute) == 0 {
					if _, err := s.List(ctx, testPrefix, secretstore.ReadOptions{}); err != nil {
						failedReloads++
					}
				}
				value, err := s.Read(ctx, source, secretstore.ReadOptions{})
				if err != nil {
					failedReads++
					if first < 0 {
						first = at
					}
					last = at
				} else if value.Text != "a-key-value" {
					t.Fatalf("value at %s = %q", at, value)
				}
				r.clock.Advance(10 * time.Second)
			}
			wantReloads := 0
			if blip {
				wantReloads = 1
			}
			if failedReloads != wantReloads || failedReads != 0 {
				t.Errorf("failed reloads=%d, want %d; failed reads=%d from %s to %s, want 0", failedReloads, wantReloads, failedReads, first, last)
			}
			if r.count(t) != r.fake.Requests() {
				t.Fatal("a refusal was not counted")
			}
			t.Logf("failed reloads=%d; failed value reads=%d from %s to %s", failedReloads, failedReads, first, last)
		})
	}
}

func TestSlowListFailuresDoNotSkipTheNextReloadTick(t *testing.T) {
	for _, failures := range []int{1, 4} {
		t.Run(fmt.Sprintf("failures_%d", failures), func(t *testing.T) {
			at := clocktest.New(time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC))
			fake := &onepasswordtest.Fake{Now: at.Now}
			fake.Hold(onepassword.Item{Title: testPrefix + "a-key", Credential: "v", Cipher: owned()})
			client := &listRefusals{Client: fake, clock: at, left: failures, delay: time.Second}
			s := onepassword.New(client, testVault, onepassword.Unlimited, at.Now)
			ctx := context.Background()
			start := at.Now()
			for i := range failures {
				at.Set(start.Add(time.Duration(i) * 5 * time.Minute))
				if _, err := s.List(ctx, testPrefix, secretstore.ReadOptions{}); err == nil {
					t.Fatalf("refused reload %d answered success", i)
				}
				if client.calls != i+1 {
					t.Fatalf("reload %d made no client call: %d calls", i, client.calls)
				}
			}
			tick := start.Add(time.Duration(failures) * 5 * time.Minute)
			at.Set(tick)
			ls, err := s.List(ctx, testPrefix, secretstore.ReadOptions{})
			if err != nil || len(ls) != 1 || client.calls != failures+1 {
				t.Fatalf("next five-minute tick: %d items, %v, %d calls; want 1 item and call %d", len(ls), err, client.calls, failures+1)
			}
			// Recovery resets the consecutive-failure delay: another isolated failure
			// must be retried after a minute, not after the previous capped interval.
			client.left = 1
			tick = tick.Add(5 * time.Minute)
			at.Set(tick)
			if _, err := s.List(ctx, testPrefix, secretstore.ReadOptions{}); err == nil {
				t.Fatal("second isolated refusal answered success")
			}
			at.Set(tick.Add(time.Minute))
			if _, err := s.List(ctx, testPrefix, secretstore.ReadOptions{}); err != nil || client.calls != failures+3 {
				t.Fatalf("first retry after recovery: error=%v calls=%d, want %d", err, client.calls, failures+3)
			}
			t.Logf("%d one-second failures retried on the next tick; recovery resets the delay", failures)
		})
	}
}

type delayedBudget struct {
	clock *clocktest.Fake
	delay time.Duration
}

func (b delayedBudget) Spend(context.Context, onepassword.Spending, int) (bool, error) {
	b.clock.Advance(b.delay)
	return true, nil
}

func TestBudgetAndListLatencyDoNotSkipTheNextReloadTick(t *testing.T) {
	for _, delay := range []time.Duration{0, 5 * time.Millisecond} {
		t.Run(fmt.Sprintf("spend_%s", delay), func(t *testing.T) {
			clock := clocktest.New(time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC))
			fake := &onepasswordtest.Fake{Now: clock.Now}
			fake.Hold(onepassword.Item{Title: testPrefix + "a-key", Credential: "v", Cipher: owned()})
			client := &listRefusals{Client: fake, clock: clock, left: 100, delay: time.Second}
			s := onepassword.New(client, testVault, delayedBudget{clock: clock, delay: delay}, clock.Now)
			start := clock.Now()
			var calls []int
			for tick := range 8 {
				clock.Set(start.Add(time.Duration(tick) * 5 * time.Minute))
				if _, err := s.List(context.Background(), testPrefix, secretstore.ReadOptions{}); err == nil {
					t.Fatal("a refused List returned no error")
				}
				calls = append(calls, client.calls)
				if client.calls != tick+1 {
					t.Errorf("tick %d made %d calls, want %d", tick+1, client.calls, tick+1)
				}
			}
			t.Logf("spend=%s, List=1s; calls after each five-minute tick=%v", delay, calls)
		})
	}
}

func TestReloadJitterDoesNotSkipTheNextRetry(t *testing.T) {
	clock := clocktest.New(time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC))
	fake := &onepasswordtest.Fake{Now: clock.Now}
	fake.Hold(onepassword.Item{ID: "a-key", Title: testPrefix + "a-key", Credential: "v", Cipher: owned()})
	client := &listRefusals{Client: fake, clock: clock, delay: time.Second}
	s := onepassword.New(client, testVault, delayedBudget{clock: clock, delay: 5 * time.Millisecond}, clock.Now)
	ctx := context.Background()
	list(t, s, secretstore.ReadOptions{})
	client.calls, client.left = 0, 100
	start := clock.Now().Add(5 * time.Minute)
	offsets := []int{3, 1, 4, 1, 5, 9, 2, 6, 5, 3}
	var calls []int
	for tick, offset := range offsets {
		at := start.Add(time.Duration(tick)*5*time.Minute + time.Duration(offset)*time.Millisecond)
		clock.Set(at)
		if _, err := s.List(ctx, testPrefix, secretstore.ReadOptions{}); err == nil {
			t.Fatal("a refused List answered success")
		}
		calls = append(calls, client.calls)
		if client.calls != tick+1 {
			t.Errorf("tick %d made %d calls, want %d", tick+1, client.calls, tick+1)
		}
	}
	// Only a reload may use the timing margin. An expired value read just
	// before the next tick must keep the full five-minute backoff.
	clock.Set(start.Add(time.Duration(len(offsets))*5*time.Minute - time.Second))
	before := client.calls
	if _, err := s.Read(ctx, onepassword.Source(testVault, "a-key"), secretstore.ReadOptions{}); err == nil {
		t.Fatal("a backed-off value read answered success")
	}
	if client.calls != before {
		t.Error("the value read bypassed the backoff")
	}
	t.Logf("offsets (ms)=%v; calls after each five-minute tick=%v; earlier value read added %d calls", offsets, calls, client.calls-before)
	before = client.calls
	if _, err := s.Describe(ctx, testPrefix+"not-known", secretstore.ReadOptions{}); err == nil {
		t.Fatal("a backed-off Describe answered success")
	}
	if client.calls != before {
		t.Error("Describe bypassed the backoff")
	}
	t.Logf("earlier Describe added %d calls", client.calls-before)
}
