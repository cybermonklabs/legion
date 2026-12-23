package onepassword_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

// Two replicas share a real Postgres count through 50 hours of hourly item changes.
// The no-reread control must also run past the first complete 25-row window.
// If this test fails because it is brittle, delete it.
func TestOneDayStaysInTheBudgetInSteadyState(t *testing.T) {
	for _, attack := range []bool{false, true} {
		t.Run(fmt.Sprintf("unsigned rereads %t", attack), func(t *testing.T) {
			r := newBudgetRig(t, 900)
			replicas := [2]*onepassword.Store{r.replica(), r.replica()}
			ctx := context.Background()
			for _, s := range replicas {
				list(t, s, secretstore.ReadOptions{})
			}
			heldLists, maxWindow, rereads, reloads := 0, 0, 0, 0
			firstHeld := time.Duration(-1)
			for at := time.Duration(0); at < 50*time.Hour; at += 10 * time.Second {
				if at%(150*time.Second) == 0 {
					s := replicas[int(at/(150*time.Second))%2]
					before := r.fake.Calls()[onepasswordtest.CallList]
					ls := list(t, s, secretstore.ReadOptions{})
					if len(ls) != len(r.titles) {
						t.Fatal("reload lost items")
					}
					reloads++
					if r.fake.Calls()[onepasswordtest.CallList] == before {
						heldLists++
						if firstHeld < 0 {
							firstHeld = at
						}
					}
				}
				if at%time.Hour == 10*time.Second {
					i := int(at/time.Hour) % len(r.ids)
					item, _ := r.fake.Item(r.ids[i])
					item.Credential += "-changed"
					r.fake.Hold(item)
				}
				if attack {
					title := fmt.Sprintf("%sfresh-%d", testPrefix, rereads)
					for _, s := range replicas {
						_, _ = s.Describe(ctx, title, secretstore.ReadOptions{})
						rereads++
					}
				}
				var total int
				hour := r.clock.Now().UTC().Truncate(time.Hour)
				if err := r.pool.QueryRow(ctx, `select coalesce(sum(requests),0)::bigint from onepassword_requests where hour >= $1`, hour.Add(-24*time.Hour)).Scan(&total); err != nil {
					t.Fatal(err)
				}
				if at >= 25*time.Hour && total > maxWindow {
					maxWindow = total
				}
				if total > 900 {
					t.Fatalf("moving count passed whole budget at %s: %d", at, total)
				}
				r.clock.Advance(10 * time.Second)
			}
			if reloads != 1200 || attack && rereads != 36000 {
				t.Fatal("steady-state schedule was not exercised")
			}
			metadataLimit := 720
			if attack {
				metadataLimit = 810
			}
			if maxWindow == 0 || maxWindow > metadataLimit {
				t.Fatalf("steady-state peak=%d, want 1..%d retaining the value-read reserve", maxWindow, metadataLimit)
			}
			t.Logf("50h, hourly item changes, attack=%t: peak after 25h=%d, %d reloads, %d rereads, held=%d first=%s", attack, maxWindow, reloads, rereads, heldLists, firstHeld)
			if heldLists != 0 {
				t.Fatalf("%d reloads held, first at %s", heldLists, firstHeld)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestDescribeAndListHoldsEachLogTheirStartAndEnd(t *testing.T) {
	r := newBudgetRig(t, 900)
	b := onepassword.NewBudget(r.db, 900, r.clock.Now, slog.New(slog.NewTextHandler(r.log, nil)))
	ctx := context.Background()
	for range 91 {
		if _, err := b.Spend(ctx, onepassword.SpendDescribe, 1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.Spend(ctx, onepassword.SpendRead, 730); err != nil {
		t.Fatal(err)
	}
	if spent, err := b.Spend(ctx, onepassword.SpendList, 1); spent || err != nil {
		t.Fatalf("List hold: %t %v", spent, err)
	}
	for _, call := range []string{"describe", "list"} {
		if n := strings.Count(r.log.Lines(heldLine), "call="+call); n != 1 {
			t.Errorf("%s held lines=%d, want 1: %s", call, n, r.log.String())
		}
	}
	if got := r.log.Lines(heldLine); !strings.Contains(got, "describes=") || !strings.Contains(got, "describe_cap=") {
		t.Errorf("hold omits Describe spending and cap: %s", got)
	}
	r.clock.Advance(25 * time.Hour)
	for _, call := range []onepassword.Spending{onepassword.SpendList, onepassword.SpendDescribe} {
		if spent, err := b.Spend(ctx, call, 1); !spent || err != nil {
			t.Fatalf("resume %s: %t %v", call, spent, err)
		}
		if spent, err := b.Spend(ctx, call, 1); !spent || err != nil {
			t.Fatal("second spend failed")
		}
	}
	for _, call := range []string{"describe", "list"} {
		if n := strings.Count(r.log.Lines(resumedLine), "call="+call); n != 1 {
			t.Errorf("%s resumed lines=%d, want 1: %s", call, n, r.log.String())
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestRereadCapKeepsTheFifthWithoutAttackAndHalfUnderAttack(t *testing.T) {
	for _, attack := range []bool{false, true} {
		t.Run(fmt.Sprint(attack), func(t *testing.T) {
			r := newBudgetRig(t, 900)
			b := onepassword.NewBudget(r.db, 900, r.clock.Now, nil)
			ctx := context.Background()
			if attack {
				for range 100 {
					if _, err := b.Spend(ctx, onepassword.SpendDescribe, 1); err != nil {
						t.Fatal(err)
					}
				}
			}
			n := 0
			for {
				paid, err := b.Spend(ctx, onepassword.SpendList, 1)
				if err != nil {
					t.Fatal(err)
				}
				if !paid {
					break
				}
				n++
			}
			if n != 720 {
				t.Fatalf("List allowance=%d, want 720 independent of rereads", n)
			}
			reserve := 180
			if attack {
				reserve = 90
			}
			if got := r.count(t); got != 900-reserve {
				t.Fatalf("metadata spent %d, want %d with reserve %d", got, 900-reserve, reserve)
			}
			if paid, err := b.Spend(ctx, onepassword.SpendRead, reserve); !paid || err != nil {
				t.Fatalf("reserved reads: %t %v", paid, err)
			}
			if r.count(t) > 900 {
				t.Fatalf("reserved reads passed budget: %d", r.count(t))
			}
		})
	}
}
