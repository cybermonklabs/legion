package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnkeys"
)

// deniedRelayedClient starts a server whose one user may publish to anything but deny
// (testnats.StartNkeyDenied), and returns a connection to it as its admin, who may do anything, and
// a client connected as that user through a relay that counts and drops the sends of dropped
// (testnats.UnansweredRelay). The client is a bus client, so the server's refusals are recorded
// for it.
func deniedRelayedClient(t *testing.T, dropped string, deny ...string) (*nats.Conn, *Client, *testnats.UnansweredRelay) {
	t.Helper()
	return deniedRelayedClientWith(t, nil, dropped, deny...)
}

// deniedRelayedClientWith is deniedRelayedClient whose client connects with options too, such as
// the stream message reads an edge listener's client takes (WithStreamMessageReads). The client's
// JetStream requests wait to the test's give-up (answered) unless options set a wait of their own.
func deniedRelayedClientWith(t *testing.T, options []ConnectOption, dropped string, deny ...string) (*nats.Conn, *Client, *testnats.UnansweredRelay) {
	t.Helper()
	seed, public := testnkeys.User(t)
	uri := testnats.StartNkeyDenied(t, public, deny...)
	admin, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect as the server's admin: %v", err)
	}
	t.Cleanup(admin.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, dropped)
	client, err := Connect([]string{relay.URL()}, answered(t, append([]ConnectOption{WithEnvironment(testnats.SeedOnly(seed))}, options...)...)...)
	if err != nil {
		t.Fatalf("connect as the denied user through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return admin, client, relay
}

// besideRefusal makes call on a goroutine of its own (runCall) while the connection earns two
// refusals of subject, a request call does not send at that moment, once call's own request is on
// the wire (refusalOfAnotherSubject), and then runs release, when it is not nil, given whether call
// has ended: what lets call's own request end once the refusals are in the record, a request the
// relay holds let go (HoldNext) or the clock moved past the wait of one the relay dropped. The
// waits for those refusals end when call returns, so a call that took a refusal it did not earn is
// judged at once. It returns call's error, and requireLeft, which the row runs once it has judged
// that error, named what: it fails the row unless the refusal was recorded before call ended,
// since one recorded after the call had read the record could not have answered it and the row
// would hold nothing, and unless the refusal is still in the record for the request that earned it.
func besideRefusal(t *testing.T, relay *testnats.UnansweredRelay, client *Client, subject string, release func(ended func() bool), call func() error) (requireLeft func(what string), err error) {
	t.Helper()
	owner := clientOwning(client.Conn)
	if owner == nil {
		t.Fatal("no client owns the connection, so nothing records the server's refusals")
	}
	sentAt := time.Now()
	called := runCall(func() (struct{}, error) { return struct{}{}, call() })
	_, denial := refusalOfAnotherSubject(t, relay, owner, client.Conn, subject, called.ended)
	if release != nil {
		release(called.ended)
	}
	_, err = called.await(t, "the call beside the refusals of "+subject+" to end")
	return func(what string) {
		t.Helper()
		if denial == nil {
			t.Fatalf("the connection recorded no refusal of %s before the %s ended, so the %s met none and this row holds nothing",
				subject, what, what)
		}
		if denial := owner.deniedPublish(subject, sentAt); denial == nil {
			t.Fatalf("the record holds no refusal of %s after the %s: the %s took it", subject, what, what)
		}
	}, err
}

// requireUnansweredBeside runs call, named what, whose own request the relay drops, beside two
// refusals of subject, a request call does not send then (besideRefusal), and then release, when
// it is not nil, which lets call's own request end. It requires call to end with its own unanswered
// request, and not with that refusal, and the refusal to be left in the record.
func requireUnansweredBeside(t *testing.T, relay *testnats.UnansweredRelay, client *Client, what, subject string, release func(ended func() bool), call func() error) {
	t.Helper()
	requireLeft, err := besideRefusal(t, relay, client, subject, release, call)
	if errors.Is(err, ErrPublishDenied) {
		t.Fatalf("the %s, whose own request drew no answer, ended with %v, the refusal of %s, which it did not send then; want its own unanswered request",
			what, err, subject)
	}
	if !unanswered(err) {
		t.Fatalf("the %s, whose own request drew no answer, = %v, want its own unanswered request", what, err)
	}
	requireLeft(what)
}

// requireUnansweredBesideInTime is requireUnansweredBeside, release nil, for a call whose own
// request the relay drops and whose wait is refusedWait, which nats.go runs on the wall clock and
// gives no context the row could end on a fake. The call reads the record only once that wait has
// ended (refusedAfter), so the two refusals of subject the row earns beside it must be in the record
// by then, or the call meets none and the attempt holds nothing: an attempt whose call ends
// unanswered before they are in is not yet one the row can judge, and is made again, a fresh call
// with the relay armed afresh, once the refusals it earned are in the record, so none of them
// reaches the next attempt's count. Each attempt sends the call's own request once. A call that
// takes a refusal, or ends other than unanswered, fails the row at once; an attempt whose refusals
// came in time is judged as requireUnansweredBeside judges one; and a row whose refusals never come
// in time fails at the give-up, naming the last attempt's error.
func requireUnansweredBesideInTime(t *testing.T, relay *testnats.UnansweredRelay, client *Client, what, subject string, call func() error) {
	t.Helper()
	owner := clientOwning(client.Conn)
	if owner == nil {
		t.Fatal("no client owns the connection, so nothing records the server's refusals")
	}
	testwait.Until(t, "the "+what+", whose own request the relay drops, to end with both refusals of "+subject+" recorded within its wait", func() (error, bool) {
		relay.Arm(1)
		sentAt := time.Now()
		called := runCall(func() (struct{}, error) { return struct{}{}, call() })
		earnedAt, denial := refusalOfAnotherSubject(t, relay, owner, client.Conn, subject, called.ended)
		_, err := called.await(t, "the call beside the refusals of "+subject+" to end")
		if errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the %s, whose own request drew no answer, ended with %v, the refusal of %s, which it did not send then; want its own unanswered request",
				what, err, subject)
		}
		if !unanswered(err) {
			t.Fatalf("the %s, whose own request drew no answer, = %v, want its own unanswered request", what, err)
		}
		awaitSent(t, relay, 1, "the "+what+"'s own request at the relay")
		if sends := relay.Sent(); sends != 1 {
			t.Fatalf("sends of %s = %d, want 1: the %s sends that request and no other", relay.Subject(), sends, what)
		}
		if denial == nil {
			if !earnedAt.IsZero() {
				testwait.Until(t, "both refusals of "+subject+" that the "+what+" ended without in the record", func() (int, bool) {
					recorded := owner.recordedDenials(subject, earnedAt)
					return recorded, recorded >= 2
				})
			}
			return err, false
		}
		if left := owner.deniedPublish(subject, sentAt); left == nil {
			t.Fatalf("the record holds no refusal of %s after the %s: the %s took it", subject, what, what)
		}
		return err, true
	})
}

