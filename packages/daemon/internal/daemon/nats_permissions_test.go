package daemon

//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestDaemonPermissionsOnRealServers publishes one of the notices internal/bus's TestWriteTheKeptDaemonNoticeFixture writes (storedNoticeNamed)

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/pgstore"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	dispatchGrantConsumer = "legion-go-CAPTURE-dispatch"
	githubGrantConsumer   = "legion-go-CAPTURE-github"
	wakeGrantConsumer     = "legion-go-CAPTURE-wake"
	keptGrantConsumer     = "legion-go-CAPTURE-kept"
	// wakeGrantSubject is intake's legionWakeSubject, the third durable's whole filter, which
	// this package cannot read from there.
	wakeGrantSubject = "notifications.legion.wake"
	// keptGrantSubject is a subject of the fourth durable's filter, intake's keptNoticeFilter of
	// the project: a notice Envoy stores for the project's daemon about a message to the
	// architect of CAPTURE-90.
	keptGrantSubject = "notifications.envoy.kept.daemon.CAPTURE.legion-capture-capture-90-architect"
	// earlierGrantConsumer is the consumer earlier releases made for the project (intake's
	// previousConsumerNames, which this package cannot read from there), and
	// earlierDeleteGrantSubject the delete each start sends for it. natsgrant.Daemon() does not
	// hold that delete, so the server refuses it at every start, and the daemon logs that and
	// starts.
	earlierGrantConsumer      = "legion-go-CAPTURE-dispatch-server"
	earlierDeleteGrantSubject = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + earlierGrantConsumer
)

func withoutEarlierDelete(lines []string) []string {
	return slices.DeleteFunc(lines, func(line string) bool { return strings.Contains(line, earlierDeleteGrantSubject) })
}

