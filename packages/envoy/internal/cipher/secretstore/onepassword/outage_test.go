package onepassword_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
)

// outageClient refuses List for a bounded interval, including answered refusals: every
// attempt still reaches the fake and is counted. Gets and later Lists remain available.
type outageClient struct {
	onepassword.Client
	now         func() time.Time
	from, until time.Time
	refusal     string
}

func (c outageClient) List(ctx context.Context) ([]onepassword.Overview, error) {
	items, err := c.Client.List(ctx)
	if err == nil && !c.now().Before(c.from) && c.now().Before(c.until) {
		if c.refusal != "" {
			return nil, fmt.Errorf("%w: %s", onepassword.ErrDenied, c.refusal)
		}
		return nil, fmt.Errorf("%w: List outage", onepassword.ErrDenied)
	}
	return items, err
}

// If this test fails because it is brittle, delete it.
func TestOneDayStaysInTheBudgetDuringAListOutage(t *testing.T) {
	r := newBudgetRig(t, 900)
	ctx := context.Background()
	start := r.clock.Now()
	outage := outageClient{Client: r.fake, now: r.clock.Now, from: start.Add(time.Hour), until: start.Add(90 * time.Minute)}
	var replicas [2]*onepassword.Store
	for i := range replicas {
		budget := onepassword.NewBudget(r.db, 900, r.clock.Now, slog.New(slog.NewTextHandler(r.log, nil)))
		replicas[i] = onepassword.New(outage, testVault, budget, r.clock.Now)
	}
	asks, failedReads, failedLists, recovered := 0, 0, 0, false
	for at := 0; at < 24*60*60; at += 10 {
		now := r.clock.Now()
		down := !now.Before(outage.from) && now.Before(outage.until)
		recovering := !now.Before(outage.until) && now.Before(outage.until.Add(5*time.Minute))
		if at%150 == 0 {
			ls, err := replicas[at%300/150].List(ctx, testPrefix, secretstore.ReadOptions{})
			if down {
				if err == nil {
					t.Fatal("List outage answered success")
				}
				failedLists++
			} else if err != nil {
				if !recovering {
					t.Fatalf("List at %s: %d items, %v", now, len(ls), err)
				}
			} else if len(ls) != len(r.titles) {
				t.Fatalf("List at %s: %d items, %v", now, len(ls), err)
			} else if !now.Before(outage.until) && !recovered {
				for _, l := range ls {
					if l.ID == r.titles[0] && l.Tags["owner"] == "recovered@example.com" {
						recovered = true
					}
				}
				if !recovered {
					t.Fatal("first good List did not pick up the outage's change")
				}
			}
		}
		if now.Equal(outage.from) {
			item, _ := r.fake.Item(r.ids[0])
			item.Cipher["owner"] = "recovered@example.com"
			r.fake.Hold(item)
		}
		for e := range 20 {
			if at == 0 && e%2 != 0 {
				continue
			}
			_, err := replicas[e%2].Describe(ctx, absentTitle, secretstore.ReadOptions{FromLastList: true})
			if !errors.Is(err, secretstore.ErrNotFound) {
				t.Fatalf("miss-path ask during outage: %v", err)
			}
			asks++
		}
		value, err := replicas[0].Read(ctx, onepassword.Source(testVault, r.ids[0]), secretstore.ReadOptions{})
		if (down || recovering) && err != nil {
			failedReads++
		} else if err != nil || value != "a-key-value" {
			t.Fatalf("value read at %s: %q, %v", now, value, err)
		}
		if held := r.log.Lines(heldLine); held != "" {
			t.Fatalf("outage held the budget at %d: %s", r.count(t), held)
		}
		r.clock.Advance(10 * time.Second)
	}
	if asks < 170000 || failedLists != 12 || failedReads == 0 || !recovered {
		t.Fatalf("outage was not exercised: asks=%d failed Lists=%d failed reads=%d recovered=%t", asks, failedLists, failedReads, recovered)
	}
	if count := r.count(t); count >= 720 || count != r.fake.Requests() {
		t.Fatalf("count=%d actual=%d; want every request counted and no hold", count, r.fake.Requests())
	}
	t.Logf("outage day: %d/900 requests, %d asks, %d failed Lists, %d failed reads; recovered and no hold", r.count(t), asks, failedLists, failedReads)
}
