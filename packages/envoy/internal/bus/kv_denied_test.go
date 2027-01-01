package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADeniedBucketLookupIsSentOnceMoreForItsDefiniteAnswer(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_lookup"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public,
		accountInfoSubject(), createSubject(bucket), "$JS.API.STREAM.UPDATE.KV_"+bucket, "_INBOX.>")
	fake := clocktest.New(time.Now())
	relay := testnats.StartUnansweredRelayOn(t, grant.URL, openSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake, WithEnvironment(testnats.SeedOnly(seed)))

	relay.Arm(0)
	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	_, err := opened.await(t, "the start whose lookup the grant refuses to end on the refusal: no wait of its lookup ends within the row")

	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("a start whose bucket lookup the server refused = %v, want ErrPublishDenied", err)
	}
	if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+openSubject(bucket)+`"`) {
		t.Fatalf("the refused lookup was reported as %q, which does not carry the server's violation of %s",
			err, openSubject(bucket))
	}
	// The lookup goes once on the shared connection, where the refusal can be another send's, and once
	// more as the one publish of a connection of its own, which gives the definite answer; no more.
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("lookups sent = %d, want 2: one on the shared connection and one for the definite answer", sends)
	}
}

// requireUncertainNotDenied fails t unless err, the outcome of a send that is not safe to send twice
// and whose refusal came on a connection that other sends share, is ErrPublishUncertain and not
// ErrPublishDenied.
func requireUncertainNotDenied(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
		t.Fatalf("%s = %v, want ErrPublishUncertain and not ErrPublishDenied", what, err)
	}
}

func grantedClient(t *testing.T, fake *clocktest.Fake, allow ...string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	return grantedClientWith(t, fake, nil, allow...)
}

func grantedClientWith(t *testing.T, fake *clocktest.Fake, options []ConnectOption, allow ...string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, append([]string{"_INBOX.>"}, allow...)...)
	client, err := Connect([]string{grant.URL}, answered(t, append([]ConnectOption{WithClock(fake), WithEnvironment(testnats.SeedOnly(seed))}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the granted client: %v", err)
	}
	t.Cleanup(client.Close)
	return client.Conn, fakeWaitJetStreamOn(t, client.Conn, fake)
}

func TestARaiseTheGrantRefusesEndsAtOnceNamingTheRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_raise"
	stream := "KV_" + bucket
	conn, js := grantedClient(t, clocktest.New(time.Now()), accountInfoSubject(), openSubject(bucket), createSubject(bucket))
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	raised := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Replicas: 3})
	})
	_, err := raised.await(t, "the raise the grant refuses to end on the refusal: no wait of it ends within the row")
	// A stream update is not sent twice, since a second copy could overwrite a newer configuration, so
	// the refusal on the shared connection stays uncertain.
	requireUncertainNotDenied(t, "a raise the grant refuses", err)
	for _, want := range []string{"raise " + stream + ": " + ReplicasEnvVar + "=3: ", `Permissions Violation for Publish to "$JS.API.STREAM.UPDATE.` + stream + `"`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refused raise = %v, want it to name %q", err, want)
		}
	}
}

func TestALeaderReadTheGrantRefusesEndsAtOnceNamingTheRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_leader"
	stream := "KV_" + bucket
	conn, js := grantedClient(t, clocktest.New(time.Now()), accountInfoSubject(), openSubject(bucket), createSubject(bucket), "$KV."+bucket+".>")
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	requireReadsEndOnTheirRefusal(t, stream, []refusedRead{
		{"GetFromLeader", func() error {
			_, err := kv.GetFromLeader(context.Background(), "key")
			return err
		}},
		{"LastRevisionFromLeader", func() error {
			_, err := kv.LastRevisionFromLeader(context.Background(), "key")
			return err
		}},
	})
}

