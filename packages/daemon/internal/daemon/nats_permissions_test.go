package daemon

//ci:reads packages/daemon/internal/intake/testdata/dispatch/issue-updated.json TestDaemonPermissionsOnRealServers
//ci:reads packages/daemon/internal/intake/testdata/github/pr-opened.json TestDaemonPermissionsOnRealServers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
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

// unsubscribeAll ends each subscription.
func unsubscribeAll(subscriptions []*nats.Subscription) {
	for _, sub := range subscriptions {
		_ = sub.Unsubscribe()
	}
}

const earlierDeleteSubjectPrefix = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."

func earlierDeleteSubjects(project string) []string {
	names := natsgrant.DaemonEarlierConsumers(project)
	for i, name := range names {
		names[i] = earlierDeleteSubjectPrefix + name
	}
	return names
}

func withoutEarlierDeletes(lines, subjects []string) []string {
	return slices.DeleteFunc(lines, func(line string) bool {
		return slices.ContainsFunc(subjects, func(subject string) bool {
			return strings.Contains(line, "operation=publish subject="+subject+" ") ||
				strings.Contains(line, `Publish Violation - Subject "`+subject+`"`)
		})
	})
}

// TestDaemonPermissionsOnRealServers runs the daemon against a real NATS server as the static user
// a hub renders for one project's daemon, holding the hub's grant of that project
// (natsgrant.DaemonOfProject of CAPTURE, the project daemonGrantConfig names), and proves R3 of
// dispatch://INFRA-6846: under it the daemon opens its table's consumers, reads their lag,
// acknowledges an event on each consumer one reaches and deletes its earlier consumer with no
// permission refused, and the server refuses every request on any other consumer. Each subtest runs
// on each kind of server daemonGrantServerKinds starts: a container of each image of
// testnatsimages.Images, which needs Docker (CI's daemon-go job), and in-process, testnatscallout's
// hub with the daemon as a static user beside its admin, which runs where Docker does not.
//
//   - The daemon restarts, deletes its earlier consumer, reads its consumers' lag, acknowledges an
//     event on each consumer one reaches, and receives exceptions: the admin makes the project's
//     earlier consumer (natsgrant.DaemonEarlierConsumers) before the first start, which opens each
//     consumer of the table on its one filter, deletes the earlier one and logs that it did; the
//     restart reads each consumer's lag, receives a role-lane exception, and its intake naks one
//     delivery and acknowledges every event; and neither the daemon's logs nor the server's name a
//     refusal.
//   - The grant refuses every other consumer (requireTheGrantRefusesEveryOtherConsumer): once the
//     daemon has opened its table, the daemon's user, on a seed connection of its own, creates,
//     inspects, fetches from, acknowledges and deletes consumers of other names, a push consumer
//     and another project's table and earlier consumers among them, creates its own Dispatch
//     consumer on another filter, and creates consumers with no filter in the subject or no name.
//     The server refuses each request: its log names the subject in a Publish Violation, the
//     daemon's log names it in a refusal line, and the admin reads the stream and the consumer the
//     request names as they were. Row 4b is nats-server's half of the filter rule: a create on the
//     subject the grant allows whose body names another filter passes the grant, is answered
//     10131, and leaves the consumer's filter as it was.
//   - Without the Dispatch consumer's create, the daemon and the server report it: with the create
//     of the daemon's Dispatch consumer on its filter taken out of the grant, the daemon's connect
//     fails, and both logs name the refused subject.
func TestDaemonPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	project := daemonGrantConfig("").Project
	table := daemonGrantConsumers(t, project)
	grant, err := natsgrant.DaemonOfProject(project)
	if err != nil {
		t.Fatalf("the hub's grant of %s: %v", project, err)
	}
	wake := slices.IndexFunc(table, func(row natsgrant.DaemonConsumer) bool { return !row.Private && strings.HasSuffix(row.Name, "-wake") })
	if wake < 0 {
		t.Fatal("the consumer table has no public wake row")
	}
	wakeSubject := table[wake].Filter
	dispatch := publicDispatchConsumer(t, table)
	for _, kind := range daemonGrantServerKinds() {
		t.Run(kind.name, func(t *testing.T) {
			t.Run("the daemon restarts, deletes its earlier consumer, reads its consumers' lag, acknowledges an event on each consumer one reaches, and receives exceptions", func(t *testing.T) {
				server := kind.start(t, grant)
				stream := createDaemonNotificationStream(t, server.js)
				earlier := natsgrant.DaemonEarlierConsumers(project)
				createEarlierConsumers(t, stream, earlier)

				firstLogs := &syncBuffer{}
				first := connectDaemonGrant(t, server.url, server.seed, firstLogs)
				for _, row := range table {
					consumer, err := stream.Consumer(t.Context(), row.Name)
					if err != nil {
						t.Fatalf("the first daemon creates %s: %v", row.Name, err)
					}
					cfg := consumer.CachedInfo().Config
					if cfg.FilterSubject != row.Filter || len(cfg.FilterSubjects) != 0 {
						t.Fatalf("%s filters %q and %q, want only %s", row.Name, cfg.FilterSubject, cfg.FilterSubjects, row.Filter)
					}
				}
				for _, name := range earlier {
					if _, err := stream.Consumer(t.Context(), name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
						t.Fatalf("after the first start the admin reads the earlier consumer %s with error %v, want it deleted", name, err)
					}
					if matchingLogLine(firstLogs.String(), "level=INFO", "an earlier release's durable consumer is deleted", "consumer="+name) == "" {
						t.Fatalf("the first start logged no line saying it deleted %s:\n%s", name, firstLogs)
					}
				}
				first.closeNATS()

				logs := &syncBuffer{}
				restarted := connectDaemonGrant(t, server.url, server.seed, logs)
				defer restarted.closeNATS()
				conn := restarted.conn.Load()

				exception := make(chan []byte, 1)
				subscriptions, err := natsauth.SubscribeRoleExceptions(conn, project, restarted.serviceToken,
					func(data []byte) { exception <- append([]byte(nil), data...) })
				if err != nil {
					t.Fatalf("subscribe to role-lane exceptions: %v", err)
				}
				defer unsubscribeAll(subscriptions)
				if err := conn.Flush(); err != nil {
					t.Fatalf("flush the exceptions subscription: %v", err)
				}

				issueSubject := publishDaemonGrantFixture(t, server.js, "../intake/testdata/dispatch/issue-updated.json")
				githubSubject := publishDaemonGrantFixture(t, server.js, "../intake/testdata/github/pr-opened.json")
				publishDaemonGrantEnvelope(t, server.js, wakeSubject, "envoy", "listener-wake-grant",
					fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli()))
				// Before the consumers run, each matching consumer has one event waiting.
				// The state's lag read uses consumer info. The server has processed no acknowledgement for these
				// consumers yet. The server counts each event for its consumer only after it
				// acknowledges the publish, so awaitWaiting waits for that count.
				var published []string
				for _, row := range table {
					if row.Holds(issueSubject) || row.Holds(githubSubject) || row.Holds(wakeSubject) {
						published = append(published, row.Name)
						awaitWaiting(t, stream, row.Name, 1)
					}
				}
				lags := restarted.consumers.Lag(t.Context())
				if len(lags) != len(table) {
					t.Fatalf("Lag returned %d rows, want %d", len(lags), len(table))
				}
				for i, lag := range lags {
					if lag.Name != table[i].Name {
						t.Fatalf("Lag row %d names %s, want %s", i, lag.Name, table[i].Name)
					}
					if !slices.Contains(published, lag.Name) {
						if lag.Waiting != 0 || lag.Unavailable != "" {
							t.Fatalf("lag of %s under the daemon grant = %+v, want nothing waiting and nothing unavailable", lag.Name, lag)
						}
						continue
					}
					if lag.Waiting != 1 || !lag.OldestAt.IsZero() || lag.Unavailable != "" {
						t.Fatalf("lag of %s under the daemon grant = %+v, want one event waiting, last acknowledgement unknown, and nothing unavailable", lag.Name, lag)
					}
				}

				handler := &failFirstDaemonGrantHandler{}
				stop := runDaemonGrantConsumers(t, restarted, handler)
				defer stop()

				if err := server.admin.Publish("notifications.envoy.exceptions.notifications.role.example", []byte("retry this notice")); err != nil {
					t.Fatalf("publish the role-lane exception: %v", err)
				}
				if err := server.admin.Flush(); err != nil {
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
				testwait.Eventually(t, "the daemon naking one delivery and applying its redelivery with every event type", func() bool {
					return handler.calls.Load() >= 4
				})
				requireDaemonGrantAcknowledged(t, stream, published...)
				for _, daemon := range []struct {
					start string
					logs  *syncBuffer
				}{{"first", firstLogs}, {"restarted", logs}} {
					if lines := linesNaming(daemon.logs.String(), "NATS refused the daemon a permission"); len(lines) > 0 {
						t.Fatalf("the %s daemon logged a permission refusal:\n%s", daemon.start, strings.Join(lines, "\n"))
					}
				}
				serverLog := server.log()
				if lines := slices.Concat(linesNaming(serverLog, "Publish Violation"), linesNaming(serverLog, "Subscription Violation")); len(lines) > 0 {
					t.Fatalf("the server refused the daemon a permission:\n%s", strings.Join(lines, "\n"))
				}
				t.Log("the first start opened the consumer table and deleted the earlier consumer; the restarted daemon read its lag, acknowledged every published event and received the role exception; no permission was refused")
			})

			t.Run("the grant refuses every other consumer", func(t *testing.T) {
				requireTheGrantRefusesEveryOtherConsumer(t, kind.start(t, grant), table)
			})

			t.Run("without the Dispatch consumer's create, the daemon and the server report it", func(t *testing.T) {
				removed := consumerAPI("CREATE", dispatch.Name) + "." + dispatch.Filter
				narrowed := natsgrant.Permissions{
					Publish:   slices.DeleteFunc(slices.Clone(grant.Publish), func(subject string) bool { return subject == removed }),
					Subscribe: grant.Subscribe,
				}
				if len(narrowed.Publish) != len(grant.Publish)-1 {
					t.Fatalf("the daemon grant does not contain %s once: %v", removed, grant.Publish)
				}

				server := kind.start(t, narrowed)
				createDaemonNotificationStream(t, server.js)

				logs := &syncBuffer{}
				cfg := daemonGrantConfig(server.url)
				attempt, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				w := grantWorkflow(t, logs)
				if err := w.connect(attempt, cfg, natsConnection{seed: server.seed}); err == nil {
					t.Fatal("the daemon connected without its Dispatch consumer's create")
				}

				var daemonLine, serverLine string
				testwait.Eventually(t, "the daemon log naming the refused create", func() bool {
					daemonLine = matchingLogLine(logs.String(), "NATS refused the daemon a permission", "subject="+removed+" ")
					return daemonLine != ""
				})
				testwait.Eventually(t, "the server log naming the refused create", func() bool {
					serverLine = matchingLogLine(server.log(), "Publish Violation", fmt.Sprintf("Subject %q", removed))
					return serverLine != ""
				})
				t.Logf("observed daemon refusal: %s", daemonLine)
				t.Logf("observed server refusal: %s", serverLine)
			})
		})
	}
}