// lostWaitEnds is a release for besideRefusal that moves fake to the end of the wait of the request
// the relay dropped, armed at end, once the refusals beside it are in the record.
func lostWaitEnds(t *testing.T, fake *clocktest.Fake, end time.Time) func(ended func() bool) {
	return func(ended func() bool) { moveToUnlessEnded(t, fake, end, "the lost request's wait", ended) }
}

// readModeBucket has admin create bucket, with AllowDirect, as CreateKeyValue makes every bucket,
// when direct, and without it, as a stream made otherwise can be, writes key in it, and returns
// client's handle on it, opened as a rebuild opens one (OpenKeyValue) through a JetStream context
// whose wait is refusedWait (shortWaitKeyValue), and the key's revision.
func readModeBucket(t *testing.T, admin *nats.Conn, client *Client, bucket, key string, direct bool) (KeyValue, uint64) {
	t.Helper()
	js, err := admin.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	if direct {
		_, err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	} else {
		_, err = js.AddStream(&nats.StreamConfig{
			Name:              "KV_" + bucket,
			Subjects:          []string{"$KV." + bucket + ".>"},
			MaxMsgsPerSubject: 1,
			Storage:           nats.MemoryStorage,
			AllowRollup:       true,
			DenyDelete:        true,
			Discard:           nats.DiscardNew,
		})
	}
	if err != nil {
		t.Fatalf("create the bucket (AllowDirect %t): %v", direct, err)
	}
	written, err := js.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the admin's handle on the bucket: %v", err)
	}
	revision, err := written.Put(key, []byte("value"))
	if err != nil {
		t.Fatalf("write %s: %v", key, err)
	}
	return shortWaitKeyValue(t, client.Conn, bucket), revision
}

