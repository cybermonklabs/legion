package bus

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// storedSubject is the subject every Store row stores on: an agent notification, which
// ENVOY_NOTIFICATIONS captures.
const storedSubject = "notifications.agent.ses_store"

// deadLetter is an envelope on storedSubject under the event id eventID with the dedupe label
// dedupeKey, which names no upstream event (contracts.DedupeKeyNamesTheUpstreamEvent), as the
// catch-up service's dead letters carry.
func deadLetter(eventID, dedupeKey string) contracts.Envelope {
	return contracts.Envelope{
		EventID: eventID, Source: "catchup", SourceEventID: "source-" + eventID, Topic: storedSubject,
		DedupeKey: dedupeKey, IssuedAt: contracts.NowMillis(), PayloadSummary: "a dead letter", TraceID: "trace-" + eventID,
	}
}

// storeRig is a client (serverClient) whose connection reaches its server through a proxy that
// records the subject of every publish the client sends, so a row reads what reached the server.
type storeRig struct {
	client *Client
	proxy  *testnats.Proxy
}

// newStoreRig connects a client to the server at uri through a recording proxy, with options.
// The stream the row stores on is created before it, so the client reads its subjects at connect.
func newStoreRig(t *testing.T, uri string, options ...ConnectOption) storeRig {
	t.Helper()
	proxy := testnats.StartProxy(t, uri, testnats.ProxyRecordSubjects())
	return storeRig{client: serverClient(t, proxy.URL(), options...), proxy: proxy}
}

// sent is how many publishes on storedSubject reached the server since the last call: the client
// flushes first, so the proxy has read every publish the client sent before the flush.
func (r storeRig) sent(t *testing.T) int {
	t.Helper()
	if err := r.client.Flush(testwait.Context(t)); err != nil {
		t.Fatalf("flush the client: %v", err)
	}
	return len(slices.DeleteFunc(r.proxy.TakeSubjects(t), func(subject string) bool { return subject != storedSubject }))
}

// createNotifications creates ENVOY_NOTIFICATIONS as config, in memory, through js.
func createNotifications(t *testing.T, js nats.JetStreamContext, config nats.StreamConfig) {
	t.Helper()
	config.Storage = nats.MemoryStorage
	if _, err := js.AddStream(&config); err != nil {
		t.Fatalf("create %s: %v", Stream, err)
	}
}

// storedCopies is how many messages the notification stream holds on storedSubject, read through
// js.
func storedCopies(t *testing.T, js nats.JetStreamContext) uint64 {
	t.Helper()
	info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: storedSubject})
	if err != nil {
		t.Fatalf("read %s: %v", Stream, err)
	}
	return info.State.Subjects[storedSubject]
}

// notificationsOn is a JetStream context of a connection of the test's own to uri, on which a row
// creates and reads the notification stream.
func notificationsOn(t *testing.T, uri string) nats.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

// A Store with an empty publication id is ErrNoPublicationID, an ErrRefused, and sends nothing:
// the server receives no publish on the subject, and the stream holds the one message a Store under
// an id stored before it.
func TestAStoreWithAnEmptyPublicationIDStoresNothing(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	js := notificationsOn(t, uri)
	createNotifications(t, js, *streamCfg)
	rig := newStoreRig(t, uri)
	ctx := testwait.Context(t)
	if _, err := rig.client.Store(ctx, storedSubject, "evt-stored", deadLetter("evt-stored", "catchup.deadletter.ses_store")); err != nil {
		t.Fatalf("the Store under an id: %v", err)
	}
	rig.sent(t)

	_, err := rig.client.Store(ctx, storedSubject, "", deadLetter("evt-empty", "catchup.deadletter.ses_store"))
	if !errors.Is(err, ErrNoPublicationID) || !errors.Is(err, ErrRefused) {
		t.Fatalf("the Store with an empty id = %v, want ErrNoPublicationID, an ErrRefused", err)
	}
	if sent := rig.sent(t); sent != 0 {
		t.Errorf("the Store with an empty id sent %d publishes on %s, want none", sent, storedSubject)
	}
	if held := storedCopies(t, js); held != 1 {
		t.Errorf("the stream holds %d messages on %s after the Store with an empty id, want the 1 stored before it", held, storedSubject)
	}
}

