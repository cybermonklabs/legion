package daemon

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

func TestDaemonPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	project := daemonGrantConfig("").Project
	table := daemonGrantConsumers(t, project)
	earlierDeletes := earlierDeleteSubjects(project)
	wake := slices.IndexFunc(table, func(row natsgrant.DaemonConsumer) bool { return !row.Private && strings.HasSuffix(row.Name, "-wake") })
	if wake < 0 {
		t.Fatal("the consumer table has no public wake row")
	}
	wakeSubject := table[wake].Filter
	for _, image := range testnatsimages.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Run("the daemon restarts, reads its consumers' lag, acknowledges Dispatch, GitHub and the listener's wake, and receives exceptions", func(t *testing.T) {
				grant := natsgrant.Daemon()
				daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, image.Ref, grant)
				defer admin.Close()
				stream := createDaemonNotificationStream(t, js)

				first := connectDaemonGrant(t, uri, daemonSeed, &syncBuffer{})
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
				first.closeNATS()

				logs := &syncBuffer{}
				restarted := connectDaemonGrant(t, uri, daemonSeed, logs)
				defer restarted.closeNATS()
				conn := restarted.conn.Load()

				exception := make(chan []byte, 1)
				subscriptions, err := natsauth.SubscribeRoleExceptions(conn, daemonGrantConfig(uri).Project, restarted.serviceToken,
					func(data []byte) { exception <- append([]byte(nil), data...) })
				if err != nil {
					t.Fatalf("subscribe to role-lane exceptions: %v", err)
				}
				defer unsubscribeAll(subscriptions)
				if err := conn.Flush(); err != nil {
					t.Fatalf("flush the exceptions subscription: %v", err)
				}

				issueSubject := publishDaemonGrantFixture(t, js, grantDispatchFixture)
				githubSubject := publishDaemonGrantFixture(t, js, "../intake/testdata/github/pr-opened.json")
				publishDaemonGrantEnvelope(t, js, wakeSubject, "envoy", "listener-wake-grant",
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
				testwait.Eventually(t, "the daemon naking one delivery and applying its redelivery with every event type", func() bool {
					return handler.calls.Load() >= 4
				})
				requireDaemonGrantAcknowledged(t, stream, published...)
				if lines := withoutEarlierDeletes(linesNaming(logs.String(), "NATS refused the daemon a permission"), earlierDeletes); len(lines) > 0 {
					t.Fatalf("the daemon logged a permission refusal other than its earlier consumer's delete:\n%s", strings.Join(lines, "\n"))
				}
				serverLog := daemonGrantServerLogs(t, server)
				if lines := withoutEarlierDeletes(slices.Concat(linesNaming(serverLog, "Publish Violation"), linesNaming(serverLog, "Subscription Violation")), earlierDeletes); len(lines) > 0 {
					t.Fatalf("the server refused a permission other than the earlier consumer's delete:\n%s", strings.Join(lines, "\n"))
				}
				for _, subject := range earlierDeletes {
					if matchingLogLine(logs.String(), "level=WARN", "an earlier release's durable consumer's delete was not answered in time", subject) == "" {
						t.Fatalf("the daemon logged no warn line naming its refused delete on %s:\n%s", subject, logs.String())
					}
				}
				t.Log("restarted daemon opened the consumer table, read its lag, acknowledged every published event, and received the role exception; the only refused permission was the earlier consumer's delete")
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

				dispatch := slices.IndexFunc(table, func(row natsgrant.DaemonConsumer) bool {
					return row.Holds("notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated")
				})
				if dispatch < 0 {
					t.Fatal("no table consumer holds the Dispatch fixture's subject")
				}
				denied := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + table[dispatch].Name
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
