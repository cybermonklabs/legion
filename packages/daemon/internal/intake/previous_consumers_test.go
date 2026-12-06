package intake

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A daemon's start deletes the consumers its earlier releases made for its project, and no other
// consumer, each by one delete request of its name, once it has opened its three
// (deletePreviousConsumers, previousConsumerNames):
//
//   - The stream holds ACME's earlier consumer legion-go-ACME-dispatch-server, ACME's Dispatch,
//     GitHub and wake consumers as a boot of this release opened them, and CAPTURE's earlier
//     consumer and its Dispatch consumer. An ACME daemon's start sends one delete, of
//     legion-go-ACME-dispatch-server, which JetStream answers with no error, and logs it at info:
//     that consumer is gone and the other five are still there. A second start, on a connection of
//     its own as a restarted daemon's is, sends the same delete, JetStream answers it 10014,
//     consumer not found, and the start succeeds, deletes nothing and logs neither line.
//   - For each of three projects the names the code lists as earlier generations share none with
//     the three it opens; and on a stream holding both, a start deletes every earlier name, by one
//     delete each, and keeps every current one.
//   - Under the grant the NATS auth service answers a daemon with (natsgrant.Daemon()), whose
//     publish allow list holds no consumer delete, the start still opens its three consumers, and
//     ends after the delete's own bound and within that bound and deleteBoundMargin: the server
//     refuses the delete and never answers it, the delete waits out its bound, the daemon's warn
//     line names the consumer, the delete's subject, the bound and the error, and the earlier
//     consumer stays on the stream.
//   - Under that grant, a start whose context is cancelled while the refused delete waits returns
//     at once and logs no warn line: the daemon stops, and the delete was cut by that, not by its
//     own bound.
//   - Under that grant, a start whose context's deadline falls while the refused delete waits
//     opens its three consumers, ends at that deadline, before the delete's own bound, and logs the
//     warn line: the delete was not answered in time, and the daemon starts.
func TestAStartDeletesTheConsumersOfItsEarlierReleasesAndNoOther(t *testing.T) {
	// Not parallel: its third and fifth rows bound the start on the wall clock (previousConsumerDeleteBound, deleteBoundMargin), which the load of tests beside it can cross.

	t.Run("a start deletes its project's earlier consumer and keeps every other", func(t *testing.T) {
		ctx := context.Background()
		pool := migratedPool(t)
		js, stream := testJetStream(t)
		logs := &lockedBuffer{}
		spec := consumerSpec(logs)
		spec.Project = "ACME"
		const earlier = "legion-go-ACME-dispatch-server"
		const earlierDelete = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-ACME-dispatch-server"
		kept := []string{"legion-go-ACME-dispatch", "legion-go-ACME-github", "legion-go-ACME-wake",
			"legion-go-CAPTURE-dispatch-server", "legion-go-CAPTURE-dispatch"}
		openCurrentConsumers(t, js, pool, spec)
		createConsumers(t, stream, earlier, "legion-go-CAPTURE-dispatch-server", "legion-go-CAPTURE-dispatch")
		requireConsumers(t, stream, append([]string{earlier}, kept...))
		watch := watchDeletes(t, js.Conn().ConnectedUrl())
		logs.Reset()

		if _, err := OpenConsumers(ctx, js, pool, spec); err != nil {
			t.Fatalf("the start: %v", err)
		}
		requireConsumers(t, stream, kept)
		if deletes := watch.read(t, js.Conn()); !slices.Equal(deletes, []watchedDelete{{subject: earlierDelete, answered: true}}) {
			t.Fatalf("the start's deletes = %+v, want one, on %s, answered with no error", deletes, earlierDelete)
		}
		requireLogLine(t, logs, "level=INFO", "an earlier release's durable consumer is deleted", "consumer="+earlier)
		if line := logLine(logs.String(), "level=WARN", "an earlier release's durable consumer"); line != "" {
			t.Fatalf("the start logged a delete that failed: %s", line)
		}

		logs.Reset()
		restarted := testnats.Connect(t, js.Conn().ConnectedUrl())
		restartedJS, err := jetstream.New(restarted)
		if err != nil {
			t.Fatalf("open JetStream on the restarted daemon's connection: %v", err)
		}
		if _, err := OpenConsumers(ctx, restartedJS, pool, spec); err != nil {
			t.Fatalf("the second start, with %s gone: %v", earlier, err)
		}
		requireConsumers(t, stream, kept)
		const consumerNotFound = 10014
		if deletes := watch.read(t, restarted); !slices.Equal(deletes, []watchedDelete{{subject: earlierDelete, answered: true, code: consumerNotFound}}) {
			t.Fatalf("the second start's deletes = %+v, want one, on %s, answered %d, consumer not found", deletes, earlierDelete, consumerNotFound)
		}
		if line := logLine(logs.String(), "an earlier release's durable consumer"); line != "" {
			t.Fatalf("the second start, whose delete found the consumer gone, logged: %s", line)
		}
	})

	t.Run("a generation change deletes the earlier generation's names and no current one", func(t *testing.T) {
		for _, project := range []string{"ACME", "CAPTURE", "LEGION"} {
			earlier := previousConsumerNames(project)
			if len(earlier) == 0 {
				t.Fatalf("previousConsumerNames(%q) lists no name", project)
			}
			current := []string{dispatchConsumerName(project), githubConsumerName(project), wakeConsumerName(project)}
			for _, name := range earlier {
				if slices.Contains(current, name) {
					t.Errorf("previousConsumerNames(%q) lists %s, which this release opens: every start would delete a current consumer", project, name)
				}
			}
		}

		ctx := context.Background()
		pool := migratedPool(t)
		js, stream := testJetStream(t)
		spec := consumerSpec(&lockedBuffer{})
		spec.Project = "ACME"
		earlier := previousConsumerNames(spec.Project)
		current := []string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project), wakeConsumerName(spec.Project)}
		openCurrentConsumers(t, js, pool, spec)
		createConsumers(t, stream, earlier...)
		requireConsumers(t, stream, slices.Concat(earlier, current))
		watch := watchDeletes(t, js.Conn().ConnectedUrl())

		if _, err := OpenConsumers(ctx, js, pool, spec); err != nil {
			t.Fatalf("the start: %v", err)
		}
		requireConsumers(t, stream, current)
		want := make([]watchedDelete, len(earlier))
		for i, name := range earlier {
			want[i] = watchedDelete{subject: consumerDeleteSubject(name), answered: true}
		}
		if deletes := watch.read(t, js.Conn()); !slices.Equal(deletes, want) {
			t.Fatalf("the start's deletes = %+v, want %+v: one of each earlier name, answered with no error, and none of a current name", deletes, want)
		}
	})

	t.Run("under a grant that holds no consumer delete the start goes on and logs the refused delete", func(t *testing.T) {
		ctx := context.Background()
		logs := &lockedBuffer{}
		spec := consumerSpec(logs)
		spec.Project = "ACME"
		earlier := previousConsumerNames(spec.Project)
		hub, stream, js := daemonGrantStream(t, spec, earlier)
		pool := migratedPool(t)

		// The boot attempt's bound (internal/daemon's bootTimeout), which OpenConsumers runs in.
		boot, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		started := time.Now()
		if _, err := OpenConsumers(boot, js, pool, spec); err != nil {
			t.Fatalf("the start under a grant without the delete: %v\n%s", err, logs)
		}
		took := time.Since(started)
		if want := time.Duration(len(earlier)) * previousConsumerDeleteBound; took < want || took >= want+deleteBoundMargin {
			t.Fatalf("the start took %s, want at least its refused deletes' bounds, %s, and less than %s more", took, want, deleteBoundMargin)
		}
		for _, name := range []string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project), wakeConsumerName(spec.Project)} {
			if _, err := stream.Consumer(ctx, name); err != nil {
				t.Fatalf("the start opened no %s: %v", name, err)
			}
		}
		for _, name := range earlier {
			subject := consumerDeleteSubject(name)
			requireLogLine(t, logs, "level=WARN", "an earlier release's durable consumer's delete was not answered in time", "consumer="+name,
				"subject="+subject, "bound="+previousConsumerDeleteBound.String(), "deadline exceeded")
			testwait.Eventually(t, "the daemon's line naming the refused delete", func() bool {
				return logLine(logs.String(), "NATS refused the daemon a permission", subject) != ""
			})
			testwait.Eventually(t, "the hub's line naming the refused delete", func() bool {
				return logLine(hub.ServerLog(), "Publish Violation", subject) != ""
			})
			if _, err := stream.Consumer(ctx, name); err != nil {
				t.Fatalf("%s, whose delete the hub refused, is gone: %v", name, err)
			}
		}
	})

	t.Run("a start whose context is cancelled while the refused delete waits logs no warn line", func(t *testing.T) {
		logs := &lockedBuffer{}
		spec := consumerSpec(logs)
		spec.Project = "ACME"
		earlier := previousConsumerNames(spec.Project)
		_, _, js := daemonGrantStream(t, spec, earlier)
		pool := migratedPool(t)

		boot, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := OpenConsumers(boot, js, pool, spec)
			done <- err
		}()
		// A start that ends before NATS refuses its delete sent no delete that could wait, and
		// fails the row at once rather than holding the wait to the binary's deadline.
		subject := consumerDeleteSubject(earlier[0])
		var ended error
		endedFirst := false
		testwait.Eventually(t, "the daemon's line naming the refused delete, which then waits for its answer, or the start's end", func() bool {
			select {
			case ended = <-done:
				endedFirst = true
				return true
			default:
				return logLine(logs.String(), "NATS refused the daemon a permission", subject) != ""
			}
		})
		if endedFirst {
			t.Fatalf("the start ended (error: %v) before NATS refused its delete of %s: it sent no delete that waits", ended, earlier[0])
		}
		cancel()
		cut := time.Now()
		if err := testwait.Receive(t, "the start's end once its context ended", done); err != nil {
			t.Fatalf("the start whose context ended while the refused delete waited, after its three opens: %v", err)
		}
		if took := time.Since(cut); took >= previousConsumerDeleteBound {
			t.Fatalf("the start ended %s after its context did, want before the delete's own %s bound", took, previousConsumerDeleteBound)
		}
		if line := logLine(logs.String(), "level=WARN", "an earlier release's durable consumer"); line != "" {
			t.Fatalf("the start whose context ended while its delete waited logged: %s", line)
		}
	})

	t.Run("a start whose deadline falls while the refused delete waits logs the warn line and starts", func(t *testing.T) {
		logs := &lockedBuffer{}
		spec := consumerSpec(logs)
		spec.Project = "ACME"
		earlier := previousConsumerNames(spec.Project)
		hub, stream, js := daemonGrantStream(t, spec, earlier)
		pool := migratedPool(t)

		// The deadline falls once the three opens, a few hundred milliseconds at most, are done,
		// and before the delete's own bound would end.
		within := previousConsumerDeleteBound * 3 / 4
		boot, cancel := context.WithTimeout(context.Background(), within)
		defer cancel()
		started := time.Now()
		if _, err := OpenConsumers(boot, js, pool, spec); err != nil {
			t.Fatalf("the start whose deadline fell while the refused delete waited, after its three opens: %v\n%s", err, logs)
		}
		if took := time.Since(started); took < within || took >= previousConsumerDeleteBound {
			t.Fatalf("the start took %s, want its context's deadline, %s, and less than the delete's own %s bound", took, within, previousConsumerDeleteBound)
		}
		subject := consumerDeleteSubject(earlier[0])
		requireLogLine(t, logs, "level=WARN", "an earlier release's durable consumer's delete was not answered in time", "consumer="+earlier[0],
			"subject="+subject, "deadline exceeded")
		testwait.Eventually(t, "the hub's line naming the refused delete", func() bool {
			return logLine(hub.ServerLog(), "Publish Violation", subject) != ""
		})
		if _, err := stream.Consumer(context.Background(), earlier[0]); err != nil {
			t.Fatalf("%s, whose delete the hub refused, is gone: %v", earlier[0], err)
		}
	})
}

