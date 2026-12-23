package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/contractshape"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rateLane is the github_rate lane, every subject the daemon's github_rate messages go on
// (notifications.envoy.github_rate.<scope>.<id>).
const rateLane = "notifications.envoy.github_rate.>"

// createRateStream makes, as js's user, the notification stream (githubrateevents.Stream) carrying
// the github_rate lane alone, at one replica and a 1 MiB byte limit, on a single server of the
// test's own, with ClickHouse's durable reading the lane (readRateLane).
func createRateStream(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	if _, err := js.AddStream(&nats.StreamConfig{Name: githubrateevents.Stream, Subjects: []string{rateLane}, Replicas: 1, MaxBytes: 1 << 20}); err != nil {
		t.Fatalf("make %s: %v", githubrateevents.Stream, err)
	}
	readRateLane(t, js)
}

// readRateLane declares, as js's user, ClickHouse's durable (githubrateevents.ClickHouseDurable) on
// the notification stream with the github_rate lane's filter: the reader each pass of the daemon's
// waits for (githubrateevents.DurableReads).
func readRateLane(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	if _, err := js.AddConsumer(githubrateevents.Stream, &nats.ConsumerConfig{Durable: githubrateevents.ClickHouseDurable,
		FilterSubjects: []string{rateLane}, AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatalf("declare ClickHouse's durable: %v", err)
	}
}

// storedRate is one message the notification stream stored: its subject, its Nats-Msg-Id, its
// bytes as they were published, and the envelope and its github_rate payload decoded.
type storedRate struct {
	subject, msgID string
	data           []byte
	envelope       listenerwire.Envelope
	payload        githubrateevents.Payload
}

// storedRates is every message the notification stream holds, in the order it stored them.
func storedRates(t *testing.T, js nats.JetStreamContext) []storedRate {
	t.Helper()
	info, err := js.StreamInfo(githubrateevents.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", githubrateevents.Stream, err)
	}
	var held []storedRate
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(githubrateevents.Stream, seq)
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, githubrateevents.Stream, err)
		}
		stored := storedRate{subject: msg.Subject, msgID: msg.Header.Get(nats.MsgIdHdr), data: msg.Data}
		if err := json.Unmarshal(msg.Data, &stored.envelope); err != nil {
			t.Fatalf("message %d on %s is no envelope: %v", seq, msg.Subject, err)
		}
		if strings.HasPrefix(msg.Subject, strings.TrimSuffix(rateLane, ">")) {
			if err := json.Unmarshal([]byte(stored.envelope.Payload), &stored.payload); err != nil {
				t.Fatalf("message %d on %s carries no github_rate payload: %v", seq, msg.Subject, err)
			}
		}
		held = append(held, stored)
	}
	return held
}

// onSubject is each of held stored on subject, in the order the stream stored them.
func onSubject(held []storedRate, subject string) []storedRate {
	var on []storedRate
	for _, stored := range held {
		if stored.subject == subject {
			on = append(on, stored)
		}
	}
	return on
}

// rateGitHubToken is the installation token these tests' stand-in GitHub is called with.
const rateGitHubToken = "ghs_rateEventsTestTokenNotASecret0000000000"