func TestAStreamMessageReadTheGrantRefusesEndsAtOnceNamingTheRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_message_reads"
	stream := "KV_" + bucket
	conn, js := grantedClientWith(t, clocktest.New(time.Now()), []ConnectOption{WithStreamMessageReads(), WithRequestWait(time.Hour)},
		accountInfoSubject(), openSubject(bucket), createSubject(bucket), "$KV."+bucket+".>")
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	if !kv.readsFromLeader() {
		t.Fatal("a handle of a client with stream message reads reads with direct gets")
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("store the key: %v", err)
	}
	requireReadsEndOnTheirRefusal(t, stream, []refusedRead{
		{"Get", func() error {
			_, err := kv.Get("key")
			return err
		}},
		{"GetRevision", func() error {
			_, err := kv.GetRevision("key", 1)
			return err
		}},
		{"Create", func() error {
			_, err := kv.Create("key", []byte("again"))
			return err
		}},
		{"GetLatestMarker", func() error {
			_, err := kv.newestMarker("key")
			return err
		}},
	})
}

type refusedRead struct {
	name string
	read func() error
}

func requireReadsEndOnTheirRefusal(t *testing.T, stream string, reads []refusedRead) {
	t.Helper()
	for _, row := range reads {
		t.Run(row.name, func(t *testing.T) {
			read := runCall(func() (struct{}, error) { return struct{}{}, row.read() })
			_, err := read.await(t, "the "+row.name+" the grant refuses to end on the refusal: no wait of it ends within the row")
			if !errors.Is(err, ErrPublishDenied) {
				t.Fatalf("a %s the grant refuses = %v, want ErrPublishDenied", row.name, err)
			}
			if want := `Permissions Violation for Publish to "$JS.API.STREAM.MSG.GET.` + stream + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused %s = %v, want it to name %q", row.name, err, want)
			}
		})
	}
}

func TestACreateTheGrantRefusesEndsAtOnceNamingTheRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_create"
	conn, js := grantedClient(t, clocktest.New(time.Now()), accountInfoSubject(), openSubject(bucket))
	created := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	_, err := created.await(t, "the create the grant refuses to end on the refusal: no wait of it ends within the row")
	// A stream create is not sent twice, so the refusal on the shared connection stays uncertain.
	requireUncertainNotDenied(t, "a create the grant refuses", err)
	if want := `Permissions Violation for Publish to "` + createSubject(bucket) + `"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refused create = %v, want it to name %q", err, want)
	}
}

func TestAConsumerCreateAndDeleteTheGrantRefusesEndAtOnceNamingTheRefusal(t *testing.T) {
	t.Parallel()
	const stream, consumer = "ENVOY_DENIED_CONSUMERS", "denied"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>", jsAPI("CONSUMER.INFO", stream, consumer))
	client, err := Connect([]string{grant.URL}, answered(t, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect the granted client: %v", err)
	}
	t.Cleanup(client.Close)
	fake := clocktest.New(time.Now())
	for _, row := range []struct {
		name, subject string
		call          func(wait nats.JSOpt) error
	}{
		{"create", jsAPI("CONSUMER.CREATE", stream, consumer), func(wait nats.JSOpt) error {
			_, err := client.JS().AddConsumer(stream, &nats.ConsumerConfig{Durable: consumer, AckPolicy: nats.AckExplicitPolicy}, wait)
			return err
		}},
		{"delete", jsAPI("CONSUMER.DELETE", stream, consumer), func(wait nats.JSOpt) error { return client.JS().DeleteConsumer(stream, consumer, wait) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			wait, release := fakeWait(t.Context(), fake)
			defer release()
			called := runCall(func() (struct{}, error) { return struct{}{}, row.call(wait) })
			_, err := called.await(t, "the "+row.name+" the grant refuses to end on the refusal: its wait runs on a clock the row never moves")
			// Neither is sent twice: nats.go's AddConsumer reads the consumer before it creates it, two
			// publishes, and a delete is not safe to send twice. So the refusal stays uncertain.
			requireUncertainNotDenied(t, "a "+row.name+" the grant refuses", err)
			if want := `Permissions Violation for Publish to "` + row.subject + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused %s = %v, want it to name %q", row.name, err, want)
			}
		})
	}
}

const refusedWait = 500 * time.Millisecond