// deleteBoundMargin is how much longer than its refused deletes' bounds a start under a grant
// without the delete may take: the three opens, each a few requests to the NATS hub this test
// runs in its own process, and their stored-position reads, each a query to the test's Postgres,
// which runs outside it.
const deleteBoundMargin = 3 * time.Second

// daemonGrantStream starts a hub whose clients the real NATS auth service admits with the
// daemon's grant (natsgrant.Daemon(), which holds no consumer delete), creates the notification
// stream on it as its admin with a consumer of each of earlier, and connects a daemon through the
// auth service, its refusals logged to spec.Logger (natsauth.LogEvents). It returns the hub, the
// admin's stream and the daemon's JetStream.
func daemonGrantStream(t *testing.T, spec ConsumerSpec, earlier []string) (*testnatscallout.Hub, jetstream.Stream, jetstream.JetStream) {
	t.Helper()
	hub := testnatscallout.Start(t, "daemon/-/*="+daemonGrantAccount, readDaemonGrantToken)
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	stream, err := admin.CreateStream(context.Background(), jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	createConsumers(t, stream, earlier...)
	conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t), natsauth.ServiceTokenFileKey, t.Name(),
		nats.Timeout(10*time.Second), natsauth.LogEvents(spec.Logger))
	if err != nil {
		t.Fatalf("connect the daemon through the auth service: %v\nthe auth service's log:\n%s", err, hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream on the daemon's connection: %v", err)
	}
	return hub, stream, js
}

