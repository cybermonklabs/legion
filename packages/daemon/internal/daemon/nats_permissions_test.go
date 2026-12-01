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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/pgstore"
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

// This test uses the same natsgrant.Daemon permissions as the deployment. The daemon connects,
// opens five durables, acknowledges messages and subscribes to role exceptions. The grant
// refuses only the delete of the obsolete durable, which the daemon logs without stopping boot.
func TestDaemonPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	project := daemonGrantConfig("").Project
	table := daemonGrantConsumers(t, project)
	earlierDeletes := earlierDeleteSubjects(project)
	wakeSubject := publicGrantConsumer(t, table, "wake").Filter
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

				issueSubject := publishDaemonGrantFixture(t, js, "../intake/testdata/dispatch/issue-updated.json")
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
				requireDaemonGrantLag(t, restarted.consumers.Lag(t.Context()), table, published)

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

			t.Run("on fresh names the same grant creates, makes again, reads and acknowledges the daemon's fresh consumers, and the daemon deletes none of its own consumers", func(t *testing.T) {
				grant := natsgrant.Daemon()
				daemonSeed, admin, js, server, uri := startDaemonGrantServer(t, image.Ref, grant)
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
				github := publicGrantConsumer(t, table, "github").Name
				gone := current(github)
				first.closeNATS()
				// Deleted outside the daemon, by the operator's credential: the next boot makes it
				// again under another fresh name, with the daemon's own grant.
				if err := stream.DeleteConsumer(t.Context(), gone); err != nil {
					t.Fatalf("delete %s as the operator: %v", gone, err)
				}

				restarted := grantWorkflow(t, logs)
				restarted.pool = first.pool
				if err := restarted.connect(t.Context(), cfg, natsConnection{seed: daemonSeed}); err != nil {
					t.Fatalf("connect the restarted daemon on fresh names: %v", err)
				}
				defer restarted.closeNATS()
				if current(github) == gone {
					t.Fatalf("the restarted daemon selected %s, the consumer deleted outside it, want another fresh name", gone)
				}
				for _, row := range table {
					if _, err := stream.Consumer(t.Context(), row.Name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
						t.Fatalf("the fixed name %s on fresh names: %v, want no such consumer", row.Name, err)
					}
				}

				issueSubject := publishDaemonGrantFixture(t, js, "../intake/testdata/dispatch/issue-updated.json")
				githubSubject := publishDaemonGrantFixture(t, js, "../intake/testdata/github/pr-opened.json")
				publishDaemonGrantEnvelope(t, js, wakeSubject, "envoy", "listener-wake-fresh-grant",
					fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli()))
				// The lag keeps each consumer's table name, and the server counts each event for the
				// fresh name the record selects.
				var published, currents []string
				for _, row := range table {
					if row.Holds(issueSubject) || row.Holds(githubSubject) || row.Holds(wakeSubject) {
						physical := current(row.Name)
						published, currents = append(published, row.Name), append(currents, physical)
						awaitWaiting(t, stream, physical, 1)
					}
				}
				requireDaemonGrantLag(t, restarted.consumers.Lag(t.Context()), table, published)
				handler := &failFirstDaemonGrantHandler{}
				stop := runDaemonGrantConsumers(t, restarted, handler)
				defer stop()
				testwait.Eventually(t, "the daemon applying every event kind on fresh names", func() bool { return handler.calls.Load() >= 4 })
				requireDaemonGrantAcknowledged(t, stream, currents...)
				// The one delete the daemon sends, on either naming mode, is of the earlier release's
				// consumer (natsgrant.DaemonEarlierConsumers), which this grant refuses; it deletes
				// none of its own consumers.
				if lines := withoutEarlierDeletes(linesNaming(logs.String(), "NATS refused the daemon a permission"), earlierDeletes); len(lines) > 0 {
					t.Fatalf("the daemon logged a permission refusal on fresh names other than its earlier consumer's delete:\n%s", strings.Join(lines, "\n"))
				}
				serverLog := daemonGrantServerLogs(t, server)
				if lines := withoutEarlierDeletes(slices.Concat(linesNaming(serverLog, "Publish Violation"), linesNaming(serverLog, "Subscription Violation")), earlierDeletes); len(lines) > 0 {
					t.Fatalf("the server refused a permission on fresh names other than the earlier consumer's delete:\n%s", strings.Join(lines, "\n"))
				}
				t.Logf("two boots on fresh names created %v and made %s again as %s under the daemon grant, with no refusal but the earlier consumer's delete", currents, gone, current(github))
			})

			t.Run("on fresh names without the consumer-create permission, the daemon and server report the generation's create", func(t *testing.T) {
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
				denied := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + publicGrantConsumer(t, table, "dispatch").Name + "~"
				var daemonLine, serverLine string
				testwait.Eventually(t, "the daemon log naming the refused create of a fresh name", func() bool {
					daemonLine = matchingLogLine(logs.String(), "NATS refused the daemon a permission", denied)
					return daemonLine != ""
				})
				testwait.Eventually(t, "the server log naming the refused create of a fresh name", func() bool {
					serverLog, err := server.Logs(context.Background())
					serverLine = matchingLogLine(serverLog, "Publish Violation", denied)
					return err == nil && serverLine != ""
				})
				t.Logf("observed daemon refusal: %s", daemonLine)
				t.Logf("observed server refusal: %s", serverLine)
			})
		})
	}
}

