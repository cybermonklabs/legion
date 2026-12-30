package daemon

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
	dispatchGrantConsumer     = "legion-go-CAPTURE-dispatch"
	githubGrantConsumer       = "legion-go-CAPTURE-github"
	wakeGrantConsumer         = "legion-go-CAPTURE-wake"
	keptGrantConsumer         = "legion-go-CAPTURE-kept"
	wakeGrantSubject          = "notifications.legion.wake"
	keptGrantSubject          = "notifications.envoy.kept.daemon.CAPTURE.legion-capture-capture-90-architect"
	earlierGrantConsumer      = "legion-go-CAPTURE-dispatch-server"
	earlierDeleteGrantSubject = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + earlierGrantConsumer
	githubDeleteGrantSubject  = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + githubGrantConsumer
)

func withoutEarlierDelete(lines []string) []string {
	return slices.DeleteFunc(lines, func(line string) bool {
		return strings.Contains(line, earlierDeleteGrantSubject) || strings.Contains(line, githubDeleteGrantSubject)
	})
}

func TestDaemonPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	testdb.RequireUnderBazel(t)
	run, wait := subtestsAtOnce(t)
	run("the daemon restarts, reads its consumers' lag, acknowledges Dispatch, the listener's wake and a stored notice, and receives exceptions", func(t *testing.T) {
		grant := natsgrant.Daemon()
		daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, testnats.Release, grant)
		stream := createDaemonNotificationStream(t, js)
		consumers := []string{dispatchGrantConsumer, wakeGrantConsumer, keptGrantConsumer}

		first := connectDaemonGrant(t, uri, daemonSeed, &syncBuffer{})
		for _, name := range consumers {
			if _, err := stream.Consumer(t.Context(), name); err != nil {
				t.Fatalf("the first daemon creates %s: %v", name, err)
			}
		}
		if _, err := stream.Consumer(t.Context(), githubGrantConsumer); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("the retired GitHub durable on first boot: %v, want no such consumer", err)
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
		publishDaemonGrantEnvelope(t, js, wakeGrantSubject, "envoy", "listener-wake-grant",
			fmt.Sprintf(`{"kind":%q,"session":"session-grant","at":%d}`, intake.ListenerWakeAgent, time.Now().UnixMilli()))
		notice := expiredNotice()
		if _, err := js.PublishMsg(t.Context(), &nats.Msg{Subject: keptGrantSubject,
			Header: nats.Header{jetstream.MsgIDHeader: []string{notice.id}}, Data: []byte(notice.stored)}); err != nil {
			t.Fatalf("publish the stored notice: %v", err)
		}
		for _, name := range consumers {
			awaitWaiting(t, stream, name, 1)
		}
		lags := restarted.consumers.Lag(t.Context())
		if len(lags) != len(consumers) {
			t.Fatalf("lag under the daemon grant = %+v, want each of the three consumers", lags)
		}
		requireDaemonGrantLag(t, lags)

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
			t.Fatalf("the daemon logged a permission refusal other than deletes of retired consumers:\n%s", strings.Join(lines, "\n"))
		}
		serverLog := daemonGrantServerLogs(t, server)
		if lines := withoutEarlierDelete(slices.Concat(linesNaming(serverLog, "Publish Violation"), linesNaming(serverLog, "Subscription Violation"))); len(lines) > 0 {
			t.Fatalf("the server refused a permission other than deletes of retired consumers:\n%s", strings.Join(lines, "\n"))
		}
		for _, subject := range []string{earlierDeleteGrantSubject, githubDeleteGrantSubject} {
			if matchingLogLine(logs.String(), "level=WARN", "an earlier release's durable consumer's delete was not answered in time", subject) == "" {
				t.Fatalf("the daemon logged no warning for its refused delete of %s:\n%s", subject, logs.String())
			}
		}
		t.Log("the restarted daemon read lag, NAKed and acknowledged each of the three current durables, received a role-lane exception, and logged the refused deletes")
	})

	run("without the dispatch consumer-create permission, the daemon and server report it", func(t *testing.T) {
		const removed = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>"
		grant := natsgrant.Daemon()
		held := len(grant.Publish)
		grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool { return subject == removed })
		if len(grant.Publish) != held-1 {
			t.Fatalf("the daemon grant does not contain %s: %v", removed, grant.Publish)
		}

		daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, testnats.Release, grant)
		createDaemonNotificationStream(t, js)
		admin.Close()

		logs := &syncBuffer{}
		cfg := daemonGrantConfig(uri)
		w := grantWorkflow(t, logs)
		denied := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + dispatchGrantConsumer
		daemonLine, err := connectRefused(t, logs, denied, func(attempt context.Context) error {
			return w.connect(attempt, cfg, natsConnection{seed: daemonSeed})
		})
		if err == nil {
			t.Fatal("the daemon connected without the dispatch consumer-create permission")
		}
		if daemonLine == "" {
			t.Fatalf("the daemon logged no refusal of %s; its connect failed: %v", denied, err)
		}

		var serverLine string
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

	run("on fresh names the same grant creates, makes again, reads and acknowledges the daemon's fresh consumers, and the daemon deletes none of them", func(t *testing.T) {
		grant := natsgrant.Daemon()
		daemonSeed, _, js, server, uri := startDaemonGrantServer(t, testnats.Release, grant)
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
		gone := current(wakeGrantConsumer)
		first.closeNATS()
		if err := stream.DeleteConsumer(t.Context(), gone); err != nil {
			t.Fatalf("delete %s as the operator: %v", gone, err)
		}

		restarted := grantRuntime(t, first.pool, logs)
		if err := restarted.connect(t.Context(), cfg, natsConnection{seed: daemonSeed}); err != nil {
			t.Fatalf("connect the restarted daemon on fresh names: %v", err)
		}
		defer restarted.closeNATS()
		currents := []string{current(dispatchGrantConsumer), current(wakeGrantConsumer), current(keptGrantConsumer)}
		if currents[1] == gone {
			t.Fatalf("the restarted daemon selected %s, the consumer deleted outside it, want another fresh name", gone)
		}
		for _, name := range []string{dispatchGrantConsumer, githubGrantConsumer, wakeGrantConsumer, keptGrantConsumer} {
			if _, err := stream.Consumer(t.Context(), name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
				t.Fatalf("the fixed name %s on fresh names: %v, want no such consumer", name, err)
			}
		}

		publishDaemonGrantFixture(t, js, grantDispatchFixture)
		publishDaemonGrantEnvelope(t, js, wakeGrantSubject, "envoy", "listener-wake-fresh-grant",
			fmt.Sprintf(`{"kind":%q,"session":"session-fresh-grant","at":%d}`, intake.ListenerWakeAgent, time.Now().UnixMilli()))
		notice := expiredNotice()
		if _, err := js.PublishMsg(t.Context(), &nats.Msg{Subject: keptGrantSubject,
			Header: nats.Header{jetstream.MsgIDHeader: []string{notice.id}}, Data: []byte(notice.stored)}); err != nil {
			t.Fatalf("publish the stored notice: %v", err)
		}
		for _, name := range currents {
			awaitWaiting(t, stream, name, 1)
		}
		lags := restarted.consumers.Lag(t.Context())
		if len(lags) != len(currents) {
			t.Fatalf("lag on fresh names under the daemon grant = %+v, want each of the three consumers", lags)
		}
		requireDaemonGrantLag(t, lags)
		handler := &failFirstOfEachDaemonGrantHandler{}
		stop := runDaemonGrantConsumers(t, restarted, handler)
		defer stop()
		testwait.Eventually(t, "the daemon naking each fresh durable's message once and applying its redelivery", func() bool {
			return handler.redelivered() == len(currents)
		})
		requireDaemonGrantAcknowledged(t, stream, currents...)
		if lines := withoutEarlierDelete(linesNaming(logs.String(), "NATS refused the daemon a permission")); len(lines) > 0 {
			t.Fatalf("the daemon logged a permission refusal on fresh names other than deletes of retired consumers:\n%s", strings.Join(lines, "\n"))
		}
		serverLog := daemonGrantServerLogs(t, server)
		if lines := withoutEarlierDelete(slices.Concat(linesNaming(serverLog, "Publish Violation"), linesNaming(serverLog, "Subscription Violation"))); len(lines) > 0 {
			t.Fatalf("the server refused a permission on fresh names other than deletes of retired consumers:\n%s", strings.Join(lines, "\n"))
		}
		t.Logf("two boots on fresh names created %v and made %s again as %s under the daemon grant", currents, gone, currents[1])
	})

	run("on fresh names without the consumer-create permission, the daemon and server report the generation's create", func(t *testing.T) {
		const removed = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>"
		grant := natsgrant.Daemon()
		held := len(grant.Publish)
		grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool { return subject == removed })
		if len(grant.Publish) != held-1 {
			t.Fatalf("the daemon grant does not contain %s: %v", removed, grant.Publish)
		}
		daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, testnats.Release, grant)
		createDaemonNotificationStream(t, js)
		admin.Close()
		cfg := daemonGrantConfig(uri)
		cfg.ConsumerNames = consumernames.ModeFresh
		logs := &syncBuffer{}
		w := grantWorkflow(t, logs)
		writeConvertedSentinel(t, w, cfg.Project)
		denied := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + dispatchGrantConsumer + "~"
		daemonLine, err := connectRefused(t, logs, denied, func(attempt context.Context) error {
			return w.connect(attempt, cfg, natsConnection{seed: daemonSeed})
		})
		if err == nil {
			t.Fatal("the daemon connected on fresh names without the consumer-create permission")
		}
		if daemonLine == "" {
			t.Fatalf("the daemon logged no refusal of %s; its connect failed: %v", denied, err)
		}
		var serverLine string
		testwait.Eventually(t, "the server log naming the refused create of a fresh name", func() bool {
			serverLog, err := server.Logs()
			serverLine = matchingLogLine(serverLog, "Publish Violation", denied)
			return err == nil && serverLine != ""
		})
		t.Logf("observed daemon refusal: %s", daemonLine)
		t.Logf("observed server refusal: %s", serverLine)
	})
	run("a refused cache durable keeps on-demand default branch refresh", func(t *testing.T) {
		const cacheCreate = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-CAPTURE-repository-cache.notifications.github.repository_cache"
		seed, _, js, server, uri := startDaemonGrantServer(t, testnats.Release, natsgrant.Daemon(), cacheCreate)
		createDaemonNotificationStream(t, js)
		logs := &syncBuffer{}
		w := grantWorkflow(t, logs)
		github := newRepositoryGitHub(t, "main")
		now := time.Now()
		w.defaultBranches = newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, func() time.Time { return now })
		if err := w.connect(t.Context(), daemonGrantConfig(uri), natsConnection{seed: seed}); err != nil {
			t.Fatalf("connect with the cache consumer create denied: %v", err)
		}
		testwait.Eventually(t, "the server refusing the repository cache consumer", func() bool {
			return matchingLogLine(daemonGrantServerLogs(t, server), "Publish Violation", cacheCreate) != ""
		})
		testwait.Eventually(t, "the daemon reporting unverified cache catch-up", func() bool {
			return matchingLogLine(logs.String(), "level=WARN", "repository cache catch-up unverified", "open repository cache durable") != ""
		})
		repo := ghrepo.MustParse("acme/widgets")
		expect := func(want string) {
			t.Helper()
			got, err := w.defaultBranches.Named(t.Context(), repo)
			if err != nil || got.DefaultBranch != want {
				t.Fatalf("named default branch = %q, %v; want %q", got.DefaultBranch, err, want)
			}
		}
		expect("main")
		github.mu.Lock()
		github.defaultBranch = "trunk"
		github.mu.Unlock()
		now = now.Add(23 * time.Hour)
		expect("main")
		now = now.Add(time.Hour)
		expect("trunk")
		if got := github.reads.Load(); got != 2 {
			t.Fatalf("GitHub metadata reads = %d, want two", got)
		}
	})
	wait()
}

