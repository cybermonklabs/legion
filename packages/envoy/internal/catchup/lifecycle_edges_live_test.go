//go:build natslive

package catchup

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func lifecycleSlotClient(t *testing.T) *bus.Client {
	t.Helper()
	_, uri := testnats.Start(t)
	fixture := testnats.Connect(t, uri)
	t.Cleanup(fixture.Close)
	js, err := jetstream.New(fixture, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: contextRecordsStream, Subjects: []string{keyPrefix() + "q.>"}, Storage: jetstream.MemoryStorage, MaxMsgsPerSubject: 1}); err != nil {
		t.Fatal(err)
	}
	noEnv := func(string) (string, bool) { return "", false }
	conn, err := bus.Connect([]string{uri}, bus.WithEnvironment(noEnv), bus.WithoutReconnect(), bus.WithoutStreamSubjects())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func TestASupersededSlotWriteStoresNothingAtEachSendBoundary(t *testing.T) {
	for _, row := range []struct {
		name  string
		kind  slotWriteKind
		pause string
	}{
		{"create guard", writeCreate, "guard"},
		{"create callback", writeCreate, "conditional"},
		{"take callback", writeTake, "conditional"},
		{"renewal callback", writeRenewal, "conditional"},
		{"create dispatch", writeCreate, "dispatch"},
		{"take dispatch", writeTake, "dispatch"},
		{"renewal dispatch", writeRenewal, "dispatch"},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := lifecycleSlotClient(t)
			s := &Service{}
			r := newRateSlots(s, stillClock(time.Minute))
			s.slots = r
			var revision uint64
			if row.kind != writeCreate {
				var err error
				revision, err = conn.UpdateKey(t.Context(), "envoy_context_records", slotKey(0), []byte("previous-holder"), 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			if row.kind == writeRenewal {
				r.slots[0] = rateSlot{phase: slotHeld, revision: revision, acked: time.Minute}
			} else if row.kind == writeTake {
				r.slots[0] = rateSlot{phase: slotAfterRead, revision: revision}
			}
			before, err := conn.StreamStatus(t.Context(), contextRecordsStream, "")
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			t.Cleanup(let)
			pause := func() { close(entered); <-release }
			switch row.pause {
			case "guard":
				s.hooks.guardWriting = func(context.Context, writeKind, string) { pause() }
			case "conditional":
				s.hooks.conditionalWrite = func(context.Context, writeKind, string, uint64) error { pause(); return nil }
			case "dispatch":
				t.Cleanup(conn.HoldStoresForTest(func(bus.StoredWrite) { pause() }))
			}
			var outcome slotOutcome
			s.hooks.rateSlotWritten = func(_ int, _ slotWriteKind, got slotOutcome) { outcome = got }
			done := make(chan struct{})
			go func() {
				defer close(done)
				r.write(t.Context(), conn, 0, slotWrite{slot: 0, kind: row.kind, revision: revision}, []byte("superseded-holder"))
			}()
			testwait.Receive(t, "the slot write's send boundary", entered)
			r.dropAll(t.Context())
			let()
			testwait.Receive(t, "the superseded slot write to finish", done)
			after, err := conn.StreamStatus(t.Context(), contextRecordsStream, "")
			if err != nil {
				t.Fatal(err)
			}
			if after.LastSequence != before.LastSequence || after.Bytes != before.Bytes {
				t.Errorf("superseded %s changed slot storage from sequence %d/bytes %d to sequence %d/bytes %d", row.kind, before.LastSequence, before.Bytes, after.LastSequence, after.Bytes)
			}
			msg, err := conn.LastBySubject(t.Context(), contextRecordsStream, slotSubject(0))
			if revision == 0 {
				if !errors.Is(err, bus.ErrNoMessage) {
					t.Errorf("superseded create left slot revision %d, error %v; want no message", msg.Sequence, err)
				}
			} else if err != nil || msg.Sequence != revision || string(msg.Data) != "previous-holder" {
				t.Errorf("superseded %s left slot %+v, %v; want previous-holder at revision %d", row.kind, msg, err, revision)
			}
			if outcome != slotLost || r.held(time.Minute) != 0 || r.slots[0].phase != slotFree {
				t.Errorf("superseded %s outcome %q, slot %+v; want lost and no coverage", row.kind, outcome, r.slots[0])
			}
		})
	}
}

func TestAnInFlightSlotWriteKeepsItsOutcomeWithoutRestoringCoverage(t *testing.T) {
	conn := lifecycleSlotClient(t)
	s := &Service{}
	r := newRateSlots(s, stillClock(time.Minute))
	s.slots = r
	revision, err := conn.UpdateKey(t.Context(), "envoy_context_records", slotKey(0), []byte("previous-holder"), 0)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	var stored uint64
	t.Cleanup(conn.AnswerStoresForTest(func(_ bus.StoredWrite, send func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := send()
		stored = ack.Sequence
		close(entered)
		<-release
		return ack, err
	}))
	var outcome slotOutcome
	s.hooks.rateSlotWritten = func(_ int, _ slotWriteKind, got slotOutcome) { outcome = got }
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.write(t.Context(), conn, 0, slotWrite{slot: 0, kind: writeTake, revision: revision}, []byte("in-flight-holder"))
	}()
	testwait.Receive(t, "the stored slot write before its acknowledgement returns", entered)
	r.dropAll(t.Context())
	let()
	testwait.Receive(t, "the in-flight slot acknowledgement", done)
	msg, err := conn.LastBySubject(t.Context(), contextRecordsStream, slotSubject(0))
	if stored == 0 || err != nil || msg.Sequence != stored || string(msg.Data) != "in-flight-holder" {
		t.Errorf("in-flight slot write at %d left %+v, %v", stored, msg, err)
	}
	if outcome != slotAcknowledged || r.held(time.Minute) != 0 || r.slots[0].phase != slotFree {
		t.Errorf("in-flight slot outcome %q, slot %+v; want acknowledged and no coverage", outcome, r.slots[0])
	}
}
