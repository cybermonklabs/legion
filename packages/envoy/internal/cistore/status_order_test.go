package cistore

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// The review's equal-second recurrence, through recording and publication rather than only hashing.
func TestAcceptedSameSecondStatusesAreEachPublished(t *testing.T) {
	for _, states := range [][]string{{"success", "failure"}, {"failure", "success"}, {"failure", "success", "failure"}} {
		t.Run(states[0]+"-"+states[1]+string(rune('0'+len(states))), func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			store := openProgressStore(t, conn)
			pub := &recPub{}
			ids := map[string]bool{}
			var previous int64
			for i, state := range states {
				observation := contracts.StatusObservation{Owner: "o", Repo: "r", Number: "42", SHA: "head", Context: "required", State: state, CreatedAt: "2026-11-29T00:00:00Z"}
				if changed, err := store.recordStatus(t.Context(), observation); err != nil || !changed {
					t.Fatalf("record %s: changed=%v, error=%v", state, changed, err)
				}
				deadline := time.After(5 * time.Second)
				for {
					if st, ok := store.cachedState(Key("o", "r", "42", "head")); ok && st.Statuses["required"].State == state {
						break
					}
					select {
					case <-deadline:
						t.Fatal("cache did not take status")
					case <-time.After(time.Millisecond):
					}
				}
				runSummaryTick(store, pub, time.Hour, logging.New("test"))
				progress, _ := published(pub)
				if len(progress) != i+1 {
					t.Fatalf("published %d progresses after accepted transition %d, want %d", len(progress), i, i+1)
				}
				env := progress[i]
				if ids[env.EventID] {
					t.Fatalf("accepted recurrence reused event id %s", env.EventID)
				}
				ids[env.EventID] = true
				var payload struct {
					Statuses []struct {
						ObservedAt int64 `json:"observed_at"`
					} `json:"statuses"`
				}
				if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil {
					t.Fatal(err)
				}
				if len(payload.Statuses) != 1 || payload.Statuses[0].ObservedAt <= previous {
					t.Fatalf("accepted status order = %+v after %d, want increasing durable order", payload.Statuses, previous)
				}
				previous = payload.Statuses[0].ObservedAt
				if changed, err := store.recordStatus(context.Background(), observation); err != nil || changed {
					t.Fatalf("duplicate changed=%v, error=%v", changed, err)
				}
			}
			restarted := openProgressStore(t, conn)
			again := &recPub{}
			runSummaryTick(restarted, again, time.Hour, logging.New("test"))
			if progress, _ := published(again); len(progress) != 0 {
				t.Fatal("restart republished accepted status")
			}
		})
	}
}

// A wall clock can repeat or move backwards; order must still advance for an accepted change.
func TestAcceptedStatusOrderAdvancesPastTheKeptClock(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openProgressStore(t, conn)
	h := head{"o", "r", "42", "head"}
	if _, err := store.recordStatus(t.Context(), h.status("required", "failure", "2026-11-29T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	const future = int64(1 << 62)
	if _, _, err := store.casState(h.key(), func(st *State) (bool, error) {
		s := st.Statuses["required"]
		s.ObservedAt = future
		st.Statuses["required"] = s
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.recordStatus(t.Context(), h.status("required", "success", "2026-11-29T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if got := getRecord(t, store, h.key()).state.Statuses["required"].ObservedAt; got != future+1 {
		t.Fatalf("accepted order = %d, want %d", got, future+1)
	}
}