// rateAnswers is a stand-in GitHub for the counter's transport: /ok answers 200 with a core window
// of 5,000 whose used count is 10 and whose reset is an hour ahead, and /limited answers GitHub's
// secondary limit, a 403 naming it with Retry-After 60.
func rateAnswers(t *testing.T) *httptest.Server {
	t.Helper()
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Resource", githubrate.Core)
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", reset)
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("X-RateLimit-Used", "10")
			w.Header().Set("X-RateLimit-Remaining", "4990")
			_, _ = io.WriteString(w, "{}")
		case "/limited":
			w.Header().Set("X-RateLimit-Used", "11")
			w.Header().Set("X-RateLimit-Remaining", "4989")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// callGitHub sends a GET of url with rateGitHubToken through client under the caller kind caller,
// and reads the answer whole.
func callGitHub(t *testing.T, client *http.Client, caller, url string) {
	t.Helper()
	request, err := http.NewRequestWithContext(githubrate.WithCaller(t.Context(), caller), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build the GET of %s: %v", url, err)
	}
	request.Header.Set("Authorization", "token "+rateGitHubToken)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
}

// rateNotificationSubjects are the notification stream's subjects on the hub of the daemon's
// github_rate grant test: every family the daemon's intake reads and the listener writes, the
// github_rate lane among them (notifications.envoy.>).
var rateNotificationSubjects = []string{
	"notifications.dispatch.>", "notifications.github.>", "notifications.legion.>",
	"notifications.role.>", "notifications.envoy.>", "notifications.agent.>",
}

// The daemon publishes its github_rate messages on its own NATS connection, the workflow's, which
// the real NATS auth service admits under natsgrant.Daemon() (a daemon/-/* entry), never through
// the listener's HTTP route. On a hub whose notification stream carries the github_rate lane, a
// daemon whose App is on token_command, after one release of installation 171974194 on octo-org,
// publishes at two whole minutes one message on each of its three subject forms: the
// installation's (notifications.envoy.github_rate.octo-org._), the App's
// (notifications.envoy.github_rate._app.5341305) and its none scope's
// (notifications.envoy.github_rate._none.legion-daemon), and the stream stores both of each, under
// their message ids. Between the two minutes the stand-in GitHub answers one call of the outbox's
// with a core window and one with a secondary limit, so the installation's second message carries
// a window, a call and a hold: it has the shape of the lane's example of the kind
// (contractshape.Check) and its envelope validates with source legion-daemon. On the same
// connection a publish on GitHub's lane, which the daemon reads and the stream carries, is
// refused: the daemon's log and the hub's both name the refusal, and the stream stores nothing on
// that subject.
func TestTheDaemonPublishesItsRateEventsUnderItsOwnGrant(t *testing.T) {
	t.Parallel()
	hub := testnatscallout.Start(t, tokenServices, readServiceToken)
	admin := hub.Admin(t)
	streams, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	if _, err := streams.AddStream(&nats.StreamConfig{Name: githubrateevents.Stream, Subjects: rateNotificationSubjects}); err != nil {
		t.Fatalf("create the notification stream: %v", err)
	}
	readRateLane(t, streams)
	token := testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))
	cfg := daemonGrantConfig(hub.URL())
	credential, err := natsauth.DaemonCredential("", tokenFile(t, token), cfg.NatsURLs, "", lookup(nil))
	if err != nil {
		t.Fatalf("DaemonCredential of nats_daemon_service_token_file: %v", err)
	}
	nc, err := chooseNATSConnection(credential, "")
	if err != nil {
		t.Fatalf("chooseNATSConnection of the service token: %v", err)
	}
	logs := &syncBuffer{}
	w := grantWorkflow(t, logs)
	if err := w.connect(t.Context(), cfg, nc); err != nil {
		t.Fatalf("connect the daemon through the auth service: %v\nthe auth service's log:\n%s", err, hub.ServiceLog())
	}
	defer w.closeNATS()

	const app, installation, account = "5341305", "171974194", "octo-org"
	commanded := config.GitHubApp{AppID: app, TokenCommand: "true"}
	counter := githubrate.NewCounter()
	events := newRateEvents(counter, w.pool, config.GitHubApps{Implement: commanded, Review: commanded}, cfg.Project, nil, grantLogger(logs))
	recordRateReleases(w.pool, grantLogger(logs))(t.Context(), []appauth.Release{{AppID: app, Installation: installation, Account: account, At: time.Now()}})
	pass, err := events.passOn(t.Context(), w.conn.Load())
	if err != nil {
		t.Fatalf("the daemon's github_rate pass on its connection: %v", err)
	}
	first := time.Now().Truncate(time.Minute)
	pass.Once(t.Context(), first)
	github := rateAnswers(t)
	counter.Register(rateGitHubToken, installation)
	client := &http.Client{Transport: counter.Transport("", http.DefaultTransport)}
	callGitHub(t, client, callerOutbox, github.URL+"/ok")
	callGitHub(t, client, callerOutbox, github.URL+"/limited")
	pass.Once(t.Context(), first.Add(time.Minute))

	scopes := map[string]githubrateevents.Scope{
		"notifications.envoy.github_rate.octo-org._":          githubrateevents.InstallationScope(5341305, 171974194, account),
		"notifications.envoy.github_rate._app.5341305":        githubrateevents.AppScope(5341305),
		"notifications.envoy.github_rate._none.legion-daemon": githubrateevents.NoneScope(githubrateevents.ProgramDaemon),
	}
	var held []storedRate
	testwait.Eventually(t, "the notification stream to hold two messages on each of the daemon's three subject forms", func() bool {
		held = storedRates(t, streams)
		for subject := range scopes {
			if len(onSubject(held, subject)) != 2 {
				return false
			}
		}
		return true
	})
	if len(held) != 6 {
		t.Fatalf("the notification stream holds %d messages, want the two of each of the daemon's three scopes:\n%v", len(held), held)
	}
	for subject, scope := range scopes {
		for i, stored := range onSubject(held, subject) {
			seq := int64(i + 1)
			want := githubrateevents.MessageID(events.identity, scope, seq)
			if stored.msgID != want || stored.envelope.SourceEventID != want || stored.envelope.Source != githubrateevents.ProgramDaemon ||
				stored.payload.Seq != seq || stored.payload.ScopeKind != scope.Kind || stored.payload.ScopeID != scope.ID {
				t.Errorf("message %d on %s = id %q, source %q, seq %d, scope %s/%s; want id %q, source %s, seq %d, scope %s/%s",
					seq, subject, stored.msgID, stored.envelope.Source, stored.payload.Seq, stored.payload.ScopeKind, stored.payload.ScopeID,
					want, githubrateevents.ProgramDaemon, seq, scope.Kind, scope.ID)
			}
		}
	}

	second := onSubject(held, "notifications.envoy.github_rate.octo-org._")[1]
	if len(second.payload.Windows) == 0 || len(second.payload.HoldsSet) == 0 || !slices.ContainsFunc(second.payload.Callers, func(caller githubrate.CallerCalls) bool {
		return caller.Caller == callerOutbox && len(caller.Calls) > 0
	}) {
		t.Fatalf("the installation's second message carries windows %v, holds %v and callers %v; want a window, a hold and the outbox's calls",
			second.payload.Windows, second.payload.HoldsSet, second.payload.Callers)
	}
	if hold := second.payload.HoldsSet[0]; hold.Cause != githubrate.CauseSecondaryLimit || hold.ScopeKind != githubrate.ScopeInstallation || hold.ScopeID != installation {
		t.Errorf("the installation's hold = %+v, want the secondary limit's, on installation %s", hold, installation)
	}
	contractshape.Check(t, "github_rate", second.data, []byte(second.envelope.Payload))
	if err := second.envelope.Validate(); err != nil {
		t.Errorf("the installation's second envelope does not validate: %v", err)
	}
	if refusals := tokenPermissionRefusals(logs, hub); refusals != "" {
		t.Fatalf("the daemon's connection was refused a permission before the control publish:\n%s", refusals)
	}

	const githubLane = "notifications.github.octo-org.octo-repo.pull_request"
	conn := w.conn.Load()
	if err := conn.Publish(githubLane, []byte(`{"not":"a delivery"}`)); err != nil {
		t.Fatalf("publish %s on the daemon's connection: %v", githubLane, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the publish of %s: %v", githubLane, err)
	}
	testwait.Eventually(t, "the hub to refuse the daemon's publish of "+githubLane+", or the stream to store it", func() bool {
		return strings.Contains(tokenPermissionRefusals(logs, hub), githubLane) || len(onSubject(storedRates(t, streams), githubLane)) > 0
	})
	if stored := onSubject(storedRates(t, streams), githubLane); len(stored) != 0 {
		t.Fatalf("the notification stream stored %d message(s) the daemon published on %s, want none: its grant publishes the github_rate lane alone", len(stored), githubLane)
	}
	if len(linesNaming(logs.String(), "NATS refused the daemon a permission", githubLane)) == 0 ||
		len(linesNaming(hub.ServerLog(), "Publish Violation", githubLane)) == 0 {
		t.Fatalf("the refusal of %s is not named by both the daemon's log and the hub's:\n%s", githubLane, tokenPermissionRefusals(logs, hub))
	}
}