// refusedInTime runs call, whose own request to subject the grant refuses, until it ends on that
// refusal rather than at its own wait. It wants want: ErrPublishDenied where the bus sends the request
// again as the one publish of a connection of its own (definiteCall), which the relay counts as a second
// send, and ErrPublishUncertain, after the one send, where the request is not safe to send twice.
func refusedInTime(t *testing.T, relay *testnats.UnansweredRelay, what, subject string, want error, call func() error) error {
	t.Helper()
	sends := 1
	if want == ErrPublishDenied {
		sends = 2
	}
	return testwait.Until(t, "the "+what+" the grant refuses to end naming the refusal of "+subject, func() (error, bool) {
		relay.Arm(0)
		before := relay.Sent()
		called := runCall(func() (struct{}, error) { return struct{}{}, call() })
		_, err := called.await(t, "the "+what+" the grant refuses to end, at its own wait")
		switch {
		case errors.Is(err, want) && (want != ErrPublishUncertain || !errors.Is(err, ErrPublishDenied)):
		case unanswered(err) && !errors.Is(err, ErrPublishUncertain):
			return err, false
		default:
			t.Fatalf("the %s, whose own request %s the grant refuses, = %v, want %v", what, subject, err, want)
		}
		if sent := relay.Sent() - before; sent != sends {
			t.Fatalf("sends of %s = %d, want %d: the refused %s is sent once, and once more on a connection of its own where it is safe to send twice", subject, sent, sends, what)
		}
		return err, true
	})
}

func shortWaitKeyValue(t *testing.T, conn *nats.Conn, bucket string) KeyValue {
	t.Helper()
	js, err := conn.JetStream(nats.MaxWait(refusedWait))
	if err != nil {
		t.Fatalf("open the JetStream context of the short wait: %v", err)
	}
	return testwait.Until(t, "the open of "+bucket+"'s handle on the short wait to be answered", func() (KeyValue, bool) {
		kv, err := OpenKeyValue(t.Context(), conn, js, bucket)
		if unanswered(err) {
			return kv, false
		}
		if err != nil {
			t.Fatalf("open the handle on bucket %s: %v", bucket, err)
		}
		return kv, true
	})
}

func TestAKeyReadWriteAndWatchTheGrantRefusesNameTheRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_write"
	stream := "KV_" + bucket
	config := &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>", accountInfoSubject(), openSubject(bucket), createSubject(bucket))
	user := WithEnvironment(testnats.SeedOnly(seed))
	creatorClock := clocktest.New(time.Now())
	creator, err := Connect([]string{grant.URL}, answered(t, WithClock(creatorClock), user)...)
	if err != nil {
		t.Fatalf("connect the client that creates the bucket: %v", err)
	}
	t.Cleanup(creator.Close)
	if _, err := EnsureKeyValue(t.Context(), creator.Conn, fakeWaitJetStreamOn(t, creator.Conn, creatorClock), config); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	for _, row := range []struct {
		name    string
		refused string
		short   bool
		want    error
		call    func(ctx context.Context, kv KeyValue) error
	}{
		{"watch", jsAPI("CONSUMER.CREATE", stream), false, ErrPublishUncertain, func(ctx context.Context, kv KeyValue) error {
			watcher, err := kv.WatchKeys(ctx, "key")
			if err == nil {
				_ = watcher.Stop()
			}
			return err
		}},
		{"put", "$KV." + bucket + ".key", true, ErrPublishUncertain, func(_ context.Context, kv KeyValue) error {
			_, err := kv.Put("key", []byte("value"))
			return err
		}},
		{"get", jsAPI("DIRECT.GET", stream, "$KV."+bucket+".key"), true, ErrPublishDenied, func(_ context.Context, kv KeyValue) error {
			_, err := kv.Get("key")
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			relay := testnats.StartUnansweredRelayOn(t, grant.URL, row.refused)
			client := relayedClient(t, relay, WithClock(fake), user)
			ctx := testwait.Context(t)

			var err error
			if row.short {
				short := shortWaitKeyValue(t, client.Conn, bucket)
				err = refusedInTime(t, relay, row.name, row.refused, row.want, func() error { return row.call(ctx, short) })
			} else {
				kv, openErr := EnsureKeyValue(t.Context(), client.Conn, fakeWaitJetStreamOn(t, client.Conn, fake), config)
				if openErr != nil {
					t.Fatalf("open the bucket on the row's client: %v", openErr)
				}
				relay.Arm(0)
				called := runCall(func() (struct{}, error) { return struct{}{}, row.call(ctx, kv) })
				_, err = called.await(t, "the "+row.name+" the grant refuses to end")
				if !errors.Is(err, row.want) || row.want == ErrPublishUncertain && errors.Is(err, ErrPublishDenied) {
					t.Fatalf("a %s the grant refuses = %v, want %v", row.name, err, row.want)
				}
			}
			if want := `Permissions Violation for Publish to "` + row.refused; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused %s = %v, want it to name %q", row.name, err, want)
			}
		})
	}
}