// publicDispatchConsumer is the consumer of table that reads Dispatch's public issue events.
func publicDispatchConsumer(t *testing.T, table []natsgrant.DaemonConsumer) natsgrant.DaemonConsumer {
	t.Helper()
	i := slices.IndexFunc(table, func(row natsgrant.DaemonConsumer) bool { return row.Dispatch && !row.Private })
	if i < 0 {
		t.Fatalf("the consumer table %+v has no public Dispatch consumer", table)
	}
	return table[i]
}

// earlierConsumerFilter is the filter of the durable an earlier release opened on Dispatch's
// server.started announcement (natsgrant.DaemonEarlierConsumers).
const earlierConsumerFilter = "notifications.dispatch.server.started"

// createEarlierConsumers makes, as the admin, each of names as a durable an earlier release
// opened.
func createEarlierConsumers(t *testing.T, stream jetstream.Stream, names []string) {
	t.Helper()
	for _, name := range names {
		if _, err := stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{
			Durable: name, FilterSubject: earlierConsumerFilter, AckPolicy: jetstream.AckExplicitPolicy,
		}); err != nil {
			t.Fatalf("create the earlier consumer %s: %v", name, err)
		}
	}
}

// daemonGrantConsumers reads the consumer table for the daemon's configured project.
func daemonGrantConsumers(t *testing.T, project string) []natsgrant.DaemonConsumer {
	t.Helper()
	table, err := natsgrant.DaemonConsumers(project)
	if err != nil {
		t.Fatal(err)
	}
	return table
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
// Dispatch fixture's todo issue reads it.
func grantWorkflow(t *testing.T, logs *syncBuffer) *workflowRuntime {
	t.Helper()
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("sjawhar/legion"))
	github := newNamedGitHub(t, map[string]string{"sjawhar/legion": "sjawhar/legion@main"})
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: projectRecords{Store: record.NewStore(), project: "CAPTURE"},
		repositories: repos, defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now), log: grantLogger(logs)}
	if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.PutIssue(ctx, tx, record.Issue{Key: "CAPTURE-90", Tree: "CAPTURE-90", Project: "CAPTURE", Title: "a tree on sjawhar/legion",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"})
	}); err != nil {
		t.Fatalf("record the tree whose repository GitHub intake hears: %v", err)
	}
	return w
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

