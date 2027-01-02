package rolescenarios

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type diesBeforeTheDelete struct{ rolemailbox.Store }

func (diesBeforeTheDelete) End(context.Context, string, uint64) error { return errDied }

func (r *rig) zzOutcome(c native.RoleMailCopy) rolelease.Outcome {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	kv, err := js.KeyValue(bus.RoleOutcomesBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	stored, err := kv.Get(c.Copy)
	if err != nil {
		r.t.Fatal(err)
	}
	outcome, err := rolelease.DecodeOutcome(stored.Value())
	if err != nil {
		r.t.Fatal(err)
	}
	return outcome
}

// zzOld sends the messages and lets the holder read them a minute before they are 72 hours old. Then they are older.
func (r *rig) zzOld(names ...string) (sender *caller, a *agent, copies []native.RoleMailCopy) {
	r.t.Helper()
	sender, a = r.agent("ses_sender").by, r.agent("ses_a").holds()
	for _, name := range names {
		r.sent(sender, name)
	}
	r.clock.Pass(rolelease.CopyAge - time.Minute)
	a.beat()
	if copies = a.reads(); len(copies) != len(names) {
		r.t.Fatalf("a minute before they are 72 hours old the holder reads %d copies, want %d", len(copies), len(names))
	}
	return sender, a, copies
}

func TestZZAReceiptThatIsFirstTellsTheSenderNothing(t *testing.T) {
	r := newRig(t)
	sender, a, copies := r.zzOld("one")
	dying := r.replica(func(stores roleservice.Stores) roleservice.Stores {
		stores.Mail = diesBeforeTheDelete{stores.Mail}
		return stores
	})
	r.onlyThrough(dying, func() {
		if got := a.triesToConfirm(copies[0]); got.Result != native.RoleEndResultUnavailable {
			t.Errorf("a receipt whose copy was not deleted hears %+v", got)
		}
	})
	if n := r.inMailbox(); n != 1 {
		t.Fatalf("%d copies wait after the replica died, want 1", n)
	}
	r.clock.Pass(2 * time.Minute)
	r.pass()
	r.pass()
	if n := r.inMailbox(); n != 0 {
		t.Errorf("%d copies are left after the pass", n)
	}
	if notices := r.noticesFor("ses_sender", ""); len(notices) != 0 {
		t.Errorf("the sender of a confirmed message reads %q", notices)
	}
	if got := r.zzOutcome(copies[0]); got.Ended != rolelease.EndConfirmed {
		t.Errorf("the outcome names the end %q", got.Ended)
	}
	if got := r.send(sender, reviewer, "one", "one"); got.Outcome != rolelease.SendDelivered {
		t.Errorf("the same send again hears %+v", got)
	}
	if a.reads(); a.gapAt != 0 || r.inMailbox() != 0 {
		t.Errorf("the holder hears of a gap at %d, and %d copies wait", a.gapAt, r.inMailbox())
	}
}

func TestZZAPassThatIsFirstTellsTheSenderOnce(t *testing.T) {
	r := newRig(t)
	sender, a, copies := r.zzOld("one")
	dying := r.replica(func(stores roleservice.Stores) roleservice.Stores {
		stores.Notices = diesBefore{stores.Notices}
		return stores
	})
	r.clock.Pass(2 * time.Minute)
	if err := dying.engine.Pass(t.Context()); err == nil {
		t.Error("a pass that cannot tell a sender counts as whole")
	}
	if got := a.reads(); len(got) != 0 {
		t.Errorf("the holder reads %d copies that have expired", len(got))
	}
	if got := a.receipt(copies[0]); got != native.RoleEndResultDone {
		t.Errorf("the late receipt hears %s", got)
	}
	r.pass()
	if n := r.inMailbox(); n != 0 {
		t.Errorf("%d copies are left", n)
	}
	if notices := r.noticesFor("ses_sender", ""); len(notices) != 1 {
		t.Errorf("the sender of an expired message reads %q, want one notice", notices)
	}
	if got := r.zzOutcome(copies[0]); got.Ended != rolelease.EndExpired {
		t.Errorf("the outcome names the end %q", got.Ended)
	}
	if got := r.send(sender, reviewer, "one", "one"); got.Outcome != rolelease.SendEnded || got.Reason != rolelease.EndExpired {
		t.Errorf("the same send again hears %+v", got)
	}
	if a.reads(); a.gapAt == 0 {
		t.Error("the holder does not hear of the gap")
	}
}

// meeting brings a receipt to the moment at which the pass writes the end of the same copy: both writes then go at
// once. It notes the first end that the store took of each copy.
type meeting struct {
	mu      sync.Mutex
	receipt func(key string)
	waits   map[string]chan struct{}
	met     int
	first   map[string]string
}

type meets struct {
	roleservice.Bucket
	at *meeting
}

func (b meets) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	b.at.arrive(key)
	landed, err := b.Bucket.Write(ctx, key, value, read)
	if outcome, unread := rolelease.DecodeOutcome(value); landed && err == nil && unread == nil && outcome.Ended != "" {
		b.at.mu.Lock()
		defer b.at.mu.Unlock()
		if b.at.first[key] == "" {
			b.at.first[key] = outcome.Ended
		}
	}
	return landed, err
}