// The deployment and this proof share natsgrant.Daemon: core wraps the same values as the
// NATS server grant, while this test drives the daemon's real connection, durable consumers,
// acknowledgements, and exceptions subscription through it. The one call the grant refuses is
// each start's delete of the consumer earlier releases made (earlierDeleteGrantSubject): the
// daemon logs it at warn and starts. In the rows that apply messages, on fixed names and on fresh
// ones, each of the four durables has one message published to it, a stored notice of the
// producer-written fixture on the fourth: each waits, Lag reads each one's one message, and each
// is naked once, delivered again and acknowledged. Each row opens a server and a database of its
// own (grantWorkflow's isolatedOutboxPool) on the Postgres server daemon_nats_grant_servers_test
// starts, and under Bazel fails without it rather than skip (testdb.RequireUnderBazel). The rows
// run beside each other, so a row whose message never comes waits to the binary's deadline beside
// the other rows' waits rather than before them, and each fails on its own count.
func TestDaemonPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	testdb.RequireUnderBazel(t)
	t.Run("the daemon restarts, reads its consumers' lag, acknowledges Dispatch, GitHub, the listener's wake and a stored notice, and receives exceptions", func(t *testing.T) {
		t.Parallel()
		grant := natsgrant.Daemon()
		daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, testnats.Release, grant)
		defer admin.Close()
		stream := createDaemonNotificationStream(t, js)
		consumers := []string{dispatchGrantConsumer, githubGrantConsumer, wakeGrantConsumer, keptGrantConsumer}

		first := connectDaemonGrant(t, uri, daemonSeed, &syncBuffer{})
		for _, name := range consumers {
			if _, err := stream.Consumer(t.Context(), name); err != nil {
				t.Fatalf("the first daemon creates %s: %v", name, err)
			}
		}
		first.closeNATS()

		logs := &syncBuffer{}
		restarted := grantRuntime(t, first.pool, logs)
		if err := restarted.connect(t.Context(), daemonGrantConfig(uri), natsConnection{seed: daemonSeed}); err != nil {
			t.Fatalf("connect the restarted daemon: %v", err)
		}
		defer restarted.closeNATS()
		conn := restarted.conn.Load()

		exception := make(chan []byte, 1)
		subscription, err := subscribeNoticeExceptions(conn, func(data []byte) { exception <- append([]byte(nil), data...) })
		if err != nil {
			t.Fatalf("subscribe to role-lane exceptions: %v", err)
		}
		defer subscription.Unsubscribe()
		if err := conn.Flush(); err != nil {
			t.Fatalf("flush the exceptions subscription: %v", err)
		}

		publishDaemonGrantFixture(t, js, grantDispatchFixture)
		publishDaemonGrantFixture(t, js, "../intake/testdata/github/pr-opened.json")
		publishDaemonGrantEnvelope(t, js, wakeGrantSubject, "envoy", "listener-wake-grant",
			fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli()))
		notice := storedNoticeNamed(t, "expired")
		if _, err := js.PublishMsg(t.Context(), &nats.Msg{Subject: keptGrantSubject,
			Header: nats.Header{jetstream.MsgIDHeader: []string{notice.NatsMsgID}}, Data: []byte(notice.Body)}); err != nil {
			t.Fatalf("publish the stored notice: %v", err)
		}
		// Before the consumers run, each has its one event waiting, so the state's lag read
		// makes every request it can under the grant: each consumer's info and its oldest
		// waiting message's stored-message get. A publish's ack says the stream stored the
		// event, and nats-server counts it for each consumer only after that ack, so the read
		// waits for the server to count each consumer's event first (awaitWaiting).
		for _, name := range consumers {
			awaitWaiting(t, stream, name, 1)
		}
		lags := restarted.consumers.Lag(t.Context())
		if len(lags) != len(consumers) {
			t.Fatalf("lag under the daemon grant = %+v, want each of the four consumers", lags)
		}
		for _, lag := range lags {
			if lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
				t.Fatalf("lag of %s under the daemon grant = %+v, want its one event waiting with its time and nothing unavailable", lag.Name, lag)
			}
		}

		handler := &failFirstOfEachDaemonGrantHandler{}
		stop := runDaemonGrantConsumers(t, restarted, handler)
		defer stop()

		if err := admin.Publish("notifications.envoy.exceptions.notifications.role.example", []byte("retry this notice")); err != nil {
			t.Fatalf("publish the role-lane exception: %v", err)
		}
		if err := admin.Flush(); err != nil {
			t.Fatalf("flush the role-lane exception: %v", err)
		}

		var got []byte
		testwait.Eventually(t, "the daemon receiving the role-lane exception", func() bool {
			select {
			case got = <-exception:
				return true
			default:
				return false
			}
		})
		if string(got) != "retry this notice" {
			t.Fatalf("role-lane exception = %q, want %q", got, "retry this notice")
		}
		testwait.Eventually(t, "the daemon naking each durable's message once and applying its redelivery", func() bool {
			return handler.redelivered() == len(consumers)
		})
		requireDaemonGrantAcknowledged(t, stream, consumers...)
		if lines := withoutEarlierDelete(linesNaming(logs.String(), "NATS refused the daemon a permission")); len(lines) > 0 {
			t.Fatalf("the daemon logged a permission refusal other than its earlier consumer's delete:\n%s", strings.Join(lines, "\n"))
		}
		serverLog := daemonGrantServerLogs(t, server)
		if lines := withoutEarlierDelete(slices.Concat(linesNaming(serverLog, "Publish Violation"), linesNaming(serverLog, "Subscription Violation"))); len(lines) > 0 {
			t.Fatalf("the server refused a permission other than the earlier consumer's delete:\n%s", strings.Join(lines, "\n"))
		}
		if matchingLogLine(logs.String(), "level=WARN", "an earlier release's durable consumer's delete was not answered in time", earlierDeleteGrantSubject) == "" {
			t.Fatalf("the daemon logged no warn line naming its refused delete of its earlier consumer:\n%s", logs.String())
		}
		t.Log("restarted daemon created the four consumers, read their lag, NAKed then acknowledged every event kind, and received the role-lane exception with no permission refused but its earlier consumer's delete, which it logged and started past")
	})

	t.Run("without the dispatch consumer-create permission, the daemon and server report it", func(t *testing.T) {
		t.Parallel()
		const removed = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>"
		grant := natsgrant.Daemon()
		held := len(grant.Publish)
		grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool { return subject == removed })
		if len(grant.Publish) != held-1 {
			t.Fatalf("the daemon grant does not contain %s: %v", removed, grant.Publish)
		}

		daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, testnats.Release, grant)
		defer admin.Close()
		createDaemonNotificationStream(t, js)

		logs := &syncBuffer{}
		cfg := daemonGrantConfig(uri)
		attempt, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		w := grantWorkflow(t, logs)
		if err := w.connect(attempt, cfg, natsConnection{seed: daemonSeed}); err == nil {
			t.Fatal("the daemon connected without the dispatch consumer-create permission")
		}

		denied := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + dispatchGrantConsumer
		var daemonLine, serverLine string
		testwait.Eventually(t, "the daemon log naming the refused JetStream API publish", func() bool {
			daemonLine = matchingLogLine(logs.String(), "NATS refused the daemon a permission", denied)
			return daemonLine != ""
		})
		var serverLogErr error
		testwait.Eventually(t, "the server log naming the refused JetStream API publish", func() bool {
			var serverLog string
			serverLog, serverLogErr = server.Logs()
			serverLine = matchingLogLine(serverLog, "Publish Violation", denied)
			return serverLine != ""
		})
		if serverLogErr != nil {
			t.Fatalf("read the server log: %v", serverLogErr)
		}
		t.Logf("observed daemon refusal: %s", daemonLine)
		t.Logf("observed server refusal: %s", serverLine)
	})

	t.Run("on fresh names the same grant creates, makes again, reads and acknowledges the daemon's fresh consumers, and the daemon deletes none of them", func(t *testing.T) {
		t.Parallel()
		grant := natsgrant.Daemon()
		daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, testnats.Release, grant)
		defer admin.Close()
		stream := createDaemonNotificationStream(t, js)
		cfg := daemonGrantConfig(uri)
		cfg.ConsumerNames = consumernames.ModeFresh
		logs := &syncBuffer{}

		first := grantWorkflow(t, logs)
		store := writeConvertedSentinel(t, first, cfg.Project)
		if err := first.connect(t.Context(), cfg, natsConnection{seed: daemonSeed}); err != nil {
			t.Fatalf("connect the daemon on fresh names: %v", err)
		}
		current := func(logical string) string {
			t.Helper()
			rec, _, err := store.Read(t.Context(), logical)
			if err != nil || !strings.HasPrefix(rec.Current, logical+"~") {
				t.Fatalf("the selection record of %s = %+v, %v; want a fresh name of it selected", logical, rec, err)
			}
			return rec.Current
		}
		gone := current(githubGrantConsumer)
		first.closeNATS()
		// Deleted outside the daemon, by the operator's credential: the next boot makes it again
		// under another fresh name, with the daemon's own grant.
		if err := stream.DeleteConsumer(t.Context(), gone); err != nil {
			t.Fatalf("delete %s as the operator: %v", gone, err)
		}

		restarted := grantRuntime(t, first.pool, logs)
		if err := restarted.connect(t.Context(), cfg, natsConnection{seed: daemonSeed}); err != nil {
			t.Fatalf("connect the restarted daemon on fresh names: %v", err)
		}
		defer restarted.closeNATS()
		currents := []string{current(dispatchGrantConsumer), current(githubGrantConsumer), current(wakeGrantConsumer), current(keptGrantConsumer)}
		if currents[1] == gone {
			t.Fatalf("the restarted daemon selected %s, the consumer deleted outside it, want another fresh name", gone)
		}
		for _, name := range []string{dispatchGrantConsumer, githubGrantConsumer, wakeGrantConsumer, keptGrantConsumer} {
			if _, err := stream.Consumer(t.Context(), name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
				t.Fatalf("the fixed name %s on fresh names: %v, want no such consumer", name, err)
			}
		}

		publishDaemonGrantFixture(t, js, grantDispatchFixture)
		publishDaemonGrantFixture(t, js, "../intake/testdata/github/pr-opened.json")
		publishDaemonGrantEnvelope(t, js, wakeGrantSubject, "envoy", "listener-wake-fresh-grant",
			fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli()))
		notice := storedNoticeNamed(t, "expired")
		if _, err := js.PublishMsg(t.Context(), &nats.Msg{Subject: keptGrantSubject,
			Header: nats.Header{jetstream.MsgIDHeader: []string{notice.NatsMsgID}}, Data: []byte(notice.Body)}); err != nil {
			t.Fatalf("publish the stored notice: %v", err)
		}
		for _, name := range currents {
			awaitWaiting(t, stream, name, 1)
		}
		lags := restarted.consumers.Lag(t.Context())
		if len(lags) != len(currents) {
			t.Fatalf("lag on fresh names under the daemon grant = %+v, want each of the four consumers", lags)
		}
		for _, lag := range lags {
			if lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
				t.Fatalf("lag of %s on fresh names under the daemon grant = %+v, want its one event waiting with its time and nothing unavailable", lag.Name, lag)
			}
		}
		handler := &failFirstOfEachDaemonGrantHandler{}
		stop := runDaemonGrantConsumers(t, restarted, handler)
		defer stop()
		testwait.Eventually(t, "the daemon naking each fresh durable's message once and applying its redelivery", func() bool {
			return handler.redelivered() == len(currents)
		})
		requireDaemonGrantAcknowledged(t, stream, currents...)
		if lines := withoutEarlierDelete(linesNaming(logs.String(), "NATS refused the daemon a permission")); len(lines) > 0 {
			t.Fatalf("the daemon logged a permission refusal on fresh names other than its earlier consumer's delete:\n%s", strings.Join(lines, "\n"))
		}
		serverLog := daemonGrantServerLogs(t, server)
		if lines := withoutEarlierDelete(slices.Concat(linesNaming(serverLog, "Publish Violation"), linesNaming(serverLog, "Subscription Violation"))); len(lines) > 0 {
			t.Fatalf("the server refused a permission on fresh names other than the earlier consumer's delete:\n%s", strings.Join(lines, "\n"))
		}
		t.Logf("two boots on fresh names created %v and made %s again as %s under the daemon grant, with no refusal but the earlier consumer's delete", currents, gone, currents[1])
	})

	t.Run("on fresh names without the consumer-create permission, the daemon and server report the generation's create", func(t *testing.T) {
		t.Parallel()
		const removed = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>"
		grant := natsgrant.Daemon()
		held := len(grant.Publish)
		grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool { return subject == removed })
		if len(grant.Publish) != held-1 {
			t.Fatalf("the daemon grant does not contain %s: %v", removed, grant.Publish)
		}
		daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, testnats.Release, grant)
		defer admin.Close()
		createDaemonNotificationStream(t, js)
		cfg := daemonGrantConfig(uri)
		cfg.ConsumerNames = consumernames.ModeFresh
		logs := &syncBuffer{}
		w := grantWorkflow(t, logs)
		writeConvertedSentinel(t, w, cfg.Project)
		attempt, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := w.connect(attempt, cfg, natsConnection{seed: daemonSeed}); err == nil {
			w.closeNATS()
			t.Fatal("the daemon connected on fresh names without the consumer-create permission")
		}
		denied := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + dispatchGrantConsumer + "~"
		var daemonLine, serverLine string
		testwait.Eventually(t, "the daemon log naming the refused create of a fresh name", func() bool {
			daemonLine = matchingLogLine(logs.String(), "NATS refused the daemon a permission", denied)
			return daemonLine != ""
		})
		testwait.Eventually(t, "the server log naming the refused create of a fresh name", func() bool {
			serverLog, err := server.Logs()
			serverLine = matchingLogLine(serverLog, "Publish Violation", denied)
			return err == nil && serverLine != ""
		})
		t.Logf("observed daemon refusal: %s", daemonLine)
		t.Logf("observed server refusal: %s", serverLine)
	})
}