type refusingGetLegacy struct {
	nats.KeyValue
	conn    *nats.Conn
	owner   *Client
	subject string
}

func (l refusingGetLegacy) Get(key string) (nats.KeyValueEntry, error) {
	if err := l.conn.Publish(l.subject, nil); err != nil {
		return nil, err
	}
	if err := l.conn.Flush(); err != nil {
		return nil, err
	}
	if refused, ok := publishRefusalOf(l.conn.LastError()); !ok || refused != l.subject {
		return nil, fmt.Errorf("the connection's last error after the flush is %v, want the refusal of %s", l.conn.LastError(), l.subject)
	}
	return nil, nats.ErrTimeout
}

func TestARefusalOfASubjectAReadDoesNotSendAnswersItNothing(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_cross"
	stream := "KV_" + bucket
	bare := jsAPI("DIRECT.GET", stream)
	conn, js := grantedClient(t, clocktest.New(time.Now()), accountInfoSubject(), openSubject(bucket), createSubject(bucket),
		"$KV."+bucket+".>", bare+".>", jsAPI("STREAM.MSG.GET", stream))
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	owner := clientOwning(conn)
	if owner == nil {
		t.Fatal("no client owns the connection, so nothing records the server's refusals")
	}
	refusing := NewKeyValue(refusingGetLegacy{KeyValue: kv.Legacy(), conn: conn, owner: owner, subject: bare}, kv.WatchHandle(), kv.Streams())
	_, err = refusing.Get("key")
	if errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) || !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("a Get that drew no answer beside a refusal of %s, which a Get never sends = %v, want its own nats.ErrTimeout", bare, err)
	}
}

func TestAStreamEnsureTheGrantRefusesEndsAtOnceNamingTheRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		allow   []string
		refused string
	}{
		{"read", []string{jsAPI("INFO"), jsAPI("STREAM.CREATE", Stream)}, jsAPI("STREAM.INFO", Stream)},
		{"create", []string{jsAPI("INFO"), jsAPI("STREAM.INFO", Stream)}, jsAPI("STREAM.CREATE", Stream)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			grant := testnats.StartNkeyGranted(t, public, append([]string{"_INBOX.>"}, row.allow...)...)
			options := answered(t, WithEnvironment(testnats.SeedOnly(seed)), WithClock(clocktest.New(time.Now())))
			started := runCall(func() (*Client, error) { return ConnectOwningStream([]string{grant.URL}, options...) })
			client, err := started.await(t, "the start whose stream ensure the grant refuses to end on the refusal: no wait of it ends within the row")
			if err == nil {
				client.Close()
				t.Fatal("a client whose grant refuses the stream's ensure started")
			}
			// A refused read gets its definite answer on a connection of its own; a stream create is not
			// sent twice, so its refusal stays uncertain.
			if row.name == "create" {
				requireUncertainNotDenied(t, "the refused ensure", err)
			} else if !errors.Is(err, ErrPublishDenied) {
				t.Fatalf("the refused ensure = %v, want ErrPublishDenied", err)
			}
			if want := `Permissions Violation for Publish to "` + row.refused + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("the refused ensure = %v, want it to name %q", err, want)
			}
		})
	}
}

func TestADeniedBucketOpenNamesTheRefusedSubject(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_open"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, accountInfoSubject(), "_INBOX.>")
	client, err := Connect([]string{grant.URL}, WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect the client whose connection opens the bucket: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}

	_, err = OpenKeyValue(context.Background(), client.Conn, js, bucket)

	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("an open whose bucket lookup the server refused = %v, want ErrPublishDenied", err)
	}
	if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+openSubject(bucket)+`"`) {
		t.Fatalf("the refused open was reported as %q, which does not carry the server's violation of %s",
			err, openSubject(bucket))
	}
}