// A Store that names no publication id does not compile: the fixture's call of Store without one
// is refused by the compiler, which names the missing argument, while its copy that passes an id
// builds. It runs the go command, which Bazel's bus_test does not have on its PATH.
func TestAStoreWithoutAPublicationIDDoesNotCompile(t *testing.T) {
	t.Parallel()
	goCommand, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("no go command on the PATH (%v): the compile row runs under go test, as the builds Job's legion-remote-test.sh --go runs it", err)
	}
	build := func(dir string) (string, error) {
		cmd := exec.Command(goCommand, "build", "-o", "/dev/null", ".")
		cmd.Dir = testcheckout.In(t, dir)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := build("testdata/storewithoutid")
	if err == nil {
		t.Fatalf("the call of Store with no publication id built, want a compile error:\n%s", out)
	}
	if !strings.Contains(out, "not enough arguments in call to client.Store") || !strings.Contains(out, "bus.PublicationID") {
		t.Fatalf("the build of the call of Store with no publication id failed with\n%s\nwant the compiler's refusal naming the missing bus.PublicationID", out)
	}
	if out, err := build("testdata/storewithoutid/withid"); err != nil {
		t.Fatalf("the same call passing a publication id failed to build: %v\n%s", err, out)
	}
}

// A Store whose acknowledgement is lost is ErrUnacknowledged, and the same envelope stored again
// under the same id once the answers flow is answered Duplicate, naming the first copy: two sends
// reached the server, and the stream holds one copy.
func TestARetriedStoreOfOneIDKeepsOneCopy(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	js := notificationsOn(t, uri)
	createNotifications(t, js, *streamCfg)
	rig := newStoreRig(t, uri)
	letter := deadLetter("evt-retried", "catchup.deadletter.ses_store")

	thaw := server.FreezeReplies(t)
	// The send is expected to go unanswered, so its own short bound ends it.
	attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
	_, err := rig.client.Store(attempt, storedSubject, PublicationID(letter.EventID), letter)
	cancel()
	if !errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the Store whose acknowledgement was lost = %v, want ErrUnacknowledged", err)
	}
	testwait.Until(t, "the stream to hold the Store whose acknowledgement was lost", func() (uint64, bool) {
		held := server.StoredOn(t, testnats.Context(t), Stream, storedSubject)
		return held, held == 1
	})
	thaw()

	again, err := rig.client.Store(testwait.Context(t), storedSubject, PublicationID(letter.EventID), letter)
	if err != nil {
		t.Fatalf("the Store of the same envelope under the same id: %v", err)
	}
	if !again.Duplicate || again.Sequence != 1 {
		t.Errorf("the Store of the same envelope under the same id = %+v, want a duplicate naming the copy at 1", again)
	}
	if sent := rig.sent(t); sent != 2 {
		t.Errorf("%d publishes on %s reached the server, want the two Stores", sent, storedSubject)
	}
	if held := storedCopies(t, js); held != 1 {
		t.Errorf("the stream holds %d copies of the envelope, want 1", held)
	}
}

// Two envelopes that share a dedupe label naming no upstream event, each stored under its own
// EventID, are two messages: the label is no publication id.
func TestStoresOfTwoEventIDsUnderOneDedupeKeyKeepTwoCopies(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	js := notificationsOn(t, uri)
	createNotifications(t, js, *streamCfg)
	rig := newStoreRig(t, uri)
	ctx := testwait.Context(t)
	var sequences []uint64
	for _, letter := range []contracts.Envelope{deadLetter("evt-first", "catchup.deadletter.ses_store"), deadLetter("evt-second", "catchup.deadletter.ses_store")} {
		if contracts.DedupeKeyNamesTheUpstreamEvent(letter) {
			t.Fatalf("the dedupe label %q names an upstream event, want one that does not", letter.DedupeKey)
		}
		ack, err := rig.client.Store(ctx, storedSubject, PublicationID(letter.EventID), letter)
		if err != nil {
			t.Fatalf("the Store of %s: %v", letter.EventID, err)
		}
		if ack.Duplicate {
			t.Errorf("the Store of %s = %+v, want a new copy, not a duplicate of the first", letter.EventID, ack)
		}
		sequences = append(sequences, ack.Sequence)
	}
	if sequences[0] == sequences[1] {
		t.Errorf("both Stores answered the sequence %d, want two", sequences[0])
	}
	if held := storedCopies(t, js); held != 2 {
		t.Errorf("the stream holds %d messages on %s, want the 2 envelopes", held, storedSubject)
	}
}