// Every NATS connection a fresh daemon opens goes through its one dial (workflowRuntime.dial), and
// so dials as its own connection does: the dial hears the daemon's own connection and one
// generation of each of its four durables, named <logical>/<generation>, each name ending in the
// daemon's build token ` legion@<commit>` as its own connection's does (natsauth.ConnectionName);
// the server admits only the daemon's nkey user and the admin, so a generation's connection that
// presented another credential, or none, would end the boot; and when the daemon's path to the
// server is cut, each of the five connections logs its loss through the daemon's own events
// (natsauth.LogEvents). The daemon dials through a proxy the row cuts (testnats.NewCutProxy), so
// the server keeps running and its own leak check reads it at the row's end. The control is a
// generation dial written apart from the daemon's one dial, with the same arguments: the one dial
// then hears the daemon's own connection alone, and the row fails naming the generations it did
// not hear.
func TestEveryConnectionOfAFreshDaemonDialsAsItsOwn(t *testing.T) {
	t.Parallel()
	daemonSeed, admin, js, _, uri := startDaemonGrantServer(t, testnats.Release, natsgrant.Daemon())
	defer admin.Close()
	createDaemonNotificationStream(t, js)
	path := testnats.NewCutProxy(t, strings.TrimPrefix(uri, "nats://"))
	cfg := daemonGrantConfig("nats://" + path.Addr)
	cfg.ConsumerNames = consumernames.ModeFresh
	cfg.Revision = "0123456789abcdef0123456789abcdef01234567"
	logs := &syncBuffer{}
	w := grantWorkflow(t, logs)
	var heardMu sync.Mutex
	var heard []string
	w.dialed = func(name string) {
		heardMu.Lock()
		defer heardMu.Unlock()
		heard = append(heard, name)
	}
	writeConvertedSentinel(t, w, cfg.Project)
	if err := w.connect(t.Context(), cfg, natsConnection{seed: daemonSeed}); err != nil {
		t.Fatalf("connect the daemon on fresh names, on a server that admits only its own user: %v", err)
	}
	defer w.closeNATS()
	heardMu.Lock()
	dialled := slices.Clone(heard)
	heardMu.Unlock()
	if own := natsauth.ConnectionName("legion-daemon "+cfg.Project, cfg.Revision); !slices.Contains(dialled, own) {
		t.Fatalf("the one dial heard %v, want the daemon's own connection %q among them", dialled, own)
	}
	for _, logical := range []string{dispatchGrantConsumer, githubGrantConsumer, wakeGrantConsumer, keptGrantConsumer} {
		generation := regexp.MustCompile("^" + regexp.QuoteMeta(logical) + "/[0-9A-Za-z]{22} legion@" + cfg.Revision + "$")
		if !slices.ContainsFunc(dialled, generation.MatchString) {
			t.Errorf("the one dial heard %v, want a generation connection of %s ending in the build token: it was dialled apart from the daemon's dial, or named with no build", dialled, logical)
		}
	}
	admin.Close()
	path.Cut()
	const lost, want = "NATS connection lost", 5
	testwait.Eventually(t, fmt.Sprintf("%d connections logging their loss through the daemon's events", want), func() bool {
		return strings.Count(logs.String(), lost) >= want
	})
	if got := strings.Count(logs.String(), lost); got != want {
		t.Fatalf("%d connections logged %q, want %d: the daemon's own and one generation of each durable:\n%s", got, lost, want, logs.String())
	}
}