// A read of a key or of a revision takes only the refusal of the request its handle sends. nats.go
// sends a read through a handle on a stream that allows direct gets as a direct get, and through
// one on a stream that does not as a get from the stream's leader, never the other (readsDirect).
// A handle of a client that reads with stream message gets (WithStreamMessageReads), an edge
// listener's, sends every read as a get from the stream's leader, on a stream that allows direct
// gets too (streamMessageReads). So a read whose own request lost its answer, while the connection
// earned the refusal of the request the other kind of handle sends, reports its own silence and
// leaves that refusal in the record; and a read whose own request the grant refuses names that
// refusal, ErrPublishDenied with the server's text. A direct get, and a get from the leader
// through nats.go's handle, name it once the request has waited out its own wait (RequestTimeout,
// 10 s, in a program): nats-server drops a refused request unanswered and reports the refusal only
// on the connection, so such a read does not fail at once. A stream message read ends as that
// report arrives (leaderGet). What the handle's kind decides is which refusal the read names, its
// own or none (a deadline).
//
// Each row starts a server of its own, whose user may publish to anything but the one subject the
// row refuses, and the server's admin makes the bucket there. The handle under test is the user's,
// through a relay that drops the one send of the handle's own request that a lost row drops; the
// relay's count of that request is the row's proof of which request the handle sent. A read the
// relay drops ends at the end of its own wait, and so does a read the grant refuses but a stream
// message read: nats.go gives a read that wait from the handle's JetStream context, and the bus
// gives a stream message read the client's request wait, and neither takes a context of the read's
// own: that wait is refusedWait here. A read the row needs answered, the one the relay lets
// through, is made again until it is answered, and a read whose refusal, or the refusals beside it,
// the record holds only after its wait is made again until it holds them within it
// (requireUnansweredBesideInTime, refusedInTime).
func TestAReadTakesOnlyTheRefusalOfTheRequestItsHandleSends(t *testing.T) {
	t.Parallel()
	const bucket, key = "envoy_read_mode", "key"
	stream := "KV_" + bucket
	directByKey := jsAPI("DIRECT.GET", stream, "$KV."+bucket+"."+key)
	directBySequence := jsAPI("DIRECT.GET", stream)
	fromLeader := jsAPI("STREAM.MSG.GET", stream)
	get := func(kv KeyValue, _ uint64) (nats.KeyValueEntry, error) { return kv.Get(key) }
	getRevision := func(kv KeyValue, revision uint64) (nats.KeyValueEntry, error) { return kv.GetRevision(key, revision) }
	messageReads := []ConnectOption{WithStreamMessageReads()}
	for _, read := range []struct {
		name       string
		direct     bool
		own, other string
		call       func(KeyValue, uint64) (nats.KeyValueEntry, error)
		client     []ConnectOption
	}{
		{"direct Get", true, directByKey, fromLeader, get, nil},
		{"direct GetRevision", true, directBySequence, fromLeader, getRevision, nil},
		{"leader Get", false, fromLeader, directByKey, get, nil},
		{"leader GetRevision", false, fromLeader, directBySequence, getRevision, nil},
		{"stream message Get", true, fromLeader, directByKey, get, messageReads},
		{"stream message GetRevision", true, fromLeader, directBySequence, getRevision, messageReads},
	} {
		options := append([]ConnectOption{WithRequestWait(refusedWait)}, read.client...)
		t.Run(read.name+" lost beside a refusal of a request it does not send", func(t *testing.T) {
			t.Parallel()
			admin, client, relay := deniedRelayedClientWith(t, options, read.own, read.other)
			kv, revision := readModeBucket(t, admin, client, bucket, key, read.direct)
			// The grant covers the handle's own request, so a read the relay lets through is
			// answered: made again while it ends on its short wait rather than on an answer.
			testwait.Until(t, "the "+read.name+" the relay lets through to be answered", func() (any, bool) {
				entry, err := read.call(kv, revision)
				if unanswered(err) {
					return err, false
				}
				if err != nil || string(entry.Value()) != "value" {
					t.Fatalf("the %s the relay let through = %v, want the value written", read.name, err)
				}
				return nil, true
			})

			requireUnansweredBesideInTime(t, relay, client, read.name, read.other, func() error {
				_, err := read.call(kv, revision)
				return err
			})
		})
		t.Run(read.name+" whose own request is refused", func(t *testing.T) {
			t.Parallel()
			admin, client, relay := deniedRelayedClientWith(t, options, read.own, read.own)
			kv, revision := readModeBucket(t, admin, client, bucket, key, read.direct)

			err := refusedInTime(t, relay, client, read.name, read.own, func() error {
				_, err := read.call(kv, revision)
				return err
			})
			if want := `Permissions Violation for Publish to "` + read.own + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused %s = %v, want it to name %q", read.name, err, want)
			}
		})
	}
}

