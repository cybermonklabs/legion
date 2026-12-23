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
)

func deniedRelayedClient(t *testing.T, dropped string, deny ...string) (*nats.Conn, *Client, *testnats.UnansweredRelay) {
	t.Helper()
	return deniedRelayedClientWith(t, nil, dropped, deny...)
}

func deniedRelayedClientWith(t *testing.T, options []ConnectOption, dropped string, deny ...string) (*nats.Conn, *Client, *testnats.UnansweredRelay) {
	t.Helper()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, deny...)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, dropped)
	client, err := Connect([]string{relay.URL()}, answered(t, append([]ConnectOption{WithEnvironment(testnats.SeedOnly(seed))}, options...)...)...)
	if err != nil {
		t.Fatalf("connect as the denied user through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return admin, client, relay
}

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

func lostWaitEnds(t *testing.T, fake *clocktest.Fake, end time.Time) func(ended func() bool) {
	return func(ended func() bool) { moveToUnlessEnded(t, fake, end, "the lost request's wait", ended) }
}

func readModeBucket(t *testing.T, admin *nats.Conn, client *Client, bucket, key string, direct, messageReads bool) (KeyValue, uint64) {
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
	if messageReads {
		js, err := client.Conn.JetStream(nats.MaxWait(testwait.UntilGiveUp(t)))
		if err != nil {
			t.Fatalf("open the client's JetStream context of the give-up's wait: %v", err)
		}
		kv, err := OpenKeyValue(testwait.Context(t), client.Conn, js, bucket)
		if err != nil {
			t.Fatalf("open the handle on bucket %s: %v", bucket, err)
		}
		return kv, revision
	}
	return shortWaitKeyValue(t, client.Conn, bucket), revision
}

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
		options := func(t *testing.T) []ConnectOption {
			return append([]ConnectOption{WithRequestWait(refusedWait), WithBucketReadTimeout(testwait.UntilGiveUp(t))}, read.client...)
		}
		t.Run(read.name+" lost beside a refusal of a request it does not send", func(t *testing.T) {
			t.Parallel()
			admin, client, relay := deniedRelayedClientWith(t, options(t), read.own, read.other)
			kv, revision := readModeBucket(t, admin, client, bucket, key, read.direct, read.client != nil)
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
			admin, client, relay := deniedRelayedClientWith(t, options(t), read.own, read.own)
			kv, revision := readModeBucket(t, admin, client, bucket, key, read.direct, read.client != nil)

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