// Each fresh generation's connection is watched for a reconnect as the daemon's own is
// (reconnectWatchdogWith): one that stays disconnected warns "NATS has not reconnected" every
// reconnectWarnEvery, naming the connection, until it reconnects or closes. Its durable reads
// nothing meanwhile, and nats.go logs its loss once. The daemon dials through a proxy the row cuts
// and keeps cut (testnats.NewCutProxy), so the server keeps running and its own leak check reads it
// at the row's end. The daemon's own connection's watchdog runs beside Run and is not started
// here, so each warn the row reads is a generation's. The control, a daemon that watches its own
// connection alone, warns for no generation.
func TestEachFreshGenerationsConnectionIsWatchedForItsReconnect(t *testing.T) {
	t.Parallel()
	daemonSeed, admin, js, _, uri := startDaemonGrantServer(t, testnats.Release, natsgrant.Daemon())
	defer admin.Close()
	createDaemonNotificationStream(t, js)
	path := testnats.NewCutProxy(t, strings.TrimPrefix(uri, "nats://"))
	cfg := daemonGrantConfig("nats://" + path.Addr)
	cfg.ConsumerNames = consumernames.ModeFresh
	logs := &syncBuffer{}
	w := grantWorkflow(t, logs)
	w.reconnectPollInterval, w.reconnectWarnEvery = 50*time.Millisecond, 500*time.Millisecond
	writeConvertedSentinel(t, w, cfg.Project)
	if err := w.connect(t.Context(), cfg, natsConnection{seed: daemonSeed}); err != nil {
		t.Fatalf("connect the daemon on fresh names: %v", err)
	}
	defer w.closeNATS()
	admin.Close()
	path.Cut()
	logicals := []string{dispatchGrantConsumer, githubGrantConsumer, wakeGrantConsumer, keptGrantConsumer}
	testwait.Eventually(t, "a reconnect warn from each generation's connection", func() bool {
		logged := logs.String()
		for _, logical := range logicals {
			if !strings.Contains(logged, `msg="NATS has not reconnected" connection=`+logical+"/") {
				return false
			}
		}
		return true
	})
}