// A consumer's create takes only the refusal of the subject it sends. nats.go sends the create of
// a named consumer to one subject, chosen by the server's version and the consumer's filter
// (consumerCreateSubject); on this server, 2.15, that is the consumer's create, with the filter
// subject in it when the consumer has one other than ">". So a create whose own request lost its
// answer, while the connection earned the refusal of a sibling subject the create did not send,
// ends at its own wait and leaves that refusal in the record; and a create whose own subject the
// grant refuses ends at once naming that refusal. AddConsumer reads the consumer first, which the
// server answers ("stream not found": no stream is needed), and then creates it; UpdateConsumer
// only creates. Both go through the client's own JetStream context (readsRefusals).
//
// A filter that ends in a full wildcard, as the Dispatch intake's `notifications.github.>` does,
// puts that wildcard at the end of the create's subject, and the subject is still matched as it is
// sent: the refusal of a narrower create of the same consumer is another request's.
//
// Each call is given its own wait of RequestTimeout on a clock of the row's own (fakeWait), in
// place of the client's own request wait: a lost create ends once the row moves that clock to its
// end, which it does once the refusals beside it are in the record, and a refused create, on a
// clock the row never moves, ends, if at all, on its refusal.
func TestAConsumerCreateTakesOnlyTheRefusalOfTheSubjectItSends(t *testing.T) {
	t.Parallel()
	const stream, name, filter, wide = "ENVOY_CONSUMER_SUBJECT", "subject", "events.x", "notifications.github.>"
	unfiltered := jsAPI("CONSUMER.CREATE", stream, name)
	filtered := jsAPI("CONSUMER.CREATE", stream, name, filter)
	durableCreate := jsAPI("CONSUMER.DURABLE.CREATE", stream, name)
	wideFiltered := jsAPI("CONSUMER.CREATE", stream, name, wide)
	narrower := jsAPI("CONSUMER.CREATE", stream, name, "notifications.github.x")
	add := func(js nats.JetStreamContext, cfg *nats.ConsumerConfig, wait nats.JSOpt) error {
		_, err := js.AddConsumer(stream, cfg, wait)
		return err
	}
	update := func(js nats.JetStreamContext, cfg *nats.ConsumerConfig, wait nats.JSOpt) error {
		_, err := js.UpdateConsumer(stream, cfg, wait)
		return err
	}
	for _, create := range []struct {
		name         string
		call         func(nats.JetStreamContext, *nats.ConsumerConfig, nats.JSOpt) error
		cfg          nats.ConsumerConfig
		own, sibling string
	}{
		{"AddConsumer of a durable", add, nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy}, unfiltered, durableCreate},
		{"AddConsumer of a filtered durable", add, nats.ConsumerConfig{Durable: name, FilterSubject: filter, AckPolicy: nats.AckExplicitPolicy}, filtered, unfiltered},
		{"AddConsumer of a durable filtered on every subject", add, nats.ConsumerConfig{Durable: name, FilterSubject: ">", AckPolicy: nats.AckExplicitPolicy}, unfiltered, durableCreate},
		{"UpdateConsumer of a durable", update, nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy}, unfiltered, durableCreate},
		{"UpdateConsumer of a named filtered consumer", update, nats.ConsumerConfig{Name: name, FilterSubject: filter, AckPolicy: nats.AckExplicitPolicy}, filtered, unfiltered},
		{"AddConsumer of a durable filtered on a full wildcard", add, nats.ConsumerConfig{Durable: name, FilterSubject: wide, AckPolicy: nats.AckExplicitPolicy}, wideFiltered, narrower},
		{"UpdateConsumer of a durable filtered on a full wildcard", update, nats.ConsumerConfig{Durable: name, FilterSubject: wide, AckPolicy: nats.AckExplicitPolicy}, wideFiltered, narrower},
	} {
		t.Run(create.name+" lost beside a refusal of a subject it does not send", func(t *testing.T) {
			t.Parallel()
			_, client, relay := deniedRelayedClient(t, create.own, create.sibling)
			cfg := create.cfg
			start := time.Now()
			fake := clocktest.New(start)
			wait, releaseWait := fakeWait(t.Context(), fake)
			defer releaseWait()

			relay.Arm(1)
			requireUnansweredBeside(t, relay, client, create.name, create.sibling, lostWaitEnds(t, fake, start.Add(RequestTimeout)), func() error {
				return create.call(client.JS(), &cfg, wait)
			})
			if sends := relay.Sent(); sends != 1 {
				t.Fatalf("sends of %s = %d, want 1: the row's create sends that subject and no other", create.own, sends)
			}
		})
		t.Run(create.name+" whose own subject is refused", func(t *testing.T) {
			t.Parallel()
			_, client, relay := deniedRelayedClient(t, create.own, create.own)
			cfg := create.cfg
			wait, releaseWait := fakeWait(t.Context(), clocktest.New(time.Now()))
			defer releaseWait()

			relay.Arm(0)
			created := runCall(func() (struct{}, error) { return struct{}{}, create.call(client.JS(), &cfg, wait) })
			_, err := created.await(t, "the "+create.name+" the grant refuses to end on the refusal: its wait runs on a clock the row never moves")
			if !errors.Is(err, ErrPublishDenied) {
				t.Fatalf("the %s, whose subject %s the grant refuses, = %v, want ErrPublishDenied", create.name, create.own, err)
			}
			if want := `Permissions Violation for Publish to "` + create.own + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused %s = %v, want it to name %q", create.name, err, want)
			}
			if sends := relay.Sent(); sends != 1 {
				t.Fatalf("sends of %s = %d, want 1: the row's create sends that subject", create.own, sends)
			}
		})
	}
}

