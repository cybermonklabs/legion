package consumernames

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestAKeyRefusedAtEveryCallKeepsABoundedRecord(t *testing.T) {
	const key, calls, maxBytes = "ses-refused", 200, 1024
	full := func(h *harness) error {
		if _, err := h.server.create("ses-other")(context.Background(), "session~other", Start{Seq: 1}); err != nil {
			t.Fatal(err)
		}
		h.server.capacity = 1
		return ErrConsumerLimit
	}
	insufficient := &jetstream.APIError{Code: 500, ErrorCode: 10023, Description: "insufficient resources"}
	refusing := func(h *harness) error {
		h.server.createFault = func(string) (bool, error) { return false, insufficient }
		return insufficient
	}
	for _, c := range []struct {
		name    string
		apart   time.Duration
		refuse  func(*harness) error
		resolve bool
		retired int
		infos   int
	}{
		{name: "at a full cap, calls 30 s apart", apart: 30 * time.Second, refuse: full, retired: 1, infos: 3},
		{name: "at a full cap, calls 3 s apart", apart: 3 * time.Second, refuse: full, retired: 4, infos: 9},
		{name: "a create the server refuses, calls 30 s apart", apart: 30 * time.Second, refuse: refusing, retired: 1, infos: 2},
		{name: "a create the server refuses, each Ensure followed by a Resolve, calls 15 s apart", apart: 15 * time.Second, refuse: refusing, resolve: true, retired: 1, infos: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness()
				refusal := c.refuse(h)
				counting := &countingServer{fakeServer: h.server}
				names := h.names("p1")
				names.cfg.Server = counting
				most := struct{ retired, abandoned, infos, bytes int }{}
				steps := calls
				if c.resolve {
					steps = 2 * calls
				}
				for call := range steps {
					if call > 0 {
						synctest.Sleep(c.apart)
					}
					counting.calls = nil
					if c.resolve && call%2 == 1 {
						if _, err := names.Resolve(context.Background(), key); err != nil {
							t.Fatalf("Resolve %d = %v, want it served", call+1, err)
						}
					} else if _, _, err := names.Ensure(context.Background(), key, CreateRequest{Create: h.server.create(key), First: first(1)}); !errors.Is(err, refusal) {
						t.Fatalf("Ensure %d = %v, want it refused with %v", call+1, err, refusal)
					}
					infos := 0
					for _, n := range counting.calls {
						infos += n
					}
					record := h.store.record(t, key)
					data, err := json.Marshal(record)
					if err != nil {
						t.Fatal(err)
					}
					most.retired, most.abandoned = max(most.retired, len(record.Retired)), max(most.abandoned, len(record.Abandoned))
					most.infos, most.bytes = max(most.infos, infos), max(most.bytes, len(data))
					if len(record.Retired) > c.retired || len(record.Abandoned) > c.retired || infos > c.infos || len(data) > maxBytes {
						t.Fatalf("after call %d the record holds %d retired and %d abandoned names in %d bytes, and the call read %d infos; want at most %d names, %d bytes and %d infos",
							call+1, len(record.Retired), len(record.Abandoned), len(data), infos, c.retired, maxBytes, c.infos)
					}
				}
				h.server.createdTwice(t)
				t.Logf("over %d calls: at most %d retired and %d abandoned names, %d infos in a call, %d bytes", steps, most.retired, most.abandoned, most.infos, most.bytes)
			})
		})
	}
}

func TestARetirementKeepsACandidateNoLongerThanTheFamilysCreateBound(t *testing.T) {
	const key = "ses-1"
	ctx := context.Background()
	for _, call := range []struct {
		name string
		run  func(n *Names, h *harness) error
	}{
		{name: "Resolve", run: func(n *Names, _ *harness) error { _, err := n.Resolve(ctx, key); return err }},
		{name: "Ensure", run: func(n *Names, h *harness) error {
			_, _, err := n.Ensure(ctx, key, CreateRequest{Create: h.server.create(key), First: first(1)})
			return err
		}},
	} {
		for _, c := range []struct {
			name   string
			within time.Duration
			kept   time.Duration
		}{
			{name: "an hour, past the family's bound", within: time.Hour, kept: testCreateBound},
			{name: "control: none recorded", within: 0, kept: testCreateBound},
			{name: "control: 5 s, within the family's bound", within: 5 * time.Second, kept: 5 * time.Second},
		} {
			t.Run(call.name+", a create bound of "+c.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := newHarness()
					candidate := FreshName("session")
					h.store.put(key, Record{Key: key, Start: 1, Op: &Op{Kind: OpCreate, Owner: "reserver", Candidate: candidate, CreateWithin: c.within, ReservedAt: time.Now()}})
					synctest.Sleep(time.Minute)
					if err := call.run(h.names("p1"), h); err != nil {
						t.Fatal(err)
					}
					rec := h.store.record(t, key)
					until, ok := rec.abandonedUntil(candidate)
					if want := time.Now().Add(c.kept); !ok || !until.Equal(want) {
						t.Fatalf("after the %s the record keeps %s until %s (abandoned: %t), want until %s, now plus %s; the record is %+v",
							call.name, candidate, until.Format(time.RFC3339), ok, want.Format(time.RFC3339), c.kept, rec)
					}
				})
			})
		}
	}
}