// rateReleaseCommand is a token_command that releases installation 42 on acme, with a token that
// expires at 01:00 on 2026-12-01 (UTC).
const rateReleaseCommand = `printf '%s\n' '{"installations":{"acme":{"installation_id":42,"token":"ghs_rateEventsReleaseTokenNotASecret00000","expires_at":"2026-12-01T01:00:00Z"}}}'`

// A daemon whose App is on token_command publishes for the installations its tokens were released
// for in the previous 7 days, which each release writes to github_rate_installations. Its token
// manager runs the App's command once at 00:00 on 2026-12-01, releasing installation 42 on acme.
// Driven at chosen whole minutes, the daemon's pass publishes the installation's message a minute
// after the release and still 7 days after it, each with leaving false; 7 days and a minute after
// it, one message with leaving true, the installation having left the set; and a minute later
// none. The App's and the none scope's messages go on at each minute, so the last pass ran.
func TestATokenCommandDaemonsSetIsItsLastSevenDaysOfReleases(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	conn := testnats.Connect(t, testnats.InProcessURL(t))
	streams, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	createRateStream(t, streams)

	released := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	commanded := config.GitHubApp{AppID: "7", TokenCommand: rateReleaseCommand}
	apps := config.GitHubApps{Implement: commanded, Review: commanded}
	manager := appauth.New(apps, appauth.Options{Now: func() time.Time { return released }, Stderr: io.Discard, Log: quietLogger(),
		Released: recordRateReleases(pool, quietLogger())})
	t.Cleanup(manager.Close)
	if owners, err := manager.InstalledOwners(t.Context(), appauth.Implement); err != nil || !slices.Equal(owners, []string{"acme"}) {
		t.Fatalf("the token_command's release = %v, %v; want acme's installation", owners, err)
	}

	events := newRateEvents(githubrate.NewCounter(), pool, apps, "ACME", nil, quietLogger())
	pass, err := events.passOn(t.Context(), conn)
	if err != nil {
		t.Fatalf("the daemon's github_rate pass: %v", err)
	}
	const week = 7 * 24 * time.Hour
	for _, at := range []time.Time{released.Add(time.Minute), released.Add(week), released.Add(week + time.Minute), released.Add(week + 2*time.Minute)} {
		events.now = func() time.Time { return at }
		pass.Once(context.Background(), at)
	}

	const installationSubject, appSubject = "notifications.envoy.github_rate.acme._", "notifications.envoy.github_rate._app.7"
	var held []storedRate
	testwait.Eventually(t, "the notification stream to hold the App's four messages", func() bool {
		held = storedRates(t, streams)
		return len(onSubject(held, appSubject)) == 4
	})
	if none := onSubject(held, "notifications.envoy.github_rate._none.legion-daemon"); len(none) != 4 {
		t.Fatalf("the none scope has %d messages, want one at each of the four minutes", len(none))
	}
	installation := onSubject(held, installationSubject)
	var leaving []bool
	for _, stored := range installation {
		leaving = append(leaving, stored.payload.Leaving)
		if stored.payload.InstallationID == nil || *stored.payload.InstallationID != 42 || stored.payload.AppID == nil || *stored.payload.AppID != 7 {
			t.Errorf("installation message seq %d names installation %v of App %v, want 42 of 7", stored.payload.Seq, stored.payload.InstallationID, stored.payload.AppID)
		}
	}
	if want := []bool{false, false, true}; !slices.Equal(leaving, want) {
		t.Fatalf("the installation's messages carry leaving %v, want %v: one message a minute after its release and 7 days after, one last message with leaving true 7 days and a minute after, then none", leaving, want)
	}
}