// openCurrentConsumers opens spec's project's three consumers on js as a boot of this release
// opens them, so a later start updates them as it does a restarted daemon's.
func openCurrentConsumers(t *testing.T, js jetstream.JetStream, pool store.TxPool, spec ConsumerSpec) {
	t.Helper()
	if _, err := OpenConsumers(context.Background(), js, pool, spec); err != nil {
		t.Fatalf("open %s's current consumers: %v", spec.Project, err)
	}
}

// createConsumers creates on stream a durable pull consumer of each name, on the subject an earlier
// release's Dispatch-server consumer filtered, as a daemon that is not the one under test left it.
func createConsumers(t *testing.T, stream jetstream.Stream, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := stream.CreateConsumer(context.Background(), jetstream.ConsumerConfig{
			Durable: name, FilterSubject: "notifications.dispatch.server.started", AckPolicy: jetstream.AckExplicitPolicy,
		}); err != nil {
			t.Fatalf("create the consumer %s: %v", name, err)
		}
	}
}

// requireConsumers fails t unless stream's consumers are want, whatever their order.
func requireConsumers(t *testing.T, stream jetstream.Stream, want []string) {
	t.Helper()
	var got []string
	names := stream.ConsumerNames(context.Background())
	for name := range names.Name() {
		got = append(got, name)
	}
	if err := names.Err(); err != nil {
		t.Fatalf("list the stream's consumers: %v", err)
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Fatalf("the stream's consumers = %q, want %q", got, want)
	}
}

