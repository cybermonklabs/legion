package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

func TestScratchTheRoleServiceRefusesASendToAnUnresponsiveHolderInRealTime(t *testing.T) {
	r := newSignInRig(t)
	conn := r.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(signInProject, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	session, epoch := r.claims(t, signInServed)
	claimed := time.Now()
	text := "words for a silent holder"
	send := func(key string) (notify.Published, error) {
		return service.Publish(t.Context(), notify.RoleTopicPrefix+signInServed, text, map[string]string{"kind": "example"}, key)
	}
	if taken, err := send("legion-outbox:1:1"); err != nil || taken != (notify.Published{Holder: session, Epoch: epoch}) {
		t.Fatalf("control: while %s is live the send = %+v, %v; want it delivered with the epoch %d", session, taken, err, epoch)
	}
	if mailbox, listener := r.storedIn(t, native.RoleMailboxStream, text), r.stored(t, text); mailbox != 1 || listener != 0 {
		t.Fatalf("control: the delivered message is stored %d times in the mailbox and %d times in the listener's stream, want 1 and 0", mailbox, listener)
	}
	text = "later words for a silent holder"
	time.Sleep(time.Until(claimed.Add(5*time.Minute + 5*time.Second)))
	holder, err := service.RoleHolder(t.Context(), signInServed)
	if err != nil || holder.Session != session || holder.State != notify.StateUnresponsive || holder.Epoch != epoch || holder.Gone {
		t.Fatalf("the holder = %+v, %v; want %s unresponsive with the epoch %d", holder, err, session, epoch)
	}
	taken, err := send("legion-outbox:2:1")
	if !errors.Is(err, notify.ErrHolderUnresponsive) || !errors.Is(err, notify.ErrPublishRefused) || taken.Epoch != epoch {
		t.Fatalf("the send = %+v, %v; want a refusal that names an unresponsive holder and its epoch %d", taken, err, epoch)
	}
	if mailbox, listener := r.storedIn(t, native.RoleMailboxStream, text), r.stored(t, text); mailbox != 0 || listener != 0 {
		t.Fatalf("the refused message is stored %d times in the mailbox and %d times in the listener's stream, want none", mailbox, listener)
	}
	t.Logf("silent for %s: holder=%+v; send=%+v, %v; mailbox copies 0; listener copies 0", time.Since(claimed).Round(time.Second), holder, taken, err)
}
