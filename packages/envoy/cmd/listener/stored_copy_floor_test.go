package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAStoredCopyIsReadAtItsSequenceAlone stores three messages on a subject and deletes the
// middle one. The read of the first at its sequence must answer it, the read of the deleted one
// must fail rather than answer the third, and the read of the first's sequence named under another
// subject must fail. None of them may read the subject by subject: a read by subject of a message
// the stream no longer holds walks every block to the subject's next message. The control's own
// read by subject is seen on the wire.
func TestAStoredCopyIsReadAtItsSequenceAlone(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
	client := harness.client
	ctx := testwait.Context(t)
	const subject = "notifications.team.stored-copy-at"
	var seqs []uint64
	for _, body := range []string{"first", "deleted", "third"} {
		ack, err := client.JS().Publish(subject, []byte(body), natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("store %s: %v", body, err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	if err := client.JS().DeleteMsg(bus.Stream, seqs[1], natsgo.Context(ctx)); err != nil {
		t.Fatalf("delete the message at %d: %v", seqs[1], err)
	}
	wire := watchReadsBySubject(t, url, subject)
	t.Run("control: a read by subject is seen on the wire", func(t *testing.T) {
		if found, err := readBySubjectRaw(t, client, subject, seqs[1]); err != nil || found != seqs[2] {
			t.Fatalf("the read by subject from %d found %d (%v), want the next message at %d", seqs[1], found, err, seqs[2])
		}
		if sent := wire.since(client); len(sent) != 1 || sent[0] != seqs[1] {
			t.Fatalf("the wire shows reads by subject from %v, want the control's from %d", sent, seqs[1])
		}
	})

	if stored, err := readStoredAt(ctx, client, subject, seqs[0]); err != nil || stored.Sequence != seqs[0] || string(stored.Data) != "first" {
		t.Fatalf("the read at %d answered %d %q (%v), want the first message", seqs[0], stored.Sequence, stored.Data, err)
	}
	if stored, err := readStoredAt(ctx, client, subject, seqs[1]); err == nil {
		t.Fatalf("the read at %d, which the stream no longer holds, answered %d %q, want an error", seqs[1], stored.Sequence, stored.Data)
	}
	if stored, err := readStoredAt(ctx, client, "notifications.team.stored-copy-elsewhere", seqs[0]); err == nil {
		t.Fatalf("the read at %d under another subject answered %d %q, want an error", seqs[0], stored.Sequence, stored.Data)
	}
	if sent := wire.since(client); len(sent) != 0 {
		t.Fatalf("the reads at a sequence read %s by subject from %v, want no read by subject", subject, sent)
	}
}
