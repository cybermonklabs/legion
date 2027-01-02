package rolescenarios

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// One message waited and one was confirmed when the mailboxes were lost. Their ids stay taken for other words, and the
// same words are stored again.
func TestZZAnotherTextAfterALostMailboxIsRefused(t *testing.T) {
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	for id, text := range map[string]string{"waits": "the first text", "confirmed": "the confirmed text"} {
		if got := r.send(sender, reviewer, id, text); got.Outcome != rolelease.SendDelivered {
			t.Fatalf("%s hears %+v", id, got)
		}
	}
	old := map[string]native.RoleMailCopy{}
	for _, c := range a.reads() {
		old[textOf(t, c.Body)] = c
	}
	if got := a.receipt(old["the confirmed text"]); got != native.RoleEndResultDone || r.inMailbox() != 1 {
		t.Fatalf("the receipt hears %s, and %d copies wait", got, r.inMailbox())
	}
	for n := range topology.RoleMailStreams {
		r.lose(n.Name())
	}
	restored := roles.Group{Side: service, RestoredAt: r.clock.Now().UTC().Truncate(time.Millisecond)}
	r.serve(restored, restored)
	r.clock.Pass(11 * time.Second)
	a.beat()
	for _, id := range []string{"waits", "confirmed"} {
		if got := r.send(sender, reviewer, id, "another text"); got.Outcome != rolelease.SendRefused || got.Reason != rolelease.SendKeyTaken {
			t.Errorf("another text under the id of the message that %s hears %+v, want %s", id, got, rolelease.SendKeyTaken)
		}
	}
	if got := a.reads(); len(got) != 0 || r.inMailbox() != 0 {
		t.Errorf("the holder reads %d copies of the other texts, and %d wait", len(got), r.inMailbox())
	}
	if a.gapAt == 0 {
		t.Error("the holder does not hear of the gap")
	}
	if got := r.send(sender, reviewer, "waits", "the first text"); got.Outcome != rolelease.SendDelivered {
		t.Errorf("the same text again hears %+v", got)
	}
	copies := a.reads()
	if len(copies) != 1 || textOf(t, copies[0].Body) != "the first text" {
		t.Fatalf("the holder reads %+v, want the first text again", copies)
	}
	if got := r.send(sender, reviewer, "waits", "another text"); got.Reason != rolelease.SendKeyTaken {
		t.Errorf("beside the copy another text hears %+v", got)
	}
	if got := a.receipt(copies[0]); got != native.RoleEndResultDone || r.inMailbox() != 0 {
		t.Errorf("the receipt hears %s, and %d copies wait", got, r.inMailbox())
	}
	if got := r.send(sender, reviewer, "new", "another text"); got.Outcome != rolelease.SendDelivered {
		t.Errorf("the other text under an id of its own hears %+v", got)
	}
	if got := a.handles(); len(got) != 1 || got[0] != "another text" {
		t.Errorf("the holder handles %q", got)
	}
	again := r.send(sender, reviewer, "confirmed", "the confirmed text")
	t.Logf("a message that was confirmed before the loss, sent again with the same words, hears %s %s, and %d copies wait", again.Outcome, again.Reason, r.inMailbox())
}