// A token_command daemon's stop reads its set as every pass does: Run's final pass, after the
// workflow's context has ended, reads github_rate_installations, logs no failed read, and
// publishes the released installation's last message with leaving true. A read under the ended
// context fails, logs rateReleasesUnread at every stop, and falls back to the last read set.
func TestATokenCommandDaemonsStopReadsItsSetWithoutAFailedRead(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	conn, streams := rateNotifications(t)
	released := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	recordRateReleases(pool, quietLogger())(t.Context(), []appauth.Release{{AppID: "7", Installation: "42", Account: "acme", At: released}})
	commanded := config.GitHubApp{AppID: "7", TokenCommand: "true"}
	apps := config.GitHubApps{Implement: commanded, Review: commanded}
	logs := &syncBuffer{}
	events := newRateEvents(githubrate.NewCounter(), pool, apps, "ACME", nil, grantLogger(logs))
	events.now = func() time.Time { return released.Add(time.Minute) }
	ctx, cancel := context.WithCancel(t.Context())
	pass, err := events.passOn(ctx, conn)
	if err != nil {
		t.Fatalf("the daemon's github_rate pass: %v", err)
	}
	pass.Once(ctx, released)
	cancel()
	pass.Run(ctx)
	if strings.Contains(logs.String(), rateReleasesUnread) {
		t.Fatalf("the daemon's stop logged a failed read of its releases:\n%s", logs.String())
	}
	const installationSubject = "notifications.envoy.github_rate.acme._"
	installation := onSubject(heldOn(t, streams, 2, installationSubject), installationSubject)
	if last := installation[len(installation)-1]; !last.payload.Leaving {
		t.Fatalf("the installation's last message after the stop is %+v, want leaving true", last.payload)
	}
}

