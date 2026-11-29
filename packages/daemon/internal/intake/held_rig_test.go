package intake

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldPerson is the person the held daemon's exchange entry acts for (heldRig), whom the stand-in
// Dispatch answers sees CAPTURE as a full member.
const heldPerson = "ada@example.com"

// heldRig is a hub whose real auth service holds the daemon's token connection to project CAPTURE:
// a daemon/-/- entry lists daemonGrantAccount, whose exchange entry lists CAPTURE for heldPerson,
// whom Dispatch answers sees CAPTURE as a full member, so the service answers the connection with
// natsgrant.WithinProjects(natsgrant.Daemon(), [CAPTURE], daemonGrantAccount): its table's
// consumers alone, no stream call and its replies under its account's prefix. The admin made the
// notification stream on notifications.> alone, as the earlier release's stream carries no private
// family. logs is the daemon's log, the connection's refusals among them (natsauth.LogEvents), and
// spec the consumers' spec, logging there.
type heldRig struct {
	hub    *testnatscallout.Hub
	admin  jetstream.JetStream
	conn   *nats.Conn
	stream jetstream.Stream
	pool   *pgxpool.Pool
	logs   *lockedBuffer
	spec   ConsumerSpec
	token  string
}

// newHeldRig starts a heldRig, the hub run with options beside the held entry's own.
func newHeldRig(t *testing.T, options ...testnatscallout.Option) *heldRig {
	t.Helper()
	hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken, append(heldOptions(), options...)...)
	conn := hub.Admin(t)
	admin, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	logs := &lockedBuffer{}
	pool := migratedPool(t)
	createWrites(t, pool)
	return &heldRig{hub: hub, admin: admin, conn: conn, stream: stream, pool: pool, logs: logs, spec: consumerSpec(logs), token: daemonGrantTokenFile(t)}
}

// heldOptions sets up the exchange entry and its full member's access to CAPTURE.
func heldOptions() []testnatscallout.Option {
	return []testnatscallout.Option{
		testnatscallout.WithExchange(map[string]testnatscallout.ExchangeEntry{daemonGrantAccount: {Person: heldPerson, Projects: []string{"CAPTURE"}}}),
		testnatscallout.WithDispatch(testnatscallout.Dispatch{Seen: map[string][]string{"CAPTURE": {heldPerson}}, MemberKinds: map[string]string{heldPerson: "full"}}),
	}
}

// connect is the daemon's connection by its service token (natsauth.ConnectService, as the
// daemon's workflow makes it), which the hub's auth service holds to CAPTURE, as JetStream; which
// names it on the server. It is closed when t ends.
func (r *heldRig) connect(t *testing.T, which string) jetstream.JetStream {
	t.Helper()
	conn, err := natsauth.ConnectService([]string{r.hub.URL()}, r.token, natsauth.ServiceTokenFileKey, t.Name()+" "+which,
		nats.Timeout(10*time.Second), natsauth.LogEvents(r.spec.Logger), natsauth.ReconnectForever())
	if err != nil {
		t.Fatalf("connect the %s daemon through the auth service: %v\nthe auth service's log:\n%s", which, err, r.hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream on the %s daemon's connection: %v", which, err)
	}
	return js
}

// connectStatic opens JetStream as a static user with the held account's inbox prefix.
func (r *heldRig) connectStatic(t *testing.T, seed, which string) jetstream.JetStream {
	t.Helper()
	return connectStaticHeld(t, r.hub, seed, which, r.spec.Logger)
}

// connectStaticHeld closes the static user's connection when t ends.
func connectStaticHeld(t *testing.T, hub *testnatscallout.Hub, seed, which string, logger *slog.Logger) jetstream.JetStream {
	t.Helper()
	conn, err := natsauth.Connect([]string{hub.URL()}, seed, t.Name()+" "+which,
		nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)), natsauth.LogEvents(logger))
	if err != nil {
		t.Fatalf("connect as %s: %v", which, err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream as %s: %v", which, err)
	}
	return js
}

// refusals is every line in which the daemon's log or the hub's server log names a permission the
// server refused the daemon (daemonGrantRefusals).
func (r *heldRig) refusals() string { return daemonGrantRefusals(r.logs, r.hub.ServerLog()) }

// watchCreates is every consumer create or update the server is asked for, by anyone, from now on
// (a subscription of the admin's on the API subject of every create, which a core subscriber is
// handed as the JetStream API is), read by consumerCreates.
func (r *heldRig) watchCreates(t *testing.T) *nats.Subscription {
	t.Helper()
	watch, err := r.conn.SubscribeSync("$JS.API.CONSUMER.CREATE." + notificationStream + ".>")
	if err != nil {
		t.Fatalf("watch the consumer creates: %v", err)
	}
	if err := r.conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the consumer creates: %v", err)
	}
	return watch
}

// consumerCreates flushes the admin connection and reads the creates already queued on watch.
func (r *heldRig) consumerCreates(t *testing.T, watch *nats.Subscription) []string {
	t.Helper()
	if err := r.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush before reading the watched consumer creates: %v", err)
	}
	pending, _, err := watch.Pending()
	if err != nil {
		t.Fatalf("count queued consumer creates: %v", err)
	}
	creates := make([]string, 0, pending)
	for range pending {
		message, err := watch.NextMsg(0)
		if err != nil {
			t.Fatalf("read a queued consumer create: %v", err)
		}
		creates = append(creates, message.Subject)
	}
	return creates
}