func TestEveryConnectionOfAFreshDaemonDialsAsItsOwn(t *testing.T) {
	t.Parallel()
	daemonSeed, admin, js, _, uri := startDaemonGrantServer(t, testnats.Release, natsgrant.Daemon())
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
	heardMu.Lock()
	dialled := slices.Clone(heard)
	heardMu.Unlock()
	if own := natsauth.ConnectionName("legion-daemon "+cfg.Project, cfg.Revision); !slices.Contains(dialled, own) {
		t.Fatalf("the one dial heard %v, want the daemon's own connection %q among them", dialled, own)
	}
	for _, logical := range []string{dispatchGrantConsumer, wakeGrantConsumer, keptGrantConsumer} {
		generation := regexp.MustCompile("^" + regexp.QuoteMeta(logical) + "/[0-9A-Za-z]{22} legion@" + cfg.Revision + "$")
		if !slices.ContainsFunc(dialled, generation.MatchString) {
			t.Errorf("the one dial heard %v, want a generation connection of %s ending in the build token: it was dialled apart from the daemon's dial, or named with no build", dialled, logical)
		}
	}
	admin.Close()
	path.Cut()
	const lost, want = "NATS connection lost", 4
	testwait.Eventually(t, fmt.Sprintf("%d connections logging their loss through the daemon's events", want), func() bool {
		return strings.Count(logs.String(), lost) >= want
	})
	if got := strings.Count(logs.String(), lost); got != want {
		t.Fatalf("%d connections logged %q, want %d: the daemon's own and one generation of each durable:\n%s", got, lost, want, logs.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestEachFreshGenerationsConnectionIsWatchedForItsReconnect(t *testing.T) {
	t.Parallel()
	daemonSeed, admin, js, _, uri := startDaemonGrantServer(t, testnats.Release, natsgrant.Daemon())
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
	admin.Close()
	path.Cut()
	logicals := []string{dispatchGrantConsumer, wakeGrantConsumer, keptGrantConsumer}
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

func grantWorkflow(t *testing.T, logs *syncBuffer) *workflowRuntime {
	t.Helper()
	w := grantRuntime(t, isolatedOutboxPool(t), logs)
	t.Cleanup(w.closeNATS)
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

const grantDispatchFixture = "../intake/testdata/dispatch/issue-updated.json"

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

func connectRefused(t *testing.T, logs *syncBuffer, denied string, connect func(context.Context) error) (string, error) {
	t.Helper()
	attempt, pass, cancel := testwait.StandInDeadline(testwait.Context(t))
	var err error
	returned := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the refused connect to return during cleanup", returned)
	})
	go func() {
		defer close(returned)
		err = connect(attempt)
	}()
	refusal := func() string { return matchingLogLine(logs.String(), "NATS refused the daemon a permission", denied) }
	var line string
	testwait.Eventually(t, "the daemon log naming NATS's refusal of "+denied+", or the connect's return", func() bool {
		if line = refusal(); line != "" {
			return true
		}
		select {
		case <-returned:
			return true
		default:
			return false
		}
	})
	pass(nil)
	testwait.Receive(t, "the refused connect to return once its attempt's deadline passed", returned)
	if line == "" {
		line = refusal()
	}
	return line, err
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

func requireDaemonGrantLag(t *testing.T, lags []intake.ConsumerLag) {
	t.Helper()
	for _, lag := range lags {
		first, unavailable := lag.Name == dispatchGrantConsumer, intake.OldestNotHeld
		if first {
			unavailable = ""
		}
		if lag.Waiting != 1 || lag.OldestAt.IsZero() == first || lag.Unavailable != unavailable {
			t.Fatalf("lag of %s under the daemon grant = %+v, want its one event waiting, with its time for %s, whose event is the stream's first, and %q for the others",
				lag.Name, lag, dispatchGrantConsumer, intake.OldestNotHeld)
		}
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

func startDaemonGrantServer(t *testing.T, release string, grant natsgrant.Permissions, publishDeny ...string) (string, *nats.Conn, jetstream.JetStream, *testnats.ReleaseServer, string) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		binary := "TESTNATS_SERVER_" + strings.ReplaceAll(release, ".", "_")
		if os.Getenv(binary) == "" {
			t.Fatalf("Bazel grant tests need the declared nats_servers tool to set %s", binary)
		}
	}
	daemonSeed, daemonPublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	server, uri := testnats.StartRelease(t, release,
		testnats.NkeyUser{Public: daemonPublic, Permissions: daemonGrantPermissions(t, grant, publishDeny)},
		testnats.NkeyUser{Public: adminPublic})
	admin, err := natsauth.Connect([]string{uri}, adminSeed, t.Name()+" admin", nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect the admin user: %v", err)
	}
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatalf("open JetStream as the admin user: %v", err)
	}
	return daemonSeed, admin, js, server, uri
}

func daemonGrantPermissions(t *testing.T, grant natsgrant.Permissions, publishDeny []string) string {
	t.Helper()
	var permissions strings.Builder
	encoder := json.NewEncoder(&permissions)
	encoder.SetEscapeHTML(false)
	permissionsByAction := map[string]map[string][]string{
		"publish":   {"allow": grant.Publish},
		"subscribe": {"allow": grant.Subscribe},
	}
	if len(publishDeny) != 0 {
		permissionsByAction["publish"]["deny"] = publishDeny
	}
	if err := encoder.Encode(permissionsByAction); err != nil {
		t.Fatalf("encode the daemon permissions: %v", err)
	}
	return strings.TrimSpace(permissions.String())
}

func daemonGrantServerLogs(t *testing.T, server *testnats.ReleaseServer) string {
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