// Store keeps every answer of the stored publish it is (PublishStoredAs's), each row with what
// reached the server: the publishes on the subject the server received and the copies the stream
// holds.
func TestAStoreKeepsEachRefusalOfPublishStoredAs(t *testing.T) {
	t.Parallel()
	const label = "catchup.deadletter.ses_store"
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a subject NATS does not accept sends nothing", func(t *testing.T) {
			uri := testnats.URL(t)
			js := notificationsOn(t, uri)
			createNotifications(t, js, *streamCfg)
			rig := newStoreRig(t, uri)
			for _, subject := range []string{"notifications.agent..ses_store", "notifications.agent." + strings.Repeat("s", maxSubjectBytes)} {
				_, err := rig.client.Store(testwait.Context(t), subject, "evt-bad-subject", deadLetter("evt-bad-subject", label))
				if !errors.Is(err, ErrRefused) || !(errors.Is(err, ErrInvalidSubject) || errors.Is(err, ErrTooLarge)) {
					t.Errorf("the Store on a subject of %d bytes NATS does not accept = %v, want ErrInvalidSubject or ErrTooLarge, an ErrRefused", len(subject), err)
				}
			}
			if err := rig.client.Flush(testwait.Context(t)); err != nil {
				t.Fatalf("flush the client: %v", err)
			}
			for _, subject := range rig.proxy.TakeSubjects(t) {
				if strings.HasPrefix(subject, "notifications.") {
					t.Errorf("the refused Stores sent a publish on %.80s", subject)
				}
			}
		}},
		{"a subject the deployed stream does not capture is ErrSubjectNotDeployed and sends nothing", func(t *testing.T) {
			uri := testnats.URL(t)
			js := notificationsOn(t, uri)
			narrowed := *streamCfg
			narrowed.Subjects = narrowedAsTheQuiesce(streamCfg.Subjects)
			createNotifications(t, js, narrowed)
			rig := newStoreRig(t, uri)
			_, err := rig.client.Store(testwait.Context(t), storedSubject, "evt-not-deployed", deadLetter("evt-not-deployed", label))
			if !errors.Is(err, ErrSubjectNotDeployed) || errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrStreamRefused) {
				t.Errorf("the Store on a subject the deployed stream does not capture = %v, want ErrSubjectNotDeployed alone", err)
			}
			if sent := rig.sent(t); sent != 0 {
				t.Errorf("the Store sent %d publishes on %s, want none", sent, storedSubject)
			}
		}},
		{"a new copy is one request under the given id, answered with the stream and its sequence", func(t *testing.T) {
			uri := testnats.URL(t)
			js := notificationsOn(t, uri)
			createNotifications(t, js, *streamCfg)
			rig := newStoreRig(t, uri)
			ack, err := rig.client.Store(testwait.Context(t), storedSubject, "evt-new", deadLetter("evt-new", label))
			if err != nil || ack.Stream != Stream || ack.Sequence == 0 || ack.Duplicate || ack.Resent {
				t.Fatalf("the Store = %+v, %v; want a new copy on %s", ack, err, Stream)
			}
			if sent := rig.sent(t); sent != 1 {
				t.Errorf("the Store sent %d publishes on %s, want one request", sent, storedSubject)
			}
			stored, err := rig.client.MessageAt(testwait.Context(t), Stream, ack.Sequence)
			if err != nil {
				t.Fatalf("read the copy at %d: %v", ack.Sequence, err)
			}
			if ids := stored.Header[nats.MsgIdHdr]; !slices.Equal(ids, []string{"evt-new"}) {
				t.Errorf("the copy carries the Nats-Msg-Id %q, want the id the caller gave, evt-new, and none the bus drew", ids)
			}
		}},
		{"an id the stream holds is answered Duplicate, naming the first copy, and stores nothing", func(t *testing.T) {
			uri := testnats.URL(t)
			js := notificationsOn(t, uri)
			createNotifications(t, js, *streamCfg)
			rig := newStoreRig(t, uri)
			first, err := rig.client.Store(testwait.Context(t), storedSubject, "evt-twice", deadLetter("evt-twice", label))
			if err != nil {
				t.Fatalf("the first Store: %v", err)
			}
			again, err := rig.client.Store(testwait.Context(t), storedSubject, "evt-twice", deadLetter("evt-twice", label))
			if err != nil || !again.Duplicate || again.Sequence != first.Sequence {
				t.Errorf("the second Store under the id = %+v, %v; want a duplicate naming %d", again, err, first.Sequence)
			}
			if sent, held := rig.sent(t), storedCopies(t, js); sent != 2 || held != 1 {
				t.Errorf("%d publishes reached the server and the stream holds %d copies, want 2 and 1", sent, held)
			}
		}},
		{"an acknowledgement that does not come is ErrUnacknowledged, apart from a refusal, and the stream may hold the copy", func(t *testing.T) {
			server, uri := testnats.Start(t)
			js := notificationsOn(t, uri)
			createNotifications(t, js, *streamCfg)
			rig := newStoreRig(t, uri)
			thaw := server.FreezeReplies(t)
			// The send is expected to go unanswered, so its own short bound ends it.
			attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
			_, err := rig.client.Store(attempt, storedSubject, "evt-unanswered", deadLetter("evt-unanswered", label))
			cancel()
			if !errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrRefused) || errors.Is(err, ErrStreamRefused) {
				t.Errorf("the Store whose answer never came = %v, want ErrUnacknowledged and no refusal", err)
			}
			testwait.Until(t, "the stream to hold the Store whose answer never came", func() (uint64, bool) {
				held := server.StoredOn(t, testnats.Context(t), Stream, storedSubject)
				return held, held == 1
			})
			thaw()
			if sent := rig.sent(t); sent != 1 {
				t.Errorf("the Store sent %d publishes on %s, want one", sent, storedSubject)
			}
		}},
		{"a stream at its byte limit is ErrStreamFull and stores nothing", func(t *testing.T) {
			uri := testnats.URL(t)
			js := notificationsOn(t, uri)
			full := *streamCfg
			full.MaxBytes = 600
			createNotifications(t, js, full)
			rig := newStoreRig(t, uri)
			if _, err := rig.client.Store(testwait.Context(t), storedSubject, "evt-fits", deadLetter("evt-fits", label)); err != nil {
				t.Fatalf("the Store that fits: %v", err)
			}
			_, err := rig.client.Store(testwait.Context(t), storedSubject, "evt-past", deadLetter("evt-past", label))
			if !errors.Is(err, ErrStreamFull) || errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrStreamRefused) || errors.Is(err, ErrRefused) {
				t.Errorf("the Store past the stream's byte limit = %v, want ErrStreamFull alone", err)
			}
			if sent, held := rig.sent(t), storedCopies(t, js); sent != 2 || held != 1 {
				t.Errorf("%d publishes reached the server and the stream holds %d messages, want 2 and the 1 that fitted", sent, held)
			}
		}},
		{"an id a clustered stream still has in process is ErrDuplicateInProcess", func(t *testing.T) {
			cluster := testnats.StartCluster(t, 3)
			replicated := *streamCfg
			replicated.Replicas = 3
			cluster.CreateStream(t, replicated)
			cluster.MoveStreamLeader(t, Stream, 0)
			rig := newStoreRig(t, cluster.Servers[0].URL())
			letter := deadLetter("evt-in-process", label)
			thaw := cluster.FreezeRoutes(t)
			// The leader takes the first send and cannot replicate it, so its own short bound ends it.
			attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
			_, first := rig.client.Store(attempt, storedSubject, PublicationID(letter.EventID), letter)
			cancel()
			_, second := rig.client.Store(testwait.Context(t), storedSubject, PublicationID(letter.EventID), letter)
			thaw()
			if !errors.Is(first, ErrUnacknowledged) {
				t.Errorf("the Store the leader could not replicate = %v, want ErrUnacknowledged", first)
			}
			if !errors.Is(second, ErrDuplicateInProcess) || errors.Is(second, ErrRefused) || errors.Is(second, ErrStreamRefused) {
				t.Errorf("the Store under the same id while the first is in process = %v, want ErrDuplicateInProcess", second)
			}
			if sent := rig.sent(t); sent != 2 {
				t.Errorf("%d publishes on %s reached the leader, want the two Stores", sent, storedSubject)
			}
			cluster.AwaitReplicated(t, Stream)
			if held := storedCopies(t, cluster.JetStream(t)); held != 1 {
				t.Errorf("the stream holds %d copies once the routes thaw, want 1", held)
			}
		}},
		{"a publish the connection's grant refuses is ErrPublishDenied and stores nothing", func(t *testing.T) {
			seed, public := testnats.User(t)
			grant := testnats.StartNkeyGranted(t, public, "$JS.API.>", "_INBOX.>")
			admin, err := testnats.ConnectSeed(t, grant.URL, seed)
			if err != nil {
				t.Fatalf("connect as the granted user: %v", err)
			}
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			createNotifications(t, js, *streamCfg)
			rig := newStoreRig(t, grant.URL, WithEnvironment(testnats.SeedOnly(seed)))
			_, err = rig.client.Store(testwait.Context(t), storedSubject, "evt-denied", deadLetter("evt-denied", label))
			if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrUnacknowledged) {
				t.Errorf("the Store the grant refuses = %v, want ErrPublishDenied and no ErrUnacknowledged", err)
			}
			if sent, held := rig.sent(t), storedCopies(t, js); sent != 1 || held != 0 {
				t.Errorf("%d publishes reached the server and the stream holds %d messages, want the 1 the server refused and none", sent, held)
			}
		}},
		{"a send no stream takes while the stream captures the subject is sent again and stored", func(t *testing.T) {
			client, counted := offSubjectClient(t)
			counted.after = func(n int, err error) {
				if n == 1 && errors.Is(err, nats.ErrNoStreamResponse) {
					counted.off.Store(false)
				}
			}
			ack, err := client.Store(rowWait(t), offSubjectEnvelope.Topic, "evt-off-subject", offSubjectEnvelope)
			if err != nil || ack.Sequence == 0 || ack.Duplicate {
				t.Fatalf("the Store no stream took at first = %+v, %v; want a new copy", ack, err)
			}
			if sent := counted.messages(); !slices.Equal(sent, []uint64{1, 1}) {
				t.Errorf("messages the connection sent during each send = %v, want [1 1]: one request a send, sent again once", sent)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}