// Every NATS connection a fresh daemon opens goes through its one dial (workflowRuntime.dial), and
// so dials as its own connection does: the dial hears the daemon's own connection and one
// generation of each durable of its table (natsgrant.DaemonConsumers), named
// <logical>/<generation>, the private ones among them, whose creates the grant and the server allow
// at boot; each of those names, a generation's or a probe's, ends in the daemon's build token
// ` legion@<commit>` as its own connection's does (natsauth.ConnectionName); the server admits
// only the daemon's nkey user and the admin, so a generation's connection that presented another
// credential, or none, would end the boot; and when the daemon's path to the server is cut, each
// of those connections logs its loss through the daemon's own events (natsauth.LogEvents). The
// daemon dials through a proxy the row cuts (testnats.NewCutProxy), so the server keeps running
// and its own leak check reads it at the row's end. The control is round 2's generation dial,
// written apart from the daemon's with the same arguments: the dial then hears the daemon's own
// connection alone, and the row fails naming the generations it did not hear.
func TestEveryConnectionOfAFreshDaemonDialsAsItsOwn(t *testing.T) {
	t.Parallel()
	daemonSeed, admin, js, _, uri := startDaemonGrantServer(t, testnatsimages.Images[0].Ref, natsgrant.Daemon())
	defer admin.Close()
	createDaemonNotificationStream(t, js)
	path := testnats.NewCutProxy(t, strings.TrimPrefix(uri, "nats://"))
	cfg := daemonGrantConfig("nats://" + path.Addr)
	cfg.ConsumerNames = consumernames.ModeFresh
	cfg.Revision = daemonGrantRevision
	logs := &syncBuffer{}
	w := grantWorkflow(t, logs)
	dialled := recordDials(w)
	writeConvertedSentinel(t, w, cfg.Project)
	if err := w.connect(t.Context(), cfg, natsConnection{seed: daemonSeed}); err != nil {
		t.Fatalf("connect the daemon on fresh names, on a server that admits only its own user: %v", err)
	}
	defer w.closeNATS()
	table := daemonGrantConsumers(t, cfg.Project)
	requireGenerationConnections(t, withoutOwnConnection(t, dialled(), cfg), table, cfg.Revision)
	admin.Close()
	path.Cut()
	lost, want := "NATS connection lost", 1+len(table)
	testwait.Eventually(t, fmt.Sprintf("%d connections logging their loss through the daemon's events", want), func() bool {
		return strings.Count(logs.String(), lost) >= want
	})
	if got := strings.Count(logs.String(), lost); got != want {
		t.Fatalf("%d connections logged %q, want %d: the daemon's own and one generation of each durable of its table:\n%s", got, lost, want, logs.String())
	}
}