// A daemon that holds an App's key publishes for the installations the rate reading's last list of
// that App held, beside the App and its none scope: after a first pass whose list holds 77 on acme
// and 78 on initech, the set is those two; after a second pass whose list holds 78 and 79 on
// globex, it is 78 and 79, so 77 has left it. No database is read for a keyed App.
func TestAKeyedDaemonsSetIsTheRateReadingsLastList(t *testing.T) {
	// Not parallel: it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets"}
	globex := rateInstallation{id: "79", owner: "globex", repository: "globex/gizmos"}
	github := rateStandIn(t, acme, initech)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	apps := config.GitHubApps{Implement: app, Review: app}
	rig := newRateRig(t, github, apps)
	events := newRateEvents(rig.counter, nil, apps, "ACME", rig.reader.listedScopes, quietLogger())
	tail := []githubrateevents.Scope{githubrateevents.AppScope(1), githubrateevents.NoneScope(githubrateevents.ProgramDaemon)}

	var afterFirst []githubrateevents.Scope
	rig.passes(t, 2, func(int) {
		afterFirst = events.scopes(t.Context())
		github.list("1", initech, globex)
	})
	afterSecond := events.scopes(t.Context())

	if want := slices.Concat([]githubrateevents.Scope{githubrateevents.InstallationScope(1, 77, "acme"), githubrateevents.InstallationScope(1, 78, "initech")}, tail); !slices.Equal(afterFirst, want) {
		t.Errorf("the set after the first pass = %+v, want %+v", afterFirst, want)
	}
	if want := slices.Concat([]githubrateevents.Scope{githubrateevents.InstallationScope(1, 78, "initech"), githubrateevents.InstallationScope(1, 79, "globex")}, tail); !slices.Equal(afterSecond, want) {
		t.Fatalf("the set after the second pass = %+v, want %+v", afterSecond, want)
	}
}

// A keyed daemon's set takes the installations a pass's list holds before the pass reads any of
// them: the reads take a mint and calls each, so a pass over many installations runs past a whole
// minute, and a call counted under an installation not yet in the set is let go at that minute's
// messages. Each time the first pass reads an installation's GraphQL counter (GET /rate_limit),
// the set already holds 77 and 78.
func TestAKeyedDaemonsSetTakesEachListBeforeItsReads(t *testing.T) {
	// Not parallel: it sets the REST client transport of the whole process (githubrest.SetTransport, through newRateRig).
	acme := rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
	initech := rateInstallation{id: "78", owner: "initech", repository: "initech/gadgets"}
	github := rateStandIn(t, acme, initech)
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	rig := newRateRig(t, github, config.GitHubApps{Implement: app, Review: app})
	var mu sync.Mutex
	var during [][]githubrateevents.Scope
	github.whenRateLimitIsRead(func() {
		mu.Lock()
		defer mu.Unlock()
		during = append(during, rig.reader.listedScopes())
	})
	rig.passes(t, 1, nil)

	want := []githubrateevents.Scope{githubrateevents.InstallationScope(1, 77, "acme"), githubrateevents.InstallationScope(1, 78, "initech")}
	mu.Lock()
	defer mu.Unlock()
	if len(during) != 2 {
		t.Fatalf("the first pass read %d GraphQL counters, want 2, one of each installation", len(during))
	}
	for i, set := range during {
		if !slices.Equal(set, want) {
			t.Errorf("the set as the pass read its GraphQL counter number %d = %+v, want %+v", i+1, set, want)
		}
	}
}

// A daemon whose NATS connection cannot carry its github_rate messages takes the accumulator off
// its counter: no message would take what it holds, and each secondary limit the counter notes
// would be one more hold kept for the life of the process.
func TestADaemonThatCannotPublishTakesTheAccumulatorOffItsCounter(t *testing.T) {
	t.Parallel()
	counter := githubrate.NewCounter()
	events := newRateEvents(counter, nil, config.GitHubApps{}, "ACME", nil, quietLogger())
	if counter.Accumulator() == nil {
		t.Fatal("newRateEvents set no accumulator on the counter")
	}
	events.run(t.Context(), nil)
	if counter.Accumulator() != nil {
		t.Fatal("the counter keeps its accumulator after its github_rate messages could not start")
	}
}

// rateNotifications is a server of the in-process pool whose notification stream carries the
// github_rate lane (createRateStream), a connection to it, and that connection's JetStream.
func rateNotifications(t *testing.T) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, testnats.InProcessURL(t))
	streams, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	createRateStream(t, streams)
	return conn, streams
}

// The daemon's pass waits for ClickHouse's durable: it publishes nothing before the durable reads
// the lane, then publishes the buffered and current messages in sequence.
func TestTheDaemonPublishesOnceClickHousesDurableReadsTheLane(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.InProcessURL(t))
	streams, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := streams.AddStream(&nats.StreamConfig{Name: githubrateevents.Stream, Subjects: []string{rateLane}, Replicas: 1, MaxBytes: 1 << 20}); err != nil {
		t.Fatalf("make %s: %v", githubrateevents.Stream, err)
	}
	events := newRateEvents(githubrate.NewCounter(), nil, config.GitHubApps{}, "ACME", nil, quietLogger())
	pass, err := events.passOn(t.Context(), conn)
	if err != nil {
		t.Fatalf("the daemon's github_rate pass: %v", err)
	}
	at := time.Now().Truncate(time.Minute)
	pass.Once(t.Context(), at)
	if held := storedRates(t, streams); len(held) != 0 {
		t.Fatalf("a pass published %d message(s) before ClickHouse's durable read the lane, want none", len(held))
	}
	readRateLane(t, streams)
	pass.Once(t.Context(), at.Add(time.Minute))
	const noneSubject = "notifications.envoy.github_rate._none.legion-daemon"
	none := onSubject(heldOn(t, streams, 2, noneSubject), noneSubject)
	if len(none) != 2 || none[0].payload.Seq != 1 || none[1].payload.Seq != 2 {
		t.Fatalf("the none scope holds %+v after ClickHouse's durable read the lane, want the buffered and current messages, seq 1 and 2", none)
	}
}