type failFirstDaemonGrantHandler struct{ calls atomic.Int32 }

func (h *failFirstDaemonGrantHandler) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	if h.calls.Add(1) == 1 {
		return intake.Result{}, errors.New("exercise the daemon consumer's NAK path")
	}
	return intake.Result{}, nil
}

func publishDaemonGrantFixture(t *testing.T, js jetstream.JetStream, path string) string {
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
	return envelope.Topic
}

// publishDaemonGrantEnvelope publishes an Envoy envelope from source on subject, eventID its id
// and payload its payload: the listener's wake report, which no captured fixture carries. Each
// subject's decoder refuses an envelope from another source, so the caller names the one its
// subject takes.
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

// daemonGrantServer is the NATS server one subtest of TestDaemonPermissionsOnRealServers runs on,
// whose static user for the daemon holds the subtest's grant: its client URL; the seed of the
// daemon's user; the admin's connection, a user that may publish and subscribe to every subject,
// with which the subtest makes the stream and the consumers and reads them, closed when the subtest
// ends, and the admin's JetStream; and log, which reads everything the server has logged so far,
// where nats-server logs each publish a grant refuses as a Publish Violation naming its subject.
type daemonGrantServer struct {
	url, seed string
	admin     *nats.Conn
	js        jetstream.JetStream
	log       func() string
}