// A create on a connection that has not connected yet, a client's that connects in the background
// (WithConnectInBackground) to a server that is not there, reads no server version, which nats.go
// reads as an older server's (consumerCreateSubject). It sends nothing: a bus connection buffers
// nothing until it is connected, so nats.go fails the create at once with its own error, and the
// create neither waits for an answer nor takes a refusal. Each create is given its own wait of
// RequestTimeout on a clock the row never moves (fakeWait), so it ends, if at all, on nats.go's
// own error.
func TestACreateBeforeTheFirstConnectEndsAtOnceWithItsOwnError(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{"nats://127.0.0.1:1"}, WithEnvironment(testnats.SeedOnly("")), WithConnectInBackground())
	if err != nil {
		t.Fatalf("connect in the background: %v", err)
	}
	t.Cleanup(client.Close)
	if version := client.Conn.ConnectedServerVersion(); version != "" {
		t.Fatalf("a connection that never connected reports server version %q, want none, and this row holds nothing", version)
	}
	wait, releaseWait := fakeWait(t.Context(), clocktest.New(time.Now()))
	defer releaseWait()
	cfg := nats.ConsumerConfig{Durable: "unconnected", AckPolicy: nats.AckExplicitPolicy}
	for name, call := range map[string]func() error{
		"AddConsumer":    func() error { _, err := client.JS().AddConsumer("ENVOY_UNCONNECTED", &cfg, wait); return err },
		"UpdateConsumer": func() error { _, err := client.JS().UpdateConsumer("ENVOY_UNCONNECTED", &cfg, wait); return err },
	} {
		called := runCall(func() (struct{}, error) { return struct{}{}, call() })
		_, err := called.await(t, name+" before the first connect to end on nats.go's own error: its wait runs on a clock the row never moves")
		if !errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, ErrPublishDenied) {
			t.Errorf("%s before the first connect = %v, want nats.ErrReconnectBufExceeded: nothing is sent, so nothing is refused", name, err)
		}
	}
}