func (m *meeting) arrive(key string) {
	m.mu.Lock()
	if m.receipt == nil {
		m.mu.Unlock()
		return
	}
	other, second := m.waits[key]
	if !second {
		other = make(chan struct{})
		m.waits[key] = other
		go m.receipt(key)
	} else if other != nil {
		close(other)
		m.waits[key] = nil
		m.met++
	}
	m.mu.Unlock()
	if !second {
		select {
		case <-other:
		case <-time.After(2 * time.Second):
		}
	}
}

func TestZZAReceiptAndThePassAtOnceOnOldMessages(t *testing.T) {
	const messages = 90
	at := &meeting{waits: map[string]chan struct{}{}, first: map[string]string{}}
	r := newRig(t, func(stores roleservice.Stores) roleservice.Stores {
		stores.Outcomes = meets{stores.Outcomes, at}
		return stores
	})
	names := make([]string, messages)
	for n := range names {
		names[n] = fmt.Sprintf("message-%03d", n)
	}
	sender, a, copies := r.zzOld(names...)
	r.clock.Pass(2 * time.Minute)
	a.beat()
	r.replicas[0].dies()
	byKey, answers := map[string]native.RoleMailCopy{}, make(chan string, messages)
	for _, c := range copies {
		byKey[c.Copy] = c
	}
	at.mu.Lock()
	at.receipt = func(key string) { answers <- a.receipt(byKey[key]) }
	at.mu.Unlock()
	if err := r.replicas[0].engine.Pass(t.Context()); err != nil {
		t.Logf("the pass beside the receipts: %v", err)
	}
	for range messages {
		if got := testwait.Receive(t, "the answer to a receipt", answers); got != native.RoleEndResultDone {
			t.Errorf("a receipt hears %s", got)
		}
	}
	at.mu.Lock()
	at.receipt = nil
	at.mu.Unlock()
	r.pass()
	r.pass()
	notices := r.noticesFor("ses_sender", "")
	ends := map[string]int{}
	for _, c := range copies {
		name, told, first := textOf(t, c.Body), 0, at.first[c.Copy]
		for _, notice := range notices {
			if strings.Contains(notice, name) {
				told++
			}
		}
		ended, again := r.zzOutcome(c).Ended, r.send(sender, reviewer, name, name)
		ends[first]++
		switch {
		case ended != first:
			t.Errorf("%s ended first as %q, and its outcome says %q; its sender reads %d notices", name, first, ended, told)
		case first == rolelease.EndConfirmed && told == 0 && again.Outcome == rolelease.SendDelivered:
		case first == rolelease.EndExpired && told == 1 && again.Outcome == rolelease.SendEnded && again.Reason == rolelease.EndExpired:
		default:
			t.Errorf("%s ended first as %q, its sender reads %d notices, and the same send again hears %+v", name, first, told, again)
		}
	}
	t.Logf("of %d messages the two writes met at %d; first was %v, and the sender reads %d notices", messages, at.met, ends, len(notices))
	if at.met < messages/2 || ends[rolelease.EndConfirmed] == 0 || ends[rolelease.EndExpired] == 0 {
		t.Errorf("the two met at %d of %d messages, and first was %v", at.met, messages, ends)
	}
	if n := r.inMailbox(); n != 0 {
		t.Errorf("%d copies are left", n)
	}
	if a.reads(); a.gapAt == 0 {
		t.Error("the holder does not hear of the gap")
	}
}

func TestZZNoReadLooksEmptyWhileTheOutcomesAreGone(t *testing.T) {
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	r.sent(sender, "one")
	r.sent(sender, "two")
	rolestoretest.Delete(t, r.admin, "KV_"+bus.RoleOutcomesBucket)
	for range 3 {
		got := a.triesToRead(0)
		t.Logf("while the outcomes are gone a read hears %s with %d copies", got.Result, len(got.Copies))
		if got.Result == native.RoleCatchupResultPage && len(got.Copies) != 2 {
			t.Errorf("the page holds %d copies of 2", len(got.Copies))
		}
	}
	rolestoretest.ProvisionMissing(t, r.cluster, r.admin)
	if got := a.handles(); strings.Join(got, " ") != "one two" {
		t.Errorf("after the outcomes are made again the holder handles %q", got)
	}
}