// daemonGrantServerKind is one kind of server each subtest of TestDaemonPermissionsOnRealServers
// runs on: name is the name of the subtest that holds that kind's subtests, and start starts a
// server of that kind for the subtest t, with the daemon's user holding grant.
type daemonGrantServerKind struct {
	name  string
	start func(t *testing.T, grant natsgrant.Permissions) daemonGrantServer
}

// daemonGrantServerKinds is each kind of server TestDaemonPermissionsOnRealServers runs on: a
// container of each image of testnatsimages.Images, named as the image is, which needs Docker; and
// in-process, testnatscallout's hub, which runs in the test's own process (startDaemonGrantHub).
func daemonGrantServerKinds() []daemonGrantServerKind {
	kinds := make([]daemonGrantServerKind, 0, len(testnatsimages.Images)+1)
	for _, image := range testnatsimages.Images {
		kinds = append(kinds, daemonGrantServerKind{name: image.Name, start: func(t *testing.T, grant natsgrant.Permissions) daemonGrantServer {
			return startDaemonGrantContainer(t, image.Ref, grant)
		}})
	}
	return append(kinds, daemonGrantServerKind{name: "in-process", start: startDaemonGrantHub})
}

// startDaemonGrantContainer starts a container of image whose nkey users are the daemon, held to
// grant, and the admin, with no permissions and so every subject (testnats.StartNkeyAuthorizedUsers).
func startDaemonGrantContainer(t *testing.T, image string, grant natsgrant.Permissions) daemonGrantServer {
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
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatalf("open JetStream as the admin user: %v", err)
	}
	return daemonGrantServer{url: uri, seed: daemonSeed, admin: admin, js: js, log: func() string { return daemonGrantServerLogs(t, server) }}
}

// startDaemonGrantHub starts testnatscallout's hub in the test's process with the daemon as a
// static user held to grant (testnatscallout.WithStaticUser), beside the hub's admin (Hub.Admin).
// The daemon connects by its seed, which the server admits by its own configuration, so the hub's
// auth service lists no service and is asked about no client: its verifier refuses every token.
// The server's log is the nats-server's own (Hub.ServerLog), which holds its Publish Violation
// lines as a container's log does.
func startDaemonGrantHub(t *testing.T, grant natsgrant.Permissions) daemonGrantServer {
	t.Helper()
	seed, public := testnkeys.User(t)
	hub := testnatscallout.Start(t, "", refuseServiceTokens, testnatscallout.WithStaticUser(public, grant))
	admin := hub.Admin(t)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	return daemonGrantServer{url: hub.URL(), seed: seed, admin: admin, js: js, log: hub.ServerLog}
}