// AddConsumer of a named consumer takes only the refusal of the request it is on. nats.go's
// AddConsumer reads the consumer and creates it only when the read finds no consumer
// (nats.go@v1.55.0 jsm.go:447-471), so a refusal of the create does not answer the call while its
// read is in flight, nor once the read has found the consumer and no create is sent. The grant of
// each row refuses the consumer's create, and the row has the connection earn that refusal, as
// another request of the same consumer would, while the call's read waits: once with the read
// lost, which the call answers with its own silence, and once with the read held and then
// answered over a consumer the server's admin made, which the call answers with that consumer.
// The call is given its own wait of RequestTimeout on a clock of the row's own (fakeWait): the row
// moves it to the lost read's end once the refusals are in the record, and never moves it for the
// held read, which the relay lets go then.
func TestAnAddConsumerTakesOnlyTheRefusalOfTheRequestItIsOn(t *testing.T) {
	t.Parallel()
	const stream, name = "ENVOY_ADD_CONSUMER_STEP", "step"
	read := jsAPI("CONSUMER.INFO", stream, name)
	create := jsAPI("CONSUMER.CREATE", stream, name)
	config := nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy}
	t.Run("its read lost beside a refusal of its create", func(t *testing.T) {
		t.Parallel()
		_, client, relay := deniedRelayedClient(t, read, create)
		cfg := config
		start := time.Now()
		fake := clocktest.New(start)
		wait, releaseWait := fakeWait(t.Context(), fake)
		defer releaseWait()

		relay.Arm(1)
		requireUnansweredBeside(t, relay, client, "AddConsumer", create, lostWaitEnds(t, fake, start.Add(RequestTimeout)), func() error {
			_, err := client.JS().AddConsumer(stream, &cfg, wait)
			return err
		})
		if sends := relay.Sent(); sends != 1 {
			t.Fatalf("reads of the consumer = %d, want 1: a read lost is the call's answer", sends)
		}
	})
	t.Run("its read held over a found consumer beside a refusal of its create", func(t *testing.T) {
		t.Parallel()
		admin, client, relay := deniedRelayedClient(t, read, create)
		js, err := admin.JetStream(nats.MaxWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("open the admin's JetStream: %v", err)
		}
		if _, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"add.consumer.step.>"}, Storage: nats.MemoryStorage}); err != nil {
			t.Fatalf("the admin creates the stream: %v", err)
		}
		cfg := config
		if _, err := js.AddConsumer(stream, &cfg); err != nil {
			t.Fatalf("the admin creates the consumer: %v", err)
		}
		wait, releaseWait := fakeWait(t.Context(), clocktest.New(time.Now()))
		defer releaseWait()

		release := make(chan struct{})
		relay.HoldNext(release)
		requireLeft, err := besideRefusal(t, relay, client, create, func(func() bool) { close(release) }, func() error {
			_, err := client.JS().AddConsumer(stream, &cfg, wait)
			return err
		})
		if err != nil {
			t.Fatalf("an AddConsumer whose read found the consumer = %v, want the consumer: the refusal of %s is of a create it never sent", err, create)
		}
		requireLeft("AddConsumer")
	})
}

// A start's create of a bucket takes only the refusal of the request it is on. nats.go's
// CreateKeyValue asks the account for its JetStream info, then creates the bucket's stream, and on
// "stream name already in use" reads the stream and may update it (nats.go@v1.55.0 kv.go:422-551);
// EnsureKeyValue makes those requests one at a time (createBucketStream). The grant of each row
// refuses the update of the bucket's stream, and the row has the connection earn that refusal, as
// a raise of the same bucket would, while the start's info request, or its stream's create, has
// lost its answer. The start sends its create again, as it sends any request the server left
// unanswered, and goes on. The start's waits run on a clock of the row's own (WithClock,
// fakeWaitJetStream), which the row moves to the end of the lost request's wait once the
// refusals are in the record.
func TestABucketCreateTakesOnlyTheRefusalOfTheStepItIsOn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, bucket string
		lost         func(bucket string) string
	}{
		{"its account info lost", "envoy_create_step_info", func(string) string { return accountInfoSubject() }},
		{"its stream's create lost", "envoy_create_step_create", createSubject},
	} {
		t.Run(row.name+" beside a refusal of its stream's update", func(t *testing.T) {
			t.Parallel()
			update := updateSubject(row.bucket)
			start := time.Now()
			fake := clocktest.New(start)
			_, client, relay := deniedRelayedClientWith(t, []ConnectOption{WithClock(fake)}, row.lost(row.bucket), update)
			js := fakeWaitJetStreamOn(t, client.Conn, fake)

			relay.Arm(1)
			requireLeft, err := besideRefusal(t, relay, client, update, lostWaitEnds(t, fake, start.Add(RequestTimeout)), func() error {
				_, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.MemoryStorage})
				return err
			})
			if err != nil {
				t.Fatalf("a start whose create lost one answer, beside a refusal of %s, which that request is not = %v, want the start to send its create again and go on", update, err)
			}
			requireLeft("start")
			if sends := relay.Sent(); sends != 2 {
				t.Fatalf("sends of %s = %d, want 2: the lost one and the one sent again", row.lost(row.bucket), sends)
			}
		})
	}
}