// Each fresh generation's connection is watched for a reconnect as the daemon's own is
// (reconnectWatchdogWith): one that stays disconnected warns "NATS has not reconnected" every
// reconnectWarnEvery, naming the connection, until it reconnects or closes. Its durable reads
// nothing meanwhile, and nats.go logs its loss once. The daemon dials through a proxy the row cuts
// and keeps cut (testnats.NewCutProxy), so the server keeps running and its own leak check reads it
// at the row's end. The daemon's own connection's watchdog runs beside Run and is not started
// here, so each warn the row reads is a generation's. The control is the code before this row,
// which watched the daemon's own connection alone: no generation warned.
func TestEachFreshGenerationsConnectionIsWatchedForItsReconnect(t *testing.T) {
	t.Parallel()
	daemonSeed, admin, js, _, uri := startDaemonGrantServer(t, testnatsimages.Images[0].Ref, natsgrant.Daemon())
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
	table := daemonGrantConsumers(t, cfg.Project)
	testwait.Eventually(t, "a reconnect warn from each generation's connection", func() bool {
		logged := logs.String()
		for _, row := range table {
			if !strings.Contains(logged, `msg="NATS has not reconnected" connection=`+row.Name+"/") {
				return false
			}
		}
		return true
	})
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

// daemonGrantRevision is the whole commit the fresh rows' daemon was built from, whose build token
// ` legion@<commit>` each of its connection names ends in (natsauth.ConnectionName).
const daemonGrantRevision = "0123456789abcdef0123456789abcdef01234567"

// recordDials makes w's one dial (workflowRuntime.dial) record the name of each connection it
// opens, and returns a read of the names recorded so far, in dial order.
func recordDials(w *workflowRuntime) func() []string {
	var mu sync.Mutex
	var heard []string
	w.dialed = func(name string) {
		mu.Lock()
		defer mu.Unlock()
		heard = append(heard, name)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(heard)
	}
}

// withoutOwnConnection is dialled without the daemon's own connection, legion-daemon <project>
// with its build token (natsauth.ConnectionName), and fails t unless dialled names it.
func withoutOwnConnection(t *testing.T, dialled []string, cfg config.Config) []string {
	t.Helper()
	own := natsauth.ConnectionName("legion-daemon "+cfg.Project, cfg.Revision)
	if !slices.Contains(dialled, own) {
		t.Fatalf("the one dial heard %v, want the daemon's own connection %q among them", dialled, own)
	}
	return slices.DeleteFunc(slices.Clone(dialled), func(name string) bool { return name == own })
}

// requireGenerationConnections fails t unless each of names is the connection of one generation
// of a durable of table or of a Dispatch durable's probe (natsgrant.DaemonGenerationConnection),
// <logical>/<consumernames.FreshSuffixLength letters and digits>, followed by the daemon's build
// token ` legion@<revision>` (natsauth.ConnectionName), and unless names hold a generation of each
// durable of table.
func requireGenerationConnections(t *testing.T, names []string, table []natsgrant.DaemonConsumer, revision string) {
	t.Helper()
	logical := map[string]bool{}
	for _, row := range table {
		logical[row.Name] = true
		if row.Probe != "" {
			logical[row.Probe] = true
		}
	}
	build := " legion@" + revision
	generation := regexp.MustCompile("^[0-9A-Za-z]{" + strconv.Itoa(consumernames.FreshSuffixLength) + "}$")
	opened := map[string]bool{}
	for _, name := range names {
		connection, built := strings.CutSuffix(name, build)
		cut := strings.LastIndexByte(connection, '/')
		if !built || cut < 0 || !logical[connection[:cut]] || !generation.MatchString(connection[cut+1:]) {
			t.Errorf("the daemon dialled %q, want <logical>/<%d letters and digits>%s for a durable or a probe of its table", name, consumernames.FreshSuffixLength, build)
			continue
		}
		opened[connection[:cut]] = true
	}
	for _, row := range table {
		if !opened[row.Name] {
			t.Errorf("the one dial heard %v, want a generation connection of %s named so among them", names, row.Name)
		}
	}
}

// publicGrantConsumer is the public consumer of table whose name ends in -<kind>: its dispatch,
// github or wake durable.
func publicGrantConsumer(t *testing.T, table []natsgrant.DaemonConsumer, kind string) natsgrant.DaemonConsumer {
	t.Helper()
	i := slices.IndexFunc(table, func(row natsgrant.DaemonConsumer) bool { return !row.Private && strings.HasSuffix(row.Name, "-"+kind) })
	if i < 0 {
		t.Fatalf("the consumer table has no public %s row", kind)
	}
	return table[i]
}

// requireDaemonGrantLag fails t unless lags is the lag of each consumer of table, in table order
// and by its table name: one event waiting for each consumer published names, its last
// acknowledgement unknown, nothing waiting for the others, and nothing unavailable.
func requireDaemonGrantLag(t *testing.T, lags []intake.ConsumerLag, table []natsgrant.DaemonConsumer, published []string) {
	t.Helper()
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