func grantLogger(logs *syncBuffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(logs, nil))
}

func daemonGrantConfig(uri string) config.Config {
	const project = "CAPTURE"
	return config.Config{
		Project: project, NatsURLs: []string{uri}, WorkerRPCTimeout: time.Second,
		Projects: map[string]config.Project{project: {}},
	}
}

// grantWorkflow is the workflow the grant tests connect: a record of its project names
// sjawhar/legion, the repository the fixtures' events name, so GitHub intake hears it from the
// boot's read of the records (heardAtBoot), and a stand-in GitHub names it, as preparing the
// Dispatch fixture's todo issue reads it. Its Dispatch (grantDispatch) stores the event of that
// fixture, which the daemon reads back before it applies it.
func grantWorkflow(t *testing.T, logs *syncBuffer) *workflowRuntime {
	t.Helper()
	w := grantRuntime(t, isolatedOutboxPool(t), logs)
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: "CAPTURE-90", Tree: "CAPTURE-90", Project: "CAPTURE", Title: "a tree on sjawhar/legion",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"})
	return w
}

func grantRuntime(t *testing.T, pool *store.Pool, logs *syncBuffer) *workflowRuntime {
	t.Helper()
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("sjawhar/legion"))
	github := newNamedGitHub(t, map[string]string{"sjawhar/legion": "sjawhar/legion@main"})
	return &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "CAPTURE"},
		repositories: repos, defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now), log: grantLogger(logs),
		dispatch: newGrantDispatch(t)}
}