// refuseServiceTokens is the verifier of a hub whose clients are its static users alone: it
// refuses every service token, and no client presents one.
func refuseServiceTokens(context.Context, string) (string, bool, time.Time, time.Time, error) {
	return "", false, time.Time{}, time.Time{}, errors.New("this hub admits its static users alone")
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

// The consumers the admin makes beside the daemon's table in "the grant refuses every other
// consumer": a fourth pull consumer and a push consumer of the daemon's project under names its
// table does not hold, each on the filter of the daemon's own Dispatch consumer, the push consumer
// delivering to grantTestPushDeliver, a subject the admin subscribes outside _INBOX. and outside the
// stream's subjects; and the Dispatch consumer and the earlier consumers of grantTestOtherProject,
// as its daemon would hold them. grantTestEvent is the subject of the one event the three Dispatch
// filters take; earlierConsumerFilter is that of the one the earlier consumers take.
const (
	grantTestFourth       = "legion-go-CAPTURE-fourth"
	grantTestPush         = "legion-go-CAPTURE-push"
	grantTestPushDeliver  = "grant-test.push"
	grantTestOtherProject = "ACME"
	grantTestEvent        = "notifications.dispatch.issue.ACME.ACME-7.issue.updated"
)

// grantTestDescription is the description each create the daemon's user sends gives its consumer,
// which no consumer the admin made carries, so a create NATS let through would change the
// consumer it names.
const grantTestDescription = "made by the daemon"

// consumerCreateFilterMismatch is JetStream's error code for a create whose body names a filter
// other than the one in its subject (nats-server's JSConsumerCreateFilterSubjectMismatchErr, which
// jsConsumerCreateRequest in server/jetstream_api.go answers once the body's stream_name matches
// the subject's stream; a body that names no stream is answered 10056 first).
const consumerCreateFilterMismatch jetstream.ErrorCode = 10131

// requireTheGrantRefusesEveryOtherConsumer is the subtest "the grant refuses every other consumer"
// of TestDaemonPermissionsOnRealServers on server, whose daemon user holds the hub's grant of the
// project whose consumers table lists. The daemon starts once under the grant, so the table's
// consumers exist, and stops. The admin makes the consumers the grantTest constants name and
// stores an event each of them takes, and holds each delivery it takes for an hour unacknowledged,
// so none comes again while the rows read the consumers. The daemon's user then connects by its
// seed on a connection of its own whose events log as the daemon's do (natsauth.LogEvents), not
// through the workflow, so each row sends exactly its request. Every row but 4b requires each of its
// requests refused, and the stream and the consumers the row names unchanged by them
// (refusalRig.requireRefused). After row 6 the admin reads no consumer on the stream but the
// table's, their probes and its own four. Each row reads what the rows before it left, so the first
// row that fails ends the subtest.
func requireTheGrantRefusesEveryOtherConsumer(t *testing.T, server daemonGrantServer, table []natsgrant.DaemonConsumer) {
	stream := createDaemonNotificationStream(t, server.js)
	connectDaemonGrant(t, server.url, server.seed, &syncBuffer{}).closeNATS()
	own := publicDispatchConsumer(t, table)
	other := publicDispatchConsumer(t, daemonGrantConsumers(t, grantTestOtherProject))
	otherEarlier := natsgrant.DaemonEarlierConsumers(grantTestOtherProject)

	pushed, err := server.admin.SubscribeSync(grantTestPushDeliver)
	if err != nil {
		t.Fatalf("subscribe the admin to the push consumer's deliver subject: %v", err)
	}
	if err := server.admin.Flush(); err != nil {
		t.Fatalf("flush the admin's subscription: %v", err)
	}
	for _, config := range []jetstream.ConsumerConfig{
		{Durable: grantTestFourth, FilterSubject: own.Filter, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour},
		{Durable: other.Name, FilterSubject: other.Filter, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour},
	} {
		if _, err := stream.CreateConsumer(t.Context(), config); err != nil {
			t.Fatalf("create the pull consumer %s: %v", config.Durable, err)
		}
	}
	if _, err := server.js.CreatePushConsumer(t.Context(), "ENVOY_NOTIFICATIONS", jetstream.ConsumerConfig{
		Durable: grantTestPush, DeliverSubject: grantTestPushDeliver, FilterSubject: own.Filter,
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour,
	}); err != nil {
		t.Fatalf("create the push consumer %s: %v", grantTestPush, err)
	}
	createEarlierConsumers(t, stream, otherEarlier)
	for _, subject := range []string{grantTestEvent, earlierConsumerFilter} {
		if _, err := server.js.Publish(t.Context(), subject, []byte("an event for the admin's consumers")); err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
	}
	for _, name := range append([]string{grantTestFourth, other.Name}, otherEarlier...) {
		awaitWaiting(t, stream, name, 1)
	}
	pushedDelivery, err := pushed.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the admin receives the push consumer's delivery: %v", err)
	}

	logs := &syncBuffer{}
	daemon, err := natsauth.Connect([]string{server.url}, server.seed, t.Name()+" daemon", natsauth.LogEvents(grantLogger(logs)))
	if err != nil {
		t.Fatalf("connect as the daemon's user by its seed: %v", err)
	}
	t.Cleanup(daemon.Close)
	rig := &refusalRig{server: server, stream: stream, daemon: daemon, logs: logs}
	row := func(name string, check func(t *testing.T)) {
		if !t.Run(name, check) {
			t.FailNow()
		}
	}
	// create is the create of config's consumer with filter in its subject, its body naming
	// grantTestDescription.
	create := func(t *testing.T, filter string, config jetstream.ConsumerConfig) daemonRequest {
		config.Description = grantTestDescription
		return daemonRequest{subject: consumerAPI("CREATE", config.Durable) + "." + filter, body: consumerCreateBody(t, config)}
	}
	three := []string{grantTestFourth, grantTestPush, other.Name}

	row("1. the create of "+grantTestFourth+" on its filter", func(t *testing.T) {
		rig.requireRefused(t, []string{grantTestFourth},
			create(t, own.Filter, jetstream.ConsumerConfig{Durable: grantTestFourth, FilterSubject: own.Filter}))
	})
	row("2. the create of the push consumer "+grantTestPush+" with its deliver subject", func(t *testing.T) {
		rig.requireRefused(t, []string{grantTestPush},
			create(t, own.Filter, jetstream.ConsumerConfig{Durable: grantTestPush, DeliverSubject: grantTestPushDeliver, FilterSubject: own.Filter}))
	})
	row("3. the create of another project's "+other.Name+" on its filter", func(t *testing.T) {
		rig.requireRefused(t, []string{other.Name},
			create(t, other.Filter, jetstream.ConsumerConfig{Durable: other.Name, FilterSubject: other.Filter}))
	})
	row("4. the create of the daemon's own "+own.Name+" on another filter", func(t *testing.T) {
		rig.requireRefused(t, []string{own.Name},
			create(t, "notifications.>", jetstream.ConsumerConfig{Durable: own.Name, FilterSubject: "notifications.>"}))
	})
	row("4b. the create of "+own.Name+" on the subject the grant allows, whose body names another filter, is answered 10131", func(t *testing.T) {
		request := create(t, own.Filter, jetstream.ConsumerConfig{Durable: own.Name, FilterSubject: "notifications.>"})
		before := rig.reading(t, []string{own.Name})
		answer, serverLine, daemonLine := rig.send(t, request.subject, request.body)
		if answer == nil {
			t.Fatalf("the server refused %s, which the grant allows:\n%s\n%s", request.subject, serverLine, daemonLine)
		}
		var response struct {
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(answer.Data, &response); err != nil {
			t.Fatalf("read JetStream's answer %q: %v", answer.Data, err)
		}
		if response.Error == nil || response.Error.ErrorCode != consumerCreateFilterMismatch {
			t.Fatalf("JetStream answered the create on %s whose body filters notifications.> with %s, want error %d", request.subject, answer.Data, consumerCreateFilterMismatch)
		}
		if after := rig.reading(t, []string{own.Name}); after != before {
			t.Fatalf("the admin read %s as\n%s\nbefore the create and as\n%s\nafter it, want it unchanged", own.Name, before, after)
		}
		if info, _ := adminConsumerInfo(t, server.admin, own.Name); info.Config.FilterSubject != own.Filter {
			t.Fatalf("after the create the admin reads %s filtering %q, want %s", own.Name, info.Config.FilterSubject, own.Filter)
		}
		if line := matchingLogLine(server.log(), "Publish Violation", fmt.Sprintf("Subject %q", request.subject)); line != "" {
			t.Fatalf("the server logged a Publish Violation for %s, which the grant allows: %s", request.subject, line)
		}
		if line := matchingLogLine(logs.String(), "NATS refused the daemon a permission", "subject="+request.subject+" "); line != "" {
			t.Fatalf("the daemon logged a refusal of %s, which the grant allows: %s", request.subject, line)
		}
		t.Logf("JetStream answered %s: %s", request.subject, answer.Data)
	})
	row("5. the create of "+grantTestFourth+" with no filter in its subject, and its durable create", func(t *testing.T) {
		body := consumerCreateBody(t, jetstream.ConsumerConfig{Durable: grantTestFourth, FilterSubject: own.Filter, Description: grantTestDescription})
		rig.requireRefused(t, []string{grantTestFourth},
			daemonRequest{subject: consumerAPI("CREATE", grantTestFourth), body: body},
			daemonRequest{subject: consumerAPI("DURABLE.CREATE", grantTestFourth), body: body})
	})
	row("6. the create of a consumer with no name", func(t *testing.T) {
		rig.requireRefused(t, nil, daemonRequest{
			subject: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS",
			body:    consumerCreateBody(t, jetstream.ConsumerConfig{FilterSubject: own.Filter, AckPolicy: jetstream.AckNonePolicy, Description: grantTestDescription}),
		})
	})
	row("after rows 1 to 6 the stream holds no consumer but the daemon's table and probes and the admin's four", func(t *testing.T) {
		want := slices.Concat(three, otherEarlier)
		var probes []string
		for _, consumer := range table {
			want = append(want, consumer.Name)
			if consumer.Probe != "" {
				probes = append(probes, consumer.Probe)
			}
		}
		requireStreamConsumers(t, stream, want, probes)
	})
	row("7. the info of "+strings.Join(three, ", "), func(t *testing.T) {
		var requests []daemonRequest
		for _, name := range three {
			requests = append(requests, daemonRequest{subject: consumerAPI("INFO", name)})
		}
		rig.requireRefused(t, three, requests...)
	})
	row("8. a fetch from each of "+strings.Join(three, ", "), func(t *testing.T) {
		var requests []daemonRequest
		for _, name := range three {
			requests = append(requests, daemonRequest{subject: consumerAPI("MSG.NEXT", name), body: []byte(`{"batch":1,"no_wait":true}`)})
		}
		rig.requireRefused(t, three, requests...)
	})
	row("9. the acknowledgement of the delivery each of "+strings.Join(three, ", ")+" made to the admin", func(t *testing.T) {
		acks := []daemonRequest{{subject: pushedDelivery.Reply, body: []byte("+ACK")}}
		for _, name := range []string{grantTestFourth, other.Name} {
			consumer, err := stream.Consumer(t.Context(), name)
			if err != nil {
				t.Fatalf("read the consumer %s as the admin: %v", name, err)
			}
			delivery, err := consumer.Next(jetstream.FetchContext(testwait.Context(t)))
			if err != nil {
				t.Fatalf("the admin takes a delivery of %s: %v", name, err)
			}
			acks = append(acks, daemonRequest{subject: delivery.Reply(), body: []byte("+ACK")})
		}
		rig.requireRefused(t, three, acks...)
		for _, name := range three {
			if info, _ := adminConsumerInfo(t, server.admin, name); info.NumAckPending != 1 {
				t.Fatalf("after the daemon's acknowledgements the admin reads %s with %d deliveries awaiting acknowledgement, want 1", name, info.NumAckPending)
			}
		}
	})
	deleted := slices.Concat(otherEarlier, []string{other.Name, own.Name})
	row("10. the delete of "+strings.Join(deleted, ", "), func(t *testing.T) {
		var requests []daemonRequest
		for _, name := range deleted {
			requests = append(requests, daemonRequest{subject: consumerAPI("DELETE", name)})
		}
		rig.requireRefused(t, deleted, requests...)
	})
}

// refusalRig is what the rows of "the grant refuses every other consumer" share: the server, the
// notification stream as the admin reads it, and the daemon's user on its own seed connection,
// whose events log to logs (natsauth.LogEvents).
type refusalRig struct {
	server daemonGrantServer
	stream jetstream.Stream
	daemon *nats.Conn
	logs   *syncBuffer
}

// daemonRequest is one request a row sends as the daemon's user: its subject and its body.
type daemonRequest struct {
	subject string
	body    []byte
}

// requireRefused sends each of requests (send) and fails t unless the server refused each one,
// naming its subject in both logs, and unless the admin reads the stream and each consumer of names
// after them as it read them before (reading).
func (r *refusalRig) requireRefused(t *testing.T, names []string, requests ...daemonRequest) {
	t.Helper()
	before := r.reading(t, names)
	for _, request := range requests {
		answer, serverLine, daemonLine := r.send(t, request.subject, request.body)
		if answer != nil {
			t.Fatalf("the server logged no Publish Violation for %s: it let the daemon's request through, and JetStream answered %q", request.subject, answer.Data)
		}
		t.Logf("refused %s\n  server: %s\n  daemon: %s", request.subject, serverLine, daemonLine)
	}
	if after := r.reading(t, names); after != before {
		t.Fatalf("the admin read the stream and %q as\n%s\nbefore the refused requests and as\n%s\nafter them, want them unchanged", names, before, after)
	}
}

// send publishes body on subject as the daemon's user, with a reply subject of its own, and waits
// until NATS has made something of it: JetStream's answer on the reply subject, or the server's log
// naming subject in a Publish Violation and the daemon's naming it in its refusal line. NATS answers
// no request it refuses, so those two lines are a refusal's evidence, and the wait ends on them or
// on the answer, never on a span of its own: the test binary's deadline bounds it (testwait).
func (r *refusalRig) send(t *testing.T, subject string, body []byte) (answer *nats.Msg, serverLine, daemonLine string) {
	t.Helper()
	answers := make(chan *nats.Msg, 1)
	reply := r.daemon.NewInbox()
	sub, err := r.daemon.ChanSubscribe(reply, answers)
	if err != nil {
		t.Fatalf("subscribe the daemon to the reply subject of %s: %v", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := r.daemon.PublishRequest(subject, reply, body); err != nil {
		t.Fatalf("publish %s as the daemon: %v", subject, err)
	}
	if err := r.daemon.Flush(); err != nil {
		t.Fatalf("flush the daemon's %s: %v", subject, err)
	}
	testwait.Eventually(t, "JetStream answering the daemon's "+subject+", or both logs naming its refusal", func() bool {
		select {
		case answer = <-answers:
			return true
		default:
		}
		serverLine = matchingLogLine(r.server.log(), "Publish Violation", fmt.Sprintf("Subject %q", subject))
		daemonLine = matchingLogLine(r.logs.String(), "NATS refused the daemon a permission", "subject="+subject+" ")
		return serverLine != "" && daemonLine != ""
	})
	return answer, serverLine, daemonLine
}

// consumerReading is what the admin reads of a consumer: its configuration, its delivered and
// acknowledged positions, and its counts. A request NATS let through would change one of them: a
// create the configuration, a fetch the delivered position and the pending count, an
// acknowledgement the ack floor and the ack-pending count.
type consumerReading struct {
	Config         jetstream.ConsumerConfig
	Delivered      jetstream.SequenceInfo
	AckFloor       jetstream.SequenceInfo
	NumAckPending  int
	NumRedelivered int
	NumWaiting     int
	NumPending     uint64
}

// reading is what the admin reads of the stream and of each consumer of names, as one text a row
// compares before and after its requests: the stream's message count, bytes and first and last
// sequences, and each consumer's reading, null for a consumer the stream does not hold, as a delete
// NATS let through would leave it. It holds no count of the stream's consumers: a probe the daemon
// made at its start goes by itself (intake's probeInactive), so the subtest reads the consumers'
// names after row 6 instead (requireStreamConsumers).
func (r *refusalRig) reading(t *testing.T, names []string) string {
	t.Helper()
	info, err := r.stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream as the admin: %v", err)
	}
	read := struct {
		Messages, Bytes, First, Last uint64
		Consumers                    map[string]*consumerReading
	}{info.State.Msgs, info.State.Bytes, info.State.FirstSeq, info.State.LastSeq, make(map[string]*consumerReading, len(names))}
	for _, name := range names {
		consumer, found := adminConsumerInfo(t, r.server.admin, name)
		if !found {
			read.Consumers[name] = nil
			continue
		}
		read.Consumers[name] = &consumerReading{
			Config: consumer.Config, Delivered: consumer.Delivered, AckFloor: consumer.AckFloor,
			NumAckPending: consumer.NumAckPending, NumRedelivered: consumer.NumRedelivered,
			NumWaiting: consumer.NumWaiting, NumPending: consumer.NumPending,
		}
	}
	text, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode the admin's reading: %v", err)
	}
	return string(text)
}

// adminConsumerInfo is the admin's read of the stream's consumer named name, a pull or a push
// consumer, and false when the stream holds no consumer of that name.
func adminConsumerInfo(t *testing.T, admin *nats.Conn, name string) (jetstream.ConsumerInfo, bool) {
	t.Helper()
	reply, err := admin.RequestWithContext(testwait.Context(t), consumerAPI("INFO", name), nil)
	if err != nil {
		t.Fatalf("read the consumer %s as the admin: %v", name, err)
	}
	var answer struct {
		jetstream.ConsumerInfo
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		t.Fatalf("read the admin's info of %s, %q: %v", name, reply.Data, err)
	}
	switch {
	case answer.Error == nil:
		return answer.ConsumerInfo, true
	case answer.Error.ErrorCode == jetstream.JSErrCodeConsumerNotFound:
		return jetstream.ConsumerInfo{}, false
	}
	t.Fatalf("JetStream answered the admin's info of %s with %v", name, answer.Error)
	return jetstream.ConsumerInfo{}, false
}

// requireStreamConsumers fails t unless the stream holds each consumer of want and, beside them,
// none but those of mayAlso: a probe the daemon made at its start may still stand, or may be gone
// by itself.
func requireStreamConsumers(t *testing.T, stream jetstream.Stream, want, mayAlso []string) {
	t.Helper()
	names := stream.ConsumerNames(testwait.Context(t))
	var got []string
	for name := range names.Name() {
		got = append(got, name)
	}
	if err := names.Err(); err != nil {
		t.Fatalf("list the stream's consumers as the admin: %v", err)
	}
	missing := slices.DeleteFunc(slices.Clone(want), func(name string) bool { return slices.Contains(got, name) })
	others := slices.DeleteFunc(slices.Clone(got), func(name string) bool {
		return slices.Contains(want, name) || slices.Contains(mayAlso, name)
	})
	if len(missing) > 0 || len(others) > 0 {
		t.Fatalf("the stream's consumers are %q: %q are missing, and %q are none of %q and %q", got, missing, others, want, mayAlso)
	}
}

// consumerAPI is the JetStream API subject of call on the notification stream's consumer name,
// $JS.API.CONSUMER.<call>.ENVOY_NOTIFICATIONS.<name>, as nats.go sends it and the daemon's grant
// names it; a create's subject names the consumer's filter after it.
func consumerAPI(call, name string) string {
	return "$JS.API.CONSUMER." + call + ".ENVOY_NOTIFICATIONS." + name
}

// consumerCreateBody is the body of a create of config's consumer on the notification stream, as
// nats.go sends one: the stream's name and the consumer's configuration.
func consumerCreateBody(t *testing.T, config jetstream.ConsumerConfig) []byte {
	t.Helper()
	body, err := json.Marshal(struct {
		Stream string                   `json:"stream_name"`
		Config jetstream.ConsumerConfig `json:"config"`
	}{"ENVOY_NOTIFICATIONS", config})
	if err != nil {
		t.Fatalf("encode the create of %s: %v", config.Durable, err)
	}
	return body
}
