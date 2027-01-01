//go:build testhooks

package bus

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const readGapWait = 2 * time.Second

type gapHeldGet struct {
	nats.KeyValue
	reached func()
	open    <-chan struct{}
	first   chan<- gapFirstAnswer
}

type gapFirstAnswer struct {
	entry nats.KeyValueEntry
	err   error
}

func (l gapHeldGet) readsDirectly() bool { return readsDirect(l.KeyValue) }

func (l gapHeldGet) Get(key string) (nats.KeyValueEntry, error) {
	l.reached()
	<-l.open
	entry, err := l.KeyValue.Get(key)
	select {
	case l.first <- gapFirstAnswer{entry: entry, err: err}:
	default:
	}
	return entry, err
}

type gapSecondSend struct {
	first    gapFirstAnswer
	sent     int
	revision uint64
	written  error
}

type ownConn struct {
	conn *nats.Conn
	sent uint64
}

func ownConnOf(client *Client) <-chan ownConn {
	closed := make(chan ownConn, 1)
	hook := func(nc *nats.Conn) {
		select {
		case closed <- ownConn{conn: nc, sent: nc.Stats().OutMsgs}:
		default:
		}
	}
	client.definiteClose.Store(&hook)
	return closed
}

func requireAlone(t *testing.T, closed <-chan ownConn, shared *nats.Conn, what string) {
	t.Helper()
	own := testwait.Receive(t, "the connection of "+what+"'s second send to close", closed)
	if own.conn == shared || own.sent != 1 {
		t.Fatalf("%s's second send went on a connection that carried %d publishes (the shared one: %t), want one of its own that carried it alone",
			what, own.sent, own.conn == shared)
	}
}

func entryValue(entry nats.KeyValueEntry) string {
	if entry == nil {
		return "no entry"
	}
	return string(entry.Value())
}

func TestAKeyReadThatHearsARefusalBeforeItsPublishTakesItsAnswerFromItsSecondSend(t *testing.T) {
	t.Parallel()
	const bucket, key = "envoy_read_gap", "key"
	read := jsAPI("DIRECT.GET", "KV_"+bucket, "$KV."+bucket+"."+key)
	setup := []string{"_INBOX.>", accountInfoSubject(), openSubject(bucket), createSubject(bucket), "$KV." + bucket + ".>"}
	for _, row := range []struct {
		name     string
		answered bool
	}{
		{"its second send is answered", true},
		{"its second send draws no verdict", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			grant := testnats.StartNkeyGranted(t, public, setup...)
			relay := testnats.StartUnansweredRelayOn(t, grant.URL, read)
			client := relayedClient(t, relay, WithEnvironment(testnats.SeedOnly(seed)), WithRequestWait(readGapWait))
			conn := client.Connection()
			js, err := conn.JetStream(nats.MaxWait(untilGiveUp(t)))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
			if err != nil {
				t.Fatalf("create the bucket: %v", err)
			}
			if subjects := kv.getSubjects(key)(); !slices.Equal(subjects, []string{read}) {
				t.Fatalf("a Get of %s sends on %v, want %s, the subject the relay counts", key, subjects, read)
			}
			if _, err := kv.Legacy().Put(key, []byte("first")); err != nil {
				t.Fatalf("write %s: %v", key, err)
			}
			earlier := holdRefusal(t, conn, read)
			grant.Grant(t, slices.Concat(setup, []string{read})...)
			if client.Connection() != conn || conn.Stats().Reconnects != 0 {
				t.Fatal("the grant came with a new connection, so the earlier refusal is not on the read's connection and the row proves nothing")
			}
			drops := 1
			if row.answered {
				drops = 0
			}
			relay.PassThenDrop(1, drops)

			reached, open, firsts, seconds := make(chan struct{}), make(chan struct{}), make(chan gapFirstAnswer, 1), make(chan gapSecondSend, 1)
			release := sync.OnceFunc(func() { close(open) })
			t.Cleanup(release)
			beforeDial := func() {
				release()
				second := gapSecondSend{first: <-firsts, sent: relay.Sent()}
				if row.answered {
					second.revision, second.written = kv.Legacy().Put(key, []byte("second"))
				}
				select {
				case seconds <- second:
				default:
				}
			}
			client.beforeDefiniteDial.Store(&beforeDial)
			closed := ownConnOf(client)
			held := NewKeyValue(gapHeldGet{KeyValue: kv.Legacy(), reached: sync.OnceFunc(func() { close(reached) }), open: open, first: firsts}, kv.WatchHandle(), kv.Streams())

			got := runCall(func() (nats.KeyValueEntry, error) { return held.Get(key) })
			testwait.Receive(t, "the read to arm its send and stop before nats.go publishes it", reached)
			earlier.handle(t)
			entry, err := got.await(t, "the read to end")
			if row.answered {
				if err != nil || entryValue(entry) != "second" {
					t.Fatalf("the read answered %s, %v, want %q from its second send: the refusal it heard before nats.go published it is not its own",
						entryValue(entry), err, "second")
				}
			} else if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
				t.Fatalf("the read whose second send drew no verdict answered %s, %v, want ErrPublishUncertain and no ErrPublishDenied", entryValue(entry), err)
			}

			second := testwait.Receive(t, "the read to send again on a connection of its own", seconds)
			if second.first.err != nil || entryValue(second.first.entry) != "first" {
				t.Fatalf("the read's first send answered %s, %v, want %q: it still goes out after the refusal and reaches the server",
					entryValue(second.first.entry), second.first.err, "first")
			}
			if second.sent != 1 {
				t.Fatalf("sends of %s before the second send = %d, want 1: the read's first send, on the shared connection", read, second.sent)
			}
			if row.answered && (second.written != nil || entry.Revision() != second.revision) {
				t.Fatalf("the read answered revision %d, want %d, the write made after its first send was answered (write: %v)", entry.Revision(), second.revision, second.written)
			}
			if sends := relay.Sent(); sends != 2 {
				t.Fatalf("sends of %s = %d, want 2: the first on the shared connection and the second alone on a connection of its own", read, sends)
			}
			requireAlone(t, closed, conn, "the read")
		})
	}
}