// A list of the bucket's keys (StoredKeys) that the connection's grant refuses ends with the
// server's refusal, an error naming ErrPublishDenied and the refused subject: each page is a
// confirmed request (subjectsPageAt), which reads the refusal the server reports on the connection
// as it arrives, where a plain request would wait out its context for an answer the server never
// sends. The list's context ends a day on, far past the test's own wait (testwait), so the list
// ends within that wait only on the refusal. The bucket is opened on a client whose grant covers
// the open; once it is open, the grant drops the STREAM.INFO of the bucket's stream, which the
// list's first page asks.
func TestAKeyListTheGrantRefusesEndsNamingTheRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_key_list"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>", accountInfoSubject(), openSubject(bucket), createSubject(bucket))
	client, err := Connect([]string{grant.URL}, WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect the granted client: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	grant.Grant(t, "_INBOX.>", accountInfoSubject())
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	t.Cleanup(cancel)

	listed := runCall(func() ([]string, error) { return kv.StoredKeys(ctx, ">", 0) })
	_, err = listed.await(t, "the key list the grant refuses to end")

	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("a key list the grant refuses = %v, want ErrPublishDenied", err)
	}
	if want := `Permissions Violation for Publish to "` + openSubject(bucket) + `"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refused key list = %v, want it to name %q", err, want)
	}
}

func TestARefusalOfAnotherSubjectDoesNotAnswerAnUnansweredLookup(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_denied_other_subject"
	deleteSubject := "$JS.API.STREAM.DELETE.KV_" + bucket
	lookup := "KV_" + bucket + " STREAM.INFO"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, openSubject(bucket), createSubject(bucket),
		accountInfoSubject(), "$JS.API.STREAM.UPDATE.KV_"+bucket, "_INBOX.>")
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, grant.URL, openSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake, WithEnvironment(testnats.SeedOnly(seed)), WithStartHangGuard(startHangGuard))
	owner := clientOwning(conn)
	if owner == nil {
		t.Fatal("no client owns the connection the start looks the bucket up on, so nothing records the server's refusals")
	}

	relay.Arm(1 << 30)
	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(context.Background(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	_, denial := refusalOfAnotherSubject(t, relay, owner, conn, deleteSubject, opened.ended)
	lookupsUntilTheGuard(t, fake, relay, start, opened)
	_, err := opened.await(t, "the start to end at its hang guard")

	if errors.Is(err, ErrPublishDenied) {
		t.Fatalf("a start whose lookup nothing answered ended after %d sends with %v, want no ErrPublishDenied: the refusal beside it, of %s, is of a subject the lookup never published to",
			relay.Sent(), err, deleteSubject)
	}
	if denial == nil {
		t.Fatalf("the connection recorded no refusal of %s while the lookup was in flight, so the start met none and this row holds nothing",
			deleteSubject)
	}
	if err == nil || !strings.Contains(err.Error(), lookup) || !errors.Is(err, errHangGuard) {
		t.Fatalf("a start whose lookup nothing answered = %v, want %q and the start's hang guard: a send another subject's refusal does not answer ends on the wait it held",
			err, lookup)
	}
	if sends := relay.Sent(); sends < 2 {
		t.Fatalf("lookups sent = %d, want at least 2: a send a refusal of another subject does not answer is sent again", sends)
	}
	if strings.Contains(err.Error(), deleteSubject) {
		t.Fatalf("the start's error %q carries %s, a subject no step of it publishes to", err, deleteSubject)
	}
}

func refusalOfAnotherSubject(t *testing.T, relay *testnats.UnansweredRelay, owner *Client, conn *nats.Conn, subject string, ended func() bool) (time.Time, error) {
	t.Helper()
	if !untilOrEnded(t, "the step's first send of "+relay.Subject(), ended, func() bool { return relay.Sent() >= 1 }) {
		return time.Time{}, nil
	}
	sentAt := time.Now()
	for range 2 {
		if err := conn.Publish(subject, nil); err != nil {
			t.Fatalf("publish to %s, which the connection's grant does not cover: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publishes the server refuses: %v", err)
	}
	last := conn.LastError()
	if refused, ok := publishRefusalOf(last); !ok || refused != subject || ended() {
		return sentAt, nil
	}
	return sentAt, last
}
