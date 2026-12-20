package census

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTheCensusRefusesARecordPastItsDerivedBoundAndCountsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, met := newMemoryProducer(t)
		WithRecordBound(1)(p)
		source.known = sessions{"first": {token: token("a")}}
		p.step(t.Context())
		if len(store.marks) != 1 {
			t.Fatalf("%d state records stored for one session under a bound of one", len(store.marks))
		}
		marks, writes := maps.Clone(store.marks), maps.Clone(store.writes)
		source.known["second"] = knownSession{token: token("b")}
		steps(p, 1, stepEvery(Tick))
		if !maps.Equal(store.marks, marks) || !maps.Equal(store.writes, writes) {
			t.Fatalf("the bucket changed past the bound: %d records and writes %v, want %d and %v", len(store.marks), store.writes, len(marks), writes)
		}
		if body := scrape(met); !strings.Contains(body, "envoy_absence_census_records_refused_total 1\n") {
			t.Fatalf("one record refused at the bound, metrics:\n%s", body)
		}
	})
}

func TestARefusedCensusRecordLeavesTheReportIncomplete(t *testing.T) {
	for _, row := range []struct {
		bound    int
		complete bool
	}{{1, false}, {2, true}} {
		t.Run(fmt.Sprintf("bound %d", row.bound), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _, source, met := newMemoryProducer(t)
				WithRecordBound(row.bound)(p)
				source.known = sessions{"first": {token: token("a")}, "second": {token: token("b")}}
				p.step(t.Context())
				every := stepEvery(Tick)
				steps(p, int(Window/every)+1, every)
				body := scrape(met)
				if got := strings.Contains(body, "envoy_absence_census_complete 1\n"); got != row.complete {
					t.Fatalf("two sessions under a bound of %d after 72 observed hours, complete %t, want %t:\n%s", row.bound, got, row.complete, body)
				}
			})
		})
	}
}

type lostStateAnswerStore struct {
	*memoryStore
	lose   bool
	cancel context.CancelFunc
}

func (s *lostStateAnswerStore) put(ctx context.Context, revision uint64, key string, record absenceRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.memoryStore.put(ctx, revision, key, record); err != nil {
		return err
	}
	if s.lose {
		s.lose = false
		if s.cancel != nil {
			s.cancel()
			return ctx.Err()
		}
		return context.DeadlineExceeded
	}
	return nil
}

func TestTheCensusCapCountsAStateWriteWhoseAnswerWasLost(t *testing.T) {
	for _, lose := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost answer %t", lose), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, store, source, _ := newMemoryProducer(t)
				WithRecordBound(1)(p)
				p.store = &lostStateAnswerStore{memoryStore: store, lose: lose}
				source.known = sessions{"first": {token: token("a")}, "second": {token: token("b")}}
				p.step(t.Context())
				if len(store.marks) != 1 {
					t.Fatalf("stored %d census state records under a bound of one after lost answer %t", len(store.marks), lose)
				}
				steps(p, 2, stepEvery(Tick))
				if len(store.marks) != 1 {
					t.Fatalf("a later pass stored %d records under a bound of one", len(store.marks))
				}
			})
		})
	}
}

func TestTheCensusCapSurvivesCancellationBetweenPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, _ := newMemoryProducer(t)
		WithRecordBound(1)(p)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p.store = &lostStateAnswerStore{memoryStore: store, lose: true, cancel: cancel}
		source.known = sessions{"first": {token: token("a")}}
		p.step(ctx)
		if ctx.Err() == nil {
			t.Fatal("the first pass's context did not end after its state write landed")
		}
		source.known = sessions{"second": {token: token("b")}}
		steps(p, 1, stepEvery(Tick))
		if len(store.marks) != 1 || store.writes[sessionKey("second")] != 0 {
			t.Fatalf("a later pass wrote another key past the bound after cancellation: %v", store.writes)
		}
	})
}

// A write the pass never sends, and one the stream refused at its byte bound, stored nothing, so
// neither keeps room that a later session needs.
func TestAWriteThatStoredNothingReservesNoRoom(t *testing.T) {
	for _, row := range []string{"cancelled before the send", "refused at the stream bound"} {
		t.Run(row, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, store, source, _ := newMemoryProducer(t)
				WithRecordBound(1)(p)
				p.store = &lostStateAnswerStore{memoryStore: store}
				ctx := t.Context()
				if row == "cancelled before the send" {
					cancelled, cancel := context.WithCancel(ctx)
					cancel()
					ctx = cancelled
				} else {
					store.refuse = true
				}
				source.known = sessions{"first": {token: token("a")}}
				p.step(ctx)
				store.refuse = false
				source.known = sessions{"second": {token: token("b")}}
				steps(p, 1, stepEvery(Tick))
				if _, stored := store.marks[sessionKey("second")]; !stored || len(store.marks) != 1 {
					t.Fatalf("a write that stored nothing kept the only slot: %v", store.writes)
				}
			})
		})
	}
}

func TestTheCensusCapKeepsAWriteUntilItsActualStorageCanExpire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, _, _ := newMemoryProducer(t)
		WithRecordBound(1)(p)
		store.age = time.Hour
		first := sessionKey("first")
		written, err := store.writeClock(t.Context(), 0, clockRecord{Version: 1, Owner: p.owner})
		if err != nil {
			t.Fatal(err)
		}
		p.written = make(map[string]storedMark)
		store.afterPut = func() {
			time.Sleep(time.Second)
			mark := store.marks[first]
			mark.Written = time.Now()
			store.marks[first] = mark
		}
		p.settle(t.Context(), written, map[string]absenceRecord{first: {Window: 1, Activity: token("a")}})
		store.afterPut = nil
		time.Sleep(time.Hour - time.Second)
		next, err := store.writeClock(t.Context(), written.Revision, written.Record)
		if err != nil {
			t.Fatal(err)
		}
		second := sessionKey("second")
		p.settle(t.Context(), next, map[string]absenceRecord{second: {Window: 1, Activity: token("b")}})
		if _, stored := store.marks[second]; stored {
			t.Fatal("a new census state was admitted before the old state's actual stored time expired")
		}
		time.Sleep(store.age)
		afterExpiry, err := store.writeClock(t.Context(), next.Revision, next.Record)
		if err != nil {
			t.Fatal(err)
		}
		p.settle(t.Context(), afterExpiry, map[string]absenceRecord{second: {Window: 1, Activity: token("b")}})
		if _, stored := store.marks[second]; !stored {
			t.Fatal("an expired census state never released room for the new state")
		}
	})
}