// heldOn waits until the notification stream holds n messages on each of subjects, and answers
// every message it holds.
func heldOn(t *testing.T, streams nats.JetStreamContext, n int, subjects ...string) []storedRate {
	t.Helper()
	var held []storedRate
	testwait.Eventually(t, "the notification stream to hold the messages of "+strings.Join(subjects, ", "), func() bool {
		held = storedRates(t, streams)
		for _, subject := range subjects {
			if len(onSubject(held, subject)) < n {
				return false
			}
		}
		return true
	})
	return held
}

// callsBy is each caller kind's calls in payload, summed over its resources and status classes.
func callsBy(payload githubrateevents.Payload) map[string]int {
	calls := map[string]int{}
	for _, caller := range payload.Callers {
		for _, call := range caller.Calls {
			calls[caller.Caller] += call.Count
		}
	}
	return calls
}

// The App's own message carries the calls its JSON Web Token signed, each under its caller kind: a
// read token minted for acme through the daemon's own counting token manager, for the outbox, reads
// the App's installations and the installation's permissions under the App's JWT, as the outbox's
// calls, and asks GitHub for the token itself under token_mint. The App's message,
// notifications.envoy.github_rate._app.1, counts the token request under token_mint and at least the
// two reads under outbox; the none scope's message counts no token request.
func TestTheAppMessageCarriesTheCallsItsJWTSignedUnderTheirCaller(t *testing.T) {
	// Not parallel: it sets the REST client transport of the whole process (githubrest.SetTransport, through rateTokens).
	github := rateStandIn(t, rateInstallation{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour})
	app := config.GitHubApp{AppID: "1", PrivateKey: github.key}
	apps := config.GitHubApps{Implement: app, Review: app}
	tokens, counter := rateTokens(t, github, apps)
	events := newRateEvents(counter, nil, apps, "ACME", nil, quietLogger())
	if _, err := tokens.ReadToken(githubrate.WithCaller(t.Context(), callerOutbox), appauth.Implement, "acme"); err != nil {
		t.Fatalf("mint acme's read token: %v", err)
	}
	conn, streams := rateNotifications(t)
	pass, err := events.passOn(t.Context(), conn)
	if err != nil {
		t.Fatalf("the daemon's github_rate pass: %v", err)
	}
	pass.Once(t.Context(), time.Now().Truncate(time.Minute))

	const appSubject, noneSubject = "notifications.envoy.github_rate._app.1", "notifications.envoy.github_rate._none.legion-daemon"
	held := heldOn(t, streams, 1, appSubject, noneSubject)
	appCalls, noneCalls := callsBy(onSubject(held, appSubject)[0].payload), callsBy(onSubject(held, noneSubject)[0].payload)
	if appCalls[appauth.TokenMintCaller] != 1 || appCalls[callerOutbox] < 2 {
		t.Fatalf("the App's message counts %v, want one call under %s and at least two under %s (the none scope's counts %v)",
			appCalls, appauth.TokenMintCaller, callerOutbox, noneCalls)
	}
	if noneCalls[appauth.TokenMintCaller] != 0 {
		t.Errorf("the none scope's message counts %d calls under %s, want none: each was the App's", noneCalls[appauth.TokenMintCaller], appauth.TokenMintCaller)
	}
}

