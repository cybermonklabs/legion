package consumernames

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestASessionReaderDeletesNoConsumerOfAKeyNoSessionHolds(t *testing.T) {
	cleanup := func(t *testing.T, key, fixed, candidate string) (*harness, error) {
		t.Helper()
		ctx := context.Background()
		h := newHarness()
		if _, err := h.server.create(key)(ctx, fixed, Start{Seq: 3}); err != nil {
			t.Fatal(err)
		}
		h.store.put(key, Record{Key: key, Start: 3, Op: &Op{Kind: OpReplace, Old: fixed, Candidate: candidate, Owner: "planter", ReservedAt: time.Now().Add(-time.Hour)}})
		cfg := sessionConfig()
		cfg.Store, cfg.Server, cfg.Owner = h.store, h.server, "reader"
		_, _, err := New(cfg).Cleanup(ctx, key)
		return h, err
	}
	t.Run("the key of the listener's durable in an older backup", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const key, fixed = "durable.listener-m", "listener-m"
			h, err := cleanup(t, key, fixed, "listener-m~C")
			if !errors.Is(err, ErrInvalidKey) || !strings.Contains(err.Error(), fmt.Sprintf("%q", key)) || len(h.server.deletes) != 0 || !h.server.holds(fixed) {
				t.Fatalf("a session reader's Cleanup of the planted %s = %v; deletes sent %v, the server still holds %s: %t; want ErrInvalidKey naming the key, no delete, %s held",
					key, err, h.server.deletes, fixed, h.server.holds(fixed), fixed)
			}
		})
	})
	t.Run("control: a session's key", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const key, fixed = "ses-A", "s-ses-A"
			h, err := cleanup(t, key, fixed, "session~C")
			if err != nil || !slices.Equal(h.server.deletes, []string{fixed}) || h.server.holds(fixed) {
				t.Fatalf("control: a session reader's Cleanup of %s = %v; deletes sent %v, the server still holds %s: %t; want %s deleted",
					key, err, h.server.deletes, fixed, h.server.holds(fixed), fixed)
			}
		})
	})
}