// grantDispatchFixture is the Dispatch fixture the grant tests publish, whose event their Dispatch
// stores.
const grantDispatchFixture = "../intake/testdata/dispatch/issue-updated.json"

// grantDispatch is the grant tests' Dispatch: it stores the event of grantDispatchFixture, as
// Dispatch stores an event before it publishes it, and answers the daemon's read-back of it; any
// other read-back fails the test, as outboxDispatch's does, and every other call is
// outboxDispatch's.
type grantDispatch struct {
	outboxDispatch
	events shelvedEvents
}

func newGrantDispatch(t *testing.T) *grantDispatch {
	t.Helper()
	envelope, err := os.ReadFile(grantDispatchFixture)
	if err != nil {
		t.Fatalf("read %s: %v", grantDispatchFixture, err)
	}
	d := &grantDispatch{outboxDispatch: outboxDispatch{t: t}}
	d.events.shelve(t, envelope)
	return d
}

func (d *grantDispatch) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.events.readOr(ctx, key, id, d.outboxDispatch.IssueEvent)
}

// writeConvertedSentinel writes project's sentinel in w's database as the operator's convert
// leaves it: the cutover done, with the stream identity convert records. It returns the project's
// selection store, which a test reads the records of.
func writeConvertedSentinel(t *testing.T, w *workflowRuntime, project string) *pgstore.Store {
	t.Helper()
	family, err := consumernames.DaemonFamily(project)
	if err != nil {
		t.Fatal(err)
	}
	store, err := pgstore.New(family, w.pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.WriteSentinel(t.Context(), consumernames.StoreState{Family: family, Cutover: consumernames.CutoverDone, StreamID: "notifications-as-convert-recorded-it"}, 0); err != nil {
		t.Fatalf("write the sentinel as the operator's convert does: %v", err)
	}
	return store
}

func connectDaemonGrant(t *testing.T, uri, seed string, logs *syncBuffer) *workflowRuntime {
	t.Helper()
	cfg := daemonGrantConfig(uri)
	w := grantWorkflow(t, logs)
	if err := w.connect(t.Context(), cfg, natsConnection{seed: seed}); err != nil {
		t.Fatalf("connect the daemon: %v", err)
	}
	return w
}

func runDaemonGrantConsumers(t *testing.T, w *workflowRuntime, handlers ...intake.Handler) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.consumers.Run(ctx, handlers...) }()
	return func() {
		cancel()
		if err := testwait.Receive(t, "the daemon consumers to stop", done); err != nil {
			t.Fatalf("run the daemon consumers: %v", err)
		}
	}
}