// A read from a stream's leader whose watch took a refusal of its subject out of the record either
// answers that refusal or puts it back (refusedByContext). The send stands in for a get the grant
// refused: it waits until the watch cancels it, which the watch does once the refusal is recorded
// after the send began. A send that then ends without an answer, here because its caller's context
// ended before it returned, answers the refusal and not that context's error. A send that the server
// answered all the same leaves the refusal in the record, where the read it is owed to takes it.
// The refusal reaches the client as nats.go hands it a server's -ERR (onAsyncError).
func TestALeaderReadAnswersTheRefusalItsWatchTookOrPutsItBack(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.MSG.GET.KV_refused"
	subjects := func() []string { return []string{subject} }
	refusal := fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject)
	awaitCancel := func(t *testing.T, sendCtx context.Context) {
		if _, ok := testwait.Within(sendCtx.Done(), 30*time.Second); !ok {
			t.Error("the watch never cancelled the send after the refusal was recorded")
		}
	}
	t.Run("its caller's context ends before the send returns", func(t *testing.T) {
		t.Parallel()
		conn := &nats.Conn{}
		client := &Client{Conn: conn}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := refusedByContext(client, ctx, subjects, func(sendCtx context.Context) (struct{}, error) {
			go client.onAsyncError(conn, refusal)
			awaitCancel(t, sendCtx)
			cancel()
			return struct{}{}, sendCtx.Err()
		})
		if !errors.Is(err, ErrPublishDenied) || !strings.Contains(err.Error(), subject) {
			t.Fatalf("the read answered %v, want the refusal of %s", err, subject)
		}
	})
	t.Run("the send is answered", func(t *testing.T) {
		t.Parallel()
		conn := &nats.Conn{}
		client := &Client{Conn: conn}
		_, err := refusedByContext(client, context.Background(), subjects, func(sendCtx context.Context) (struct{}, error) {
			go client.onAsyncError(conn, refusal)
			awaitCancel(t, sendCtx)
			return struct{}{}, nil
		})
		if err != nil {
			t.Fatalf("the answered read answered %v, want its own answer", err)
		}
		if denial := client.deniedPublish(subject, time.Time{}); !errors.Is(denial, ErrPublishDenied) {
			t.Fatalf("the record holds %v for %s after the answered read, want the refusal it was given back", denial, subject)
		}
	})
}

// A refusal put back in the record keeps its subject's queue within publishDenialDepth, as a
// recorded one does: past the depth the subject's oldest violation goes.
func TestARefusalPutBackKeepsItsSubjectsQueueWithinItsDepth(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.MSG.GET.KV_full"
	conn := &nats.Conn{}
	client := &Client{Conn: conn}
	refuse := func() {
		client.onAsyncError(conn, fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject))
	}
	refuse()
	taken, ok := client.takeDeniedPublishOf([]string{subject}, time.Time{})
	if !ok {
		t.Fatalf("the record holds no refusal of %s to take", subject)
	}
	for range publishDenialDepth {
		refuse()
	}
	client.putBackDeniedPublish(taken)
	if got := len(client.deniedPublishes[subject]); got != publishDenialDepth {
		t.Fatalf("the queue of %s holds %d violations after the put-back, want publishDenialDepth (%d)", subject, got, publishDenialDepth)
	}
}
