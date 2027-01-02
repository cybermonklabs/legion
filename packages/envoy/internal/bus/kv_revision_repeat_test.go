//go:build testhooks

package bus

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRepeatOfARefusedRevisionReadRefusesAnotherRevisionsMessage(t *testing.T) {
	t.Parallel()
	const bucket = "kv_repeat_crossed"
	read := "$JS.API.STREAM.MSG.GET.KV_" + bucket
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: probedGrant(read)})
	admin, err := testnats.Connect(t, granted.AdminURL).JetStream()
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	stored, err := admin.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, History: 2, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket %s: %v", bucket, err)
	}
	for _, value := range []string{"first", "second"} {
		if _, err := stored.Put("key", []byte(value)); err != nil {
			t.Fatalf("put %s: %v", value, err)
		}
	}
	var crossed atomic.Bool
	relay := testnats.StartPublishRewriteRelayOn(t, granted.URL(), read, func(request []byte) ([]byte, error) {
		if crossed.Load() {
			return bytes.Replace(request, []byte(`"seq":1}`), []byte(`"seq":2}`), 1), nil
		}
		return request, nil
	})
	client, err := Connect([]string{relay.URL()}, WithEnvironment(testnats.SeedOnly(seed)), WithRequestWait(probedAnsweredWait))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := OpenKeyValue(t.Context(), client.Conn, js, bucket)
	if err != nil {
		t.Fatalf("open bucket %s through the relay: %v", bucket, err)
	}
	var dials atomic.Int64
	dialing, ready := make(chan struct{}), make(chan struct{})
	hook := func(ctx context.Context) {
		if dials.Add(1) > 1 {
			return
		}
		select {
		case dialing <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-ready:
		case <-ctx.Done():
		}
	}
	client.definiteDialIn.Store(&hook)
	type answer struct {
		entry nats.KeyValueEntry
		err   error
	}
	ctx := testwait.Context(t)
	ended := make(chan answer, 1)
	go func() {
		entry, err := kv.GetRevisionFromLeader(ctx, "key", 1)
		ended <- answer{entry: entry, err: err}
	}()
	select {
	case <-dialing:
		crossed.Store(true)
		granted.Regrant(t, testnats.GrantedUser{Public: public, Grant: probedGrant()})
		close(ready)
	case got := <-ended:
		t.Fatalf("the read of revision 1 = %v, %v before it dialed a connection for its repeat, want the refusal of %s to leave it uncertain", got.entry, got.err, read)
	case <-testwait.GiveUpContext(t).Done():
		t.Fatal("the read of revision 1 neither dialed a connection for its repeat nor ended")
	}
	got := testwait.Receive(t, "the end of the read of revision 1", ended)
	if got.entry != nil || !errors.Is(got.err, ErrOtherAnswer) {
		value := "no entry"
		if got.entry != nil {
			value = string(got.entry.Value())
		}
		t.Fatalf("the read of revision 1, whose repeat the server answered with revision 2, = %s, %v; want ErrOtherAnswer and no entry", value, got.err)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("the read of revision 1 dialed %d connections for a definite answer, want 1, its repeat's", got)
	}
}
