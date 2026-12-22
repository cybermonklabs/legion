package record

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/raises"
)

// A test that reads what was raised observes its database's book: the observer is told a copy of
// each entry the book is given until it stops, and the words it is told are its own copy.
func TestABookObserverIsToldEachEntryUntilItStops(t *testing.T) {
	t.Parallel()
	book := raises.BookOf(emptyStore(t).Pool())
	var mu sync.Mutex
	var told []raises.Entry
	stop := book.Observe(func(e raises.Entry) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, e)
	})
	toldSoFar := func() []raises.Entry {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(told)
	}
	const words = `{"kind":"phase-finished","role":"tester","reason":"Testing passed."}`
	book.Put(raises.Entry{ID: 1, Kind: string(OutboxKindNotice), Issue: "LEGION-1", Payload: json.RawMessage(words), NextAt: time.Unix(1, 0).UTC()})
	got := toldSoFar()
	if len(got) != 1 || got[0].ID != 1 || got[0].Issue != "LEGION-1" || string(got[0].Payload) != words {
		t.Fatalf("the observer was told %+v, want the one entry the book was given", got)
	}
	got[0].Payload[0] = 'x'
	if held, ok := book.Get(1); !ok || string(held.Payload) != words {
		t.Fatalf("the book holds %q (%t) after the observer changed its copy, want the words it was given", held.Payload, ok)
	}

	stop()
	book.Put(raises.Entry{ID: 2, Kind: string(OutboxKindNotice), Issue: "LEGION-1", Payload: json.RawMessage(words), NextAt: time.Unix(2, 0).UTC()})
	if got := toldSoFar(); len(got) != 1 {
		t.Fatalf("after stop the observer was told %+v, want nothing more", got[1:])
	}
	if !book.Has(2) {
		t.Fatal("control: the book does not hold the entry it was given after the observer stopped")
	}
}