// failFirstOfEachDaemonGrantHandler fails the first delivery of each fact type it is given, so each
// durable naks its message and is delivered it again, and applies every later delivery.
type failFirstOfEachDaemonGrantHandler struct {
	mu    sync.Mutex
	calls map[string]int
}

func (h *failFirstOfEachDaemonGrantHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.calls == nil {
		h.calls = map[string]int{}
	}
	kind := fmt.Sprintf("%T", fact)
	if h.calls[kind]++; h.calls[kind] == 1 {
		return intake.Result{}, errors.New("exercise the daemon consumer's NAK path")
	}
	return intake.Result{}, nil
}

// redelivered is how many fact types were delivered again after their first delivery failed.
func (h *failFirstOfEachDaemonGrantHandler) redelivered() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, calls := range h.calls {
		if calls >= 2 {
			n++
		}
	}
	return n
}

func publishDaemonGrantFixture(t *testing.T, js jetstream.JetStream, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var envelope struct {
		Topic string `json:"topic"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if _, err := js.Publish(t.Context(), envelope.Topic, data); err != nil {
		t.Fatalf("publish %s: %v", path, err)
	}
}

// publishDaemonGrantEnvelope publishes an Envoy envelope from source on subject, eventID its id
// and payload its payload, for an event whose payload the test builds because no captured fixture
// carries it. Each subject's decoder refuses an envelope from another source, so the caller names
// the one its subject takes.
func publishDaemonGrantEnvelope(t *testing.T, js jetstream.JetStream, subject, source, eventID, payload string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": source, "source_event_id": eventID + "-source", "topic": subject,
		"dedupe_key": eventID, "issued_at": 1, "payload_summary": eventID, "payload": payload, "trace_id": eventID + "-trace",
	})
	if err != nil {
		t.Fatalf("encode the %s envelope: %v", subject, err)
	}
	if _, err := js.Publish(t.Context(), subject, data); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
}

func requireDaemonGrantAcknowledged(t *testing.T, stream jetstream.Stream, consumers ...string) {
	t.Helper()
	testwait.Eventually(t, "the daemon acknowledging every retained event type", func() bool {
		for _, name := range consumers {
			consumer, err := stream.Consumer(t.Context(), name)
			if err != nil {
				return false
			}
			info, err := consumer.Info(t.Context())
			if err != nil || info.NumPending != 0 || info.NumAckPending != 0 || info.Delivered.Consumer == 0 {
				return false
			}
		}
		return true
	})
}

func createDaemonNotificationStream(t *testing.T, js jetstream.JetStream) jetstream.Stream {
	t.Helper()
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	if err != nil {
		t.Fatalf("create the notification stream: %v", err)
	}
	return stream
}

// awaitWaiting waits until the server counts n messages waiting for the consumer named name of
// stream, as the daemon's lag read counts them (JetStream's NumPending plus NumAckPending). A
// publish's ack says the stream stored the message, and nats-server counts it for each consumer
// only afterwards, so a lag read the moment the publish returns can find nothing waiting yet. The
// wait, and each read in it, is bounded by the row's hang guard alone (testwait.Remaining). Its
// failure names the last count read. testwait.Holds asks once more after the guard, when requests
// has already ended, so a read the guard's end cuts off ends the wait, not the test. A count past n
// is a message from outside the row, and fails at once, and so does a read that fails before the
// guard. It is a copy of internal/intake's awaitWaiting and ConsumerWaiting (consumer_lag_test.go),
// which this package's tests cannot import: keep the two in step.
func awaitWaiting(t *testing.T, stream jetstream.Stream, name string, n uint64) {
	t.Helper()
	requests, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	consumer, err := stream.Consumer(requests, name)
	if err != nil {
		t.Fatalf("read the %s consumer: %v", name, err)
	}
	var waiting uint64
	if testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
		info, err := consumer.Info(requests)
		if requests.Err() != nil {
			return false
		}
		if err != nil {
			t.Fatalf("read the %s consumer's info: %v", name, err)
		}
		if waiting = info.NumPending + uint64(info.NumAckPending); waiting > n {
			t.Fatalf("the server counts %d messages waiting for %s, more than the %d the row published", waiting, name, n)
		}
		return waiting == n
	}) {
		return
	}
	t.Fatalf("the server counts %d message(s) waiting for %s at the row's hang guard, want %d", waiting, name, n)
}

func startDaemonGrantServer(t *testing.T, release string, grant natsgrant.Permissions) (string, *nats.Conn, jetstream.JetStream, *testnats.ContainerServer, string) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		binary := "TESTNATS_SERVER_" + strings.ReplaceAll(release, ".", "_")
		if os.Getenv(binary) == "" {
			t.Fatalf("Bazel grant tests need the declared nats_servers tool to set %s", binary)
		}
	}
	daemonSeed, daemonPublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	// The server's configuration reads JSON, but not Go's HTML escaping of '>' as \u003e.
	var permissions strings.Builder
	encoder := json.NewEncoder(&permissions)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]map[string][]string{
		"publish":   {"allow": grant.Publish},
		"subscribe": {"allow": grant.Subscribe},
	}); err != nil {
		t.Fatalf("encode the daemon permissions: %v", err)
	}
	server, uri := testnats.StartContainer(t, release,
		testnats.NkeyUser{Public: daemonPublic, Permissions: strings.TrimSpace(permissions.String())},
		testnats.NkeyUser{Public: adminPublic})
	admin, err := natsauth.Connect([]string{uri}, adminSeed, t.Name()+" admin", nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect the admin user: %v", err)
	}
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatalf("open JetStream as the admin user: %v", err)
	}
	return daemonSeed, admin, js, server, uri
}

func daemonGrantServerLogs(t *testing.T, server *testnats.ContainerServer) string {
	t.Helper()
	text, err := server.Logs()
	if err != nil {
		t.Fatalf("read the server log: %v", err)
	}
	return text
}

func matchingLogLine(text string, terms ...string) string {
	for _, line := range strings.Split(text, "\n") {
		if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(line, term) }) {
			continue
		}
		return line
	}
	return ""
}
