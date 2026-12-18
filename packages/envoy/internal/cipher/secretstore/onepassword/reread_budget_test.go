package onepassword_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

// Both HTTP reread branches and peer notifications reach RefreshOne with no
// FromLastList option. Exercise that store boundary at the admitted fleet rate.
func TestOneDayStaysInTheBudgetWithRereads(t *testing.T) {
	for _, signed := range []bool{false, true} {
		name := "unsigned fresh absent name every 10s"
		if signed {
			name = "signed full fleet rate including burst"
		}
		t.Run(name, func(t *testing.T) {
			r := newBudgetRig(t, 900)
			replicas := [2]*onepassword.Store{r.replica(), r.replica()}
			ctx := context.Background()
			for _, s := range replicas {
				list(t, s, secretstore.ReadOptions{})
			}
			every := api.RereadOverallFor(onepassword.RereadBudget, 2).Every
			rereads, reloads := 0, 0
			for at := time.Duration(0); at < 24*time.Hour; at += 10 * time.Second {
				if at%(150*time.Second) == 0 {
					s := replicas[int(at/(150*time.Second))%2]
					before := r.fake.Calls()[onepasswordtest.CallList]
					ls := list(t, s, secretstore.ReadOptions{})
					if len(ls) != len(r.titles) || r.fake.Calls()[onepasswordtest.CallList] != before+1 {
						t.Fatalf("reload held at %s, count %d: %s", at, r.count(t), r.log.String())
					}
					reloads++
				}
				if at%(2*time.Hour) == 10*time.Second {
					i := int(at/(2*time.Hour)) % len(r.ids)
					item, _ := r.fake.Item(r.ids[i])
					item.Credential += "-changed"
					r.fake.Hold(item)
				}
				if at%(30*time.Minute) == 7*time.Minute {
					item, _ := r.fake.Item(r.ids[0])
					value, err := replicas[0].Read(ctx, onepassword.Source(testVault, r.ids[0]), secretstore.ReadOptions{})
					if err != nil || value.Text != item.Credential {
						t.Fatalf("value read: %q, %v", value, err)
					}
				}
				accepted := 1
				if signed {
					// Each of two pods accepts every Every; each acceptance fans out
					// to both replicas. Include each pod's whole undivided burst.
					accepted = 0
					if at%(every/2) == 0 {
						accepted = 1
					}
					if at == 0 {
						accepted = 2 * onepassword.RereadBudget.Burst
					}
				}
				for range accepted {
					title := fmt.Sprintf("%sfresh-%d", testPrefix, rereads)
					for _, s := range replicas {
						_, err := s.Describe(ctx, title, secretstore.ReadOptions{})
						if !errors.Is(err, secretstore.ErrNotFound) {
							t.Fatalf("reread %s: %v", title, err)
						}
						rereads++
					}
				}
				r.clock.Advance(10 * time.Second)
			}
			if reloads != 576 || rereads < 8640 {
				t.Fatalf("day not exercised: %d reloads, %d rereads", reloads, rereads)
			}
			if held := r.log.Lines(heldLine); !strings.Contains(held, "call=describe") || strings.Contains(held, "call=list") {
				t.Fatalf("want only Describe held: %s", held)
			}
			if count := r.count(t); count >= 720 || count != r.fake.Requests() {
				t.Fatalf("count %d, actual %d; want every request counted below 720", count, r.fake.Requests())
			}
			t.Logf("%d rereads, %d reloads, %d/900 requests; no reload held", rereads, reloads, r.count(t))
		})
	}
}

func TestOneDayStaysInTheBudgetWithPostWriteRereads(t *testing.T) {
	r := newBudgetRig(t, 900)
	ctx := context.Background()
	s := r.replica()
	list(t, s, secretstore.ReadOptions{})
	item := r.fake.Hold(onepassword.Item{Title: testPrefix + "post-write", Credential: "new-value", Cipher: owned()})
	ls, err := s.Describe(ctx, item.Title, secretstore.ReadOptions{})
	if err != nil || !ls.HasCurrentValue {
		t.Fatalf("post-create reread: %+v, %v", ls, err)
	}
	if value, err := s.Read(ctx, ls.Source, secretstore.ReadOptions{}); err != nil || value.Text != "new-value" {
		t.Fatalf("post-create read: %q, %v", value, err)
	}
	r.archive(t, item.ID)
	if _, err := s.Describe(ctx, item.Title, secretstore.ReadOptions{}); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("post-delete reread: %v", err)
	}
	if held := r.log.Lines(heldLine); held != "" {
		t.Fatalf("ordinary post-write rereads held: %s", held)
	}
	t.Logf("post-create reread saw new-value; post-delete reread saw absent; %d/900 requests", r.count(t))
}