// deleteWatch is what watchDeletes reads on a connection of its own: every consumer delete a client
// sends on the notification stream, and every reply on nats.go's default inbox, where JetStream
// answers each request.
type deleteWatch struct {
	conn              *nats.Conn
	requests, replies *nats.Subscription
}

// watchedDelete is one consumer delete a client sent: its subject, whether JetStream's answer came,
// and the API error code it carries, 0 for none.
type watchedDelete struct {
	subject  string
	answered bool
	code     int
}

// watchDeletes subscribes, on a connection of its own to the server at url, to every consumer
// delete on the notification stream and to every reply under _INBOX.: a server with no users
// copies each message to every subscriber whose subject matches, this one beside the one it is
// for.
func watchDeletes(t *testing.T, url string) *deleteWatch {
	t.Helper()
	conn := testnats.Connect(t, url)
	requests, err := conn.SubscribeSync("$JS.API.CONSUMER.DELETE." + notificationStream + ".>")
	if err != nil {
		t.Fatalf("subscribe to the stream's consumer deletes: %v", err)
	}
	replies, err := conn.SubscribeSync(nats.InboxPrefix + ">")
	if err != nil {
		t.Fatalf("subscribe to the replies: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the watch's subscriptions: %v", err)
	}
	return &deleteWatch{conn: conn, requests: requests, replies: replies}
}

// read is every delete sent since the last read, in the order sent, each with JetStream's answer.
// client, the connection that sent them, is flushed first and the watch's own connection after
// it, so what the server copied to the watch before those flushes has arrived.
func (w *deleteWatch) read(t *testing.T, client *nats.Conn) []watchedDelete {
	t.Helper()
	for _, conn := range []*nats.Conn{client, w.conn} {
		if err := conn.Flush(); err != nil {
			t.Fatalf("flush before the watch's read: %v", err)
		}
	}
	answers := map[string]int{}
	for _, reply := range queued(t, w.replies) {
		var answer struct {
			Error *struct {
				ErrCode int `json:"err_code"`
			} `json:"error"`
		}
		if json.Unmarshal(reply.Data, &answer) != nil {
			continue
		}
		answers[reply.Subject] = 0
		if answer.Error != nil {
			answers[reply.Subject] = answer.Error.ErrCode
		}
	}
	var deletes []watchedDelete
	for _, request := range queued(t, w.requests) {
		code, answered := answers[request.Reply]
		deletes = append(deletes, watchedDelete{subject: request.Subject, answered: answered, code: code})
	}
	return deletes
}

// queued is every message subscription holds now, taken off it in the order it arrived.
func queued(t *testing.T, subscription *nats.Subscription) []*nats.Msg {
	t.Helper()
	held, _, err := subscription.Pending()
	if err != nil {
		t.Fatalf("count the messages %s holds: %v", subscription.Subject, err)
	}
	messages := make([]*nats.Msg, 0, held)
	for range held {
		message, err := subscription.NextMsg(time.Second)
		if err != nil {
			t.Fatalf("take a message %s holds: %v", subscription.Subject, err)
		}
		messages = append(messages, message)
	}
	return messages
}
