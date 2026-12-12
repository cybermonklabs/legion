package daemon

//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestDaemonPermissionsOnRealServers publishes one of the notices internal/bus's TestWriteTheKeptDaemonNoticeFixture writes (storedNoticeNamed)

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsimages"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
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
// daemon logs it at warn and starts. Each of the four durables has one message published to it,
// a stored notice of the producer-written fixture on the fourth: each waits, Lag reads each one's
// one message, and each is naked once, delivered again and acknowledged.
func TestDaemonPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	for _, image := range testnatsimages.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Run("the daemon restarts, reads its consumers' lag, acknowledges Dispatch, GitHub, the listener's wake and a stored notice, and receives exceptions", func(t *testing.T) {
				grant := natsgrant.Daemon()
				daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, image.Ref, grant)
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
				restarted := connectDaemonGrant(t, uri, daemonSeed, logs)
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
				const removed = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>"
				grant := natsgrant.Daemon()
				held := len(grant.Publish)
				grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool { return subject == removed })
				if len(grant.Publish) != held-1 {
					t.Fatalf("the daemon grant does not contain %s: %v", removed, grant.Publish)
				}

				daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, image.Ref, grant)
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
					serverLog, serverLogErr = server.Logs(context.Background())
					serverLine = matchingLogLine(serverLog, "Publish Violation", denied)
					return serverLine != ""
				})
				if serverLogErr != nil {
					t.Fatalf("read the server log: %v", serverLogErr)
				}
				t.Logf("observed daemon refusal: %s", daemonLine)
				t.Logf("observed server refusal: %s", serverLine)
			})
		})
	}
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
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("sjawhar/legion"))
	github := newNamedGitHub(t, map[string]string{"sjawhar/legion": "sjawhar/legion@main"})
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: projectRecords{Store: record.NewStore(), project: "CAPTURE"},
		repositories: repos, defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now), log: grantLogger(logs),
		dispatch: newGrantDispatch(t)}
	if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.PutIssue(ctx, tx, record.Issue{Key: "CAPTURE-90", Tree: "CAPTURE-90", Project: "CAPTURE", Title: "a tree on sjawhar/legion",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"})
	}); err != nil {
		t.Fatalf("record the tree whose repository GitHub intake hears: %v", err)
	}
	return w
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
		if err := <-done; err != nil {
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
// wait, and each read in it, is bounded by the row's hang guard alone (testwait.Remaining), never
// by a span of its own. A count past n is a message from outside the row, and fails at once, and so
// does a read that fails. It is a copy of internal/intake's awaitWaiting and ConsumerWaiting
// (consumer_lag_test.go), which this package's tests cannot import: keep the two in step.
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

func startDaemonGrantServer(t *testing.T, image string, grant natsgrant.Permissions) (string, *nats.Conn, jetstream.JetStream, *testnats.Container, string) {
	t.Helper()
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
	server, uri := testnats.StartNkeyAuthorizedUsers(t, image,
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

func daemonGrantServerLogs(t *testing.T, server *testnats.Container) string {
	t.Helper()
	text, err := server.Logs(context.Background())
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