// A quiet minute's message names every caller kind of the daemon's (rateCallers, in the
// accumulator's order by name), githubrate.Other among them, the kind of a call no code path
// tagged, each with no calls.
func TestAQuietDaemonMessageNamesEveryCallerKindWithNoCalls(t *testing.T) {
	t.Parallel()
	conn, streams := rateNotifications(t)
	events := newRateEvents(githubrate.NewCounter(), nil, config.GitHubApps{}, "ACME", nil, quietLogger())
	pass, err := events.passOn(t.Context(), conn)
	if err != nil {
		t.Fatalf("the daemon's github_rate pass: %v", err)
	}
	pass.Once(t.Context(), time.Now().Truncate(time.Minute))

	const noneSubject = "notifications.envoy.github_rate._none.legion-daemon"
	payload := onSubject(heldOn(t, streams, 1, noneSubject), noneSubject)[0].payload
	var named []string
	for _, caller := range payload.Callers {
		named = append(named, caller.Caller)
		if len(caller.Calls) != 0 {
			t.Errorf("caller %s has calls %v in a quiet minute, want none", caller.Caller, caller.Calls)
		}
	}
	if want := slices.Sorted(slices.Values(rateCallers)); !slices.Contains(named, githubrate.Other) || !slices.Equal(named, want) {
		t.Fatalf("the quiet message names the callers %v, want rateCallers %v, %s among them", named, want, githubrate.Other)
	}
}

// The daemon's github_rate pass outlives serving: serve calls the stop startRateEvents returns only
// once the API's drain and the workflow's loops are over, so a call counted after serving ended,
// as a request the API drains makes, is in the none scope's last message. The pass never watches
// serve's context for its end (watchedContext), and no message says leaving before the stop; the
// stop then sends the leaving message, carrying the call.
func TestTheDaemonsRatePassStopsAfterServingNotWithIt(t *testing.T) {
	t.Parallel()
	conn, streams := rateNotifications(t)
	counter := githubrate.NewCounter()
	w := &workflowRuntime{rateEvents: newRateEvents(counter, nil, config.GitHubApps{}, "ACME", nil, quietLogger())}
	w.conn.Store(conn)
	base, endServing := context.WithCancel(t.Context())
	serving := &watchedContext{Context: base}
	stop := w.startRateEvents(serving, func() time.Time { return time.Now().Add(stopBudget) })
	endServing()
	counter.Accumulator().Record(githubrate.Call{Installation: githubrate.None, Resource: githubrate.Core, Caller: githubrate.Other,
		StatusClass: "2xx", Status: http.StatusOK})
	for _, stored := range storedRates(t, streams) {
		if stored.payload.Leaving {
			t.Fatalf("%s's leaving message, seq %d, was stored once serving ended, before the stop: the pass stopped with serving, before the drain's calls",
				stored.subject, stored.payload.Seq)
		}
	}
	stop()
	if serving.watched.Load() {
		t.Fatal("the pass read serve's Done channel, so it ends with serving, before the drain's calls; it must run on a context serving's end does not cancel")
	}
	const noneSubject = "notifications.envoy.github_rate._none.legion-daemon"
	none := onSubject(storedRates(t, streams), noneSubject)
	if len(none) == 0 {
		t.Fatalf("the none scope holds no message after the stop, want its leaving message")
	}
	last := none[len(none)-1].payload
	if !last.Leaving || callsBy(last)[githubrate.Other] != 1 {
		t.Fatalf("the none scope's last message is %+v (calls %v), want leaving true with the one call under %s counted after serving ended",
			last, callsBy(last), githubrate.Other)
	}
}

// watchedContext is serve's context as startRateEvents takes it, recording each read of its Done
// channel. A context made to end with it reads that channel as it is made (context.WithCancel
// registers with its parent), so a pass that ends with serving shows here at once, with no wait on
// the real clock, while one made from context.WithoutCancel never reads it.
type watchedContext struct {
	context.Context
	watched atomic.Bool
}

func (c *watchedContext) Done() <-chan struct{} {
	c.watched.Store(true)
	return c.Context.Done()
}

