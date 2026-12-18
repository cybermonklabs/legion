package onepassword_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
)

// The control and outage use the real shared Postgres count with identical
// reloads and ten-second value reads on both replicas.
func TestOneDayStaysInTheBudgetDuringLongListOutages(t *testing.T) {
	for _, length := range []time.Duration{6 * time.Hour, 24 * time.Hour} {
		t.Run(length.String(), func(t *testing.T) {
			normal := longOutageDay(t, 0)
			failed := longOutageDay(t, length)
			// The three short retries before the five-minute cap may add three
			// calls per replica, but an outage must never hold a reload.
			if failed > normal+6 {
				t.Fatalf("outage spent %d requests, normal day spent %d; want at most six extra retries", failed, normal)
			}
			t.Logf("%s outage: %d requests, normal day %d; every refusal counted, no hold, both replicas recovered", length, failed, normal)
		})
	}
}

func longOutageDay(t *testing.T, length time.Duration) int {
	t.Helper()
	r := newBudgetRig(t, 900)
	ctx := context.Background()
	start := r.clock.Now().Add(time.Second)
	outage := outageClient{Client: r.fake, now: r.clock.Now, from: start, until: start.Add(length)}
	if length == 24*time.Hour {
		outage.refusal = "account limit: retry in 23 hours and 59 minutes"
	}
	var replicas [2]*onepassword.Store
	// Warm the replicas before starting an outage at the beginning of the day.
	for i := range replicas {
		b := onepassword.NewBudget(r.db, 900, r.clock.Now, slog.New(slog.NewTextHandler(r.log, nil)))
		replicas[i] = onepassword.New(outage, testVault, b, r.clock.Now)
		list(t, replicas[i], secretstore.ReadOptions{})
	}
	r.clock.Advance(time.Second)
	reads, failures := 0, 0
	for elapsed := time.Duration(0); elapsed < 24*time.Hour; elapsed += 10 * time.Second {
		if elapsed%(150*time.Second) == 0 {
			_, err := replicas[int(elapsed/(150*time.Second))%2].List(ctx, testPrefix, secretstore.ReadOptions{})
			if elapsed < length && err == nil {
				t.Fatal("refused List answered success")
			}
			if elapsed >= length+5*time.Minute && err != nil {
				t.Fatalf("healthy reload at %s: %v", elapsed, err)
			}
		}
		for _, s := range replicas {
			value, err := s.Read(ctx, onepassword.Source(testVault, r.ids[0]), secretstore.ReadOptions{})
			reads++
			if err != nil {
				failures++
				if elapsed >= length+5*time.Minute {
					t.Fatalf("healthy read: %v", err)
				}
			} else if value.Text != "a-key-value" {
				t.Fatalf("read value %q", value)
			}
		}
		if held := r.log.Lines(heldLine); held != "" {
			t.Fatalf("outage held at %s, count %d: %s", elapsed, r.count(t), held)
		}
		if r.count(t) != r.fake.Requests() {
			t.Fatal("a refused request was not counted")
		}
		r.clock.Advance(10 * time.Second)
	}
	count := r.count(t)
	if reads != 17280 || length > 0 && failures == 0 {
		t.Fatalf("outage not exercised: %d reads, %d failures", reads, failures)
	}
	// The next reload after the backoff must recover on both replicas.
	r.clock.Advance(5 * time.Minute)
	for i, s := range replicas {
		ls, err := s.List(ctx, testPrefix, secretstore.ReadOptions{})
		if err != nil || len(ls) != len(r.titles) {
			t.Fatalf("replica %d recovery: %d items, %v", i, len(ls), err)
		}
	}
	restarted := onepassword.New(outage, testVault, onepassword.NewBudget(r.db, 900, r.clock.Now, nil), r.clock.Now)
	if ls, err := restarted.List(ctx, testPrefix, secretstore.ReadOptions{}); err != nil || len(ls) != len(r.titles) {
		t.Fatalf("restarted replica: %d items, %v", len(ls), err)
	}
	if held := r.log.Lines(heldLine); held != "" {
		t.Fatalf("recovery held: %s", held)
	}
	return count
}