// awaitRefusedRequest cancels a request after the server logs its permission refusal.
func (r *heldRig) awaitRefusedRequest(t *testing.T, subject string, request func(context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- request(ctx) }()
	testwait.Eventually(t, "the server refusing "+subject, func() bool {
		select {
		case err := <-done:
			t.Fatalf("request on %s returned %v before cancellation: want it refused without an answer\n%s", subject, err, r.refusals())
		default:
		}
		return strings.Contains(r.refusals(), subject)
	})
	cancel()
	err := testwait.Receive(t, "the refused request on "+subject+" to end", done)
	if err == nil {
		t.Fatalf("request on %s succeeded despite the refusal", subject)
	}
	return err
}

// pullRequestOpenedOn is the opened of repo#number on LEGION-208's branch, an event of its own,
// published on repo's subjects (githubRepositoryPrefix).
func pullRequestOpenedOn(t *testing.T, repo string, number int) (subject string, data []byte) {
	t.Helper()
	data = pullRequestOpenedEnvelopeFor(t, repo, number, fmt.Sprintf("pr-opened-%s-%d", repo, number))
	return fmt.Sprintf("%s.pr.%d", githubRepositoryPrefix(ghrepo.MustParse(repo)), number), data
}

// Under the held grant, an event of a repository the daemon does not hear is acknowledged with no
// fact; SetRepositories then adds that repository while Run runs, an event of it published after
// the add is applied once, and the server is asked for no consumer create or update after the
// boot's, one for each consumer of the table. The server refuses the daemon nothing.
//
// Control: the earlier release's SetRepositories updated the GitHub consumer to one filter per
// repository; that update's subject names no filter, the held grant refuses it, and it fails.
func TestARepositoryAddedMidRunIsHeardWithNoConsumerCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newHeldRig(t)
	watch := rig.watchCreates(t)
	consumers, err := OpenConsumers(ctx, rig.connect(t, "held"), rig.pool, rig.spec)
	if err != nil {
		t.Fatalf("OpenConsumers under the held grant: %v\n%s", err, rig.refusals())
	}
	if creates := rig.consumerCreates(t, watch); len(creates) != len(tableNames(rig.spec.Project)) {
		t.Fatalf("the boot asked for creates %q, want one for each consumer of the table, so the watch shows nothing", creates)
	}
	stop := runConsumers(t, consumers, factMarks())
	defer stop()
	github := githubConsumerName(rig.spec.Project)

	subject, data := pullRequestOpenedOn(t, "acme/added", 5)
	publish(t, rig.admin, subject, data)
	waitDelivered(t, rig.stream, github)
	if got := writeCount(t, rig.pool); got != 0 {
		t.Fatalf("%d facts applied for a repository the daemon does not hear yet, want none", got)
	}
	if err := consumers.SetRepositories(ctx, append(slices.Clone(capturedRepositories), ghrepo.MustParse("acme/added"))); err != nil {
		t.Fatalf("SetRepositories: %v", err)
	}
	subject, data = pullRequestOpenedOn(t, "acme/added", 6)
	publish(t, rig.admin, subject, data)
	testwait.Eventually(t, "the added repository's event applied", func() bool { return writeCount(t, rig.pool) == 1 })
	waitDelivered(t, rig.stream, github)
	if got := writeHandlers(t, rig.pool); !slices.Equal(got, []string{"pr-6"}) {
		t.Fatalf("applied %q, want pr-6 once", got)
	}
	if creates := rig.consumerCreates(t, watch); len(creates) != 0 {
		t.Fatalf("the server was asked for consumer creates %q after the boot, want none", creates)
	}
	if lines := rig.refusals(); lines != "" {
		t.Fatalf("the held daemon's connection was refused a permission:\n%s", lines)
	}

	// Control: the earlier release's update, one filter per repository.
	control := rig.connect(t, "control")
	rig.awaitRefusedRequest(t, "$JS.API.CONSUMER.CREATE."+notificationStream+"."+github, func(ctx context.Context) error {
		_, err := control.CreateOrUpdateConsumer(ctx, notificationStream, jetstream.ConsumerConfig{
			Durable: github, AckPolicy: jetstream.AckExplicitPolicy,
			FilterSubjects: []string{githubRepositoryPrefix(capturedRepositories[0]) + ".>", githubRepositoryPrefix(ghrepo.MustParse("acme/added")) + ".>"},
		})
		return err
	})
}

// heldGrant is the grant the auth service answers the held daemon with
// (natsgrant.WithinProjects(natsgrant.Daemon(), [CAPTURE], daemonGrantAccount)), with each entry
// drop names taken out.
func heldGrant(t *testing.T, drop ...string) natsgrant.Permissions {
	t.Helper()
	removed := 0
	grant := heldGrantWithout(t, func(subject string) bool {
		if !slices.Contains(drop, subject) {
			return false
		}
		removed++
		return true
	})
	if removed != len(drop) {
		t.Fatalf("the held grant did not publish every entry in %q", drop)
	}
	return grant
}

// heldGrantWithout removes every publish entry matched by drop. Nil keeps the full grant.
func heldGrantWithout(t *testing.T, drop func(subject string) bool) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"CAPTURE"}, daemonGrantAccount)
	if err != nil {
		t.Fatalf("WithinProjects: %v", err)
	}
	if drop != nil {
		grant.Publish = slices.DeleteFunc(grant.Publish, drop)
	}
	return grant
}