// A booted daemon stores its github_rate messages through its own workflow's wiring: the workflow
// opens its rate events beside its rate reading and runs them on its own NATS connection, so at
// the first whole minute after the boot the notification stream holds its none scope's message,
// of the daemon's project, whose process_started_at is after the test began, when the workflow
// started, and before the message's read_at.
func TestABootedDaemonStoresItsGithubRateMessages(t *testing.T) {
	// Not parallel: it sets the REST client transport of the whole process (githubrest.SetTransport, in the boot's countingTokens).
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	began := time.Now()
	github := rateStandInFor(t, map[string][]rateInstallation{
		"1": {{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}},
		"2": {{id: "87", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}},
	})
	url := testnats.URL(t)
	streams, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := streams.AddStream(&nats.StreamConfig{Name: githubrateevents.Stream, Subjects: rateNotificationSubjects}); err != nil {
		t.Fatalf("create the notification stream: %v", err)
	}
	readRateLane(t, streams)
	cfg := workflowConfig(t, url)
	cfg.GitHubApps = config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: github.key},
	}
	// Registered before the boot helper's cleanup: its cleanup cancels and joins the real daemon
	// first, while this test's NATS connection remains open for the final-message check.
	t.Cleanup(func() {
		const subject = "notifications.envoy.github_rate._none.legion-daemon"
		messages := onSubject(storedRates(t, streams), subject)
		if len(messages) == 0 || !messages[len(messages)-1].payload.Leaving {
			t.Errorf("the daemon's last none-scope message after graceful stop is %+v; want leaving=true", messages)
		}
	})
	tick := make(chan time.Time, 1)
	if err := bootsOrExitsOn(t, cfg, nil, github.url, 60*time.Second, quietLogger(), quickAppMints(), func(o *overrides) {
		o.rateEventsFirstTick = tick
	}); err != nil {
		t.Fatalf("boot = %v, want the daemon serving with a token manager of its own", err)
	}
	tick <- time.Now().Truncate(githubrateevents.Interval).Add(githubrateevents.Interval)

	const noneSubject = "notifications.envoy.github_rate._none.legion-daemon"
	var none []storedRate
	if !testwait.Holds(3*time.Minute, testwait.Poll, func() bool {
		none = onSubject(storedRates(t, streams), noneSubject)
		return len(none) > 0
	}) {
		t.Fatalf("the notification stream holds no message on %s three minutes after the boot: the workflow published no github_rate message", noneSubject)
	}
	payload := none[0].payload
	if !payload.ProcessStartedAt.After(began) || !payload.ProcessStartedAt.Before(payload.ReadAt) || payload.Project != cfg.Project {
		t.Fatalf("the booted daemon's message names process_started_at %s, read_at %s and project %q; want a start after the test began at %s and before read_at, and project %q",
			payload.ProcessStartedAt, payload.ReadAt, payload.Project, began.UTC(), cfg.Project)
	}
}

// A pass whose read of github_rate_installations fails keeps the set the last read that succeeded
// gave, so no installation gets a last message with leaving true for a minute the database did not
// answer: installation 42, released at 00:00, has one message at 00:01, one at 00:02 while the table
// cannot be read, and one at 00:03 once it can, each with leaving false and seq 1 to 3. And a
// release never moves an installation's last_seen_at back: one read at 23:00 the day before, written
// after the one read at 00:00, leaves 00:00.
func TestAFailedReadOfTheReleasesKeepsTheLastSetAndAReleaseNeverMovesBack(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	conn, streams := rateNotifications(t)
	released := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	record := recordRateReleases(pool, quietLogger())
	record(t.Context(), []appauth.Release{{AppID: "7", Installation: "42", Account: "acme", At: released}})
	record(t.Context(), []appauth.Release{{AppID: "7", Installation: "42", Account: "acme", At: released.Add(-time.Hour)}})
	var lastSeen time.Time
	if err := pool.QueryRow(t.Context(), `select last_seen_at from github_rate_installations where installation_id = 42`).Scan(&lastSeen); err != nil {
		t.Fatalf("read installation 42's row: %v", err)
	}
	if !lastSeen.Equal(released) {
		t.Fatalf("installation 42's last_seen_at = %s after an older release, want %s: a release never moves it back", lastSeen.UTC(), released)
	}

	commanded := config.GitHubApp{AppID: "7", TokenCommand: "true"}
	events := newRateEvents(githubrate.NewCounter(), pool, config.GitHubApps{Implement: commanded, Review: commanded}, "ACME", nil, quietLogger())
	pass, err := events.passOn(t.Context(), conn)
	if err != nil {
		t.Fatalf("the daemon's github_rate pass: %v", err)
	}
	once := func(at time.Time) {
		events.now = func() time.Time { return at }
		pass.Once(context.Background(), at)
	}
	once(released.Add(time.Minute))
	if _, err := pool.Exec(t.Context(), `alter table github_rate_installations rename to github_rate_installations_unread`); err != nil {
		t.Fatalf("take the table away: %v", err)
	}
	once(released.Add(2 * time.Minute))
	if _, err := pool.Exec(t.Context(), `alter table github_rate_installations_unread rename to github_rate_installations`); err != nil {
		t.Fatalf("put the table back: %v", err)
	}
	once(released.Add(3 * time.Minute))

	const installationSubject, appSubject = "notifications.envoy.github_rate.acme._", "notifications.envoy.github_rate._app.7"
	held := heldOn(t, streams, 3, appSubject)
	var got []string
	for _, stored := range onSubject(held, installationSubject) {
		got = append(got, strconv.FormatInt(stored.payload.Seq, 10)+" leaving="+strconv.FormatBool(stored.payload.Leaving))
	}
	if want := []string{"1 leaving=false", "2 leaving=false", "3 leaving=false"}; !slices.Equal(got, want) {
		t.Fatalf("installation 42's messages = %v, want %v: a minute whose read failed keeps the last set", got, want)
	}
}
