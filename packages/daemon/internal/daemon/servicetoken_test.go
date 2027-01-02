package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	tokenAccount  = "system:serviceaccount:legion-example:legion-daemon"
	tokenServices = "daemon/-/*=" + tokenAccount
	tokenUser     = "daemon/" + tokenAccount
)

func readServiceToken(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", false, time.Time{}, time.Time{}, errors.New("no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false, time.Time{}, time.Time{}, err
	}
	var claims struct {
		Sub      string `json:"sub"`
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", false, time.Time{}, time.Time{}, fmt.Errorf("claims: %w", err)
	}
	return claims.Sub, false, time.Unix(claims.Iat, 0), time.Unix(claims.Exp, 0), nil
}

type refusingVerifier struct {
	mu     sync.Mutex
	refuse int
}

func (v *refusingVerifier) refuseNext(n int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.refuse = n
}

func (v *refusingVerifier) verify(ctx context.Context, raw string) (string, bool, time.Time, time.Time, error) {
	v.mu.Lock()
	refuse := v.refuse > 0
	if refuse {
		v.refuse--
	}
	v.mu.Unlock()
	if refuse {
		return "", false, time.Time{}, time.Time{}, errors.New("the key set of the token's issuer could not be read")
	}
	return readServiceToken(ctx, raw)
}

func writeToken(t *testing.T, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o644); err != nil {
		t.Fatalf("write the token beside its file: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("rename the token over its file: %v", err)
	}
}

func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	writeToken(t, path, token)
	return path
}

func tokenHub(t *testing.T, verify testnatscallout.Verifier) (*testnatscallout.Hub, jetstream.Stream) {
	t.Helper()
	hub := testnatscallout.Start(t, tokenServices, verify)
	js, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	return hub, createDaemonNotificationStream(t, js)
}

type hubConnection struct {
	CID            uint64   `json:"cid"`
	Name           string   `json:"name"`
	AuthorizedUser string   `json:"authorized_user"`
	Subscriptions  []string `json:"subscriptions_list"`
}

func hubConnections(t *testing.T, hub *testnatscallout.Hub, query string) []hubConnection {
	t.Helper()
	monitor := hub.MonitorURL()
	if monitor == "" {
		t.Fatal("the hub's server is stopped: it has no monitoring endpoint to read")
	}
	response, err := http.Get(monitor + "/connz?" + query)
	if err != nil {
		t.Fatalf("read the hub's /connz?%s: %v", query, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the hub's /connz?%s answered %s", query, response.Status)
	}
	var connz struct {
		Connections []hubConnection `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&connz); err != nil {
		t.Fatalf("decode the hub's /connz?%s: %v", query, err)
	}
	return connz.Connections
}

func decidedConnections(t *testing.T, hub *testnatscallout.Hub) map[uint64]hubConnection {
	t.Helper()
	static := hub.StaticKeys()
	decided := map[uint64]hubConnection{}
	for _, each := range hubConnections(t, hub, "auth=true&state=all") {
		if !slices.Contains(static, each.AuthorizedUser) {
			decided[each.CID] = each
		}
	}
	return decided
}

func linesNaming(text string, words ...string) []string {
	var lines []string
	for line := range strings.SplitSeq(text, "\n") {
		lower := strings.ToLower(line)
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(lower, strings.ToLower(word)) }) {
			lines = append(lines, line)
		}
	}
	return lines
}

func tokenPermissionRefusals(logs *syncBuffer, hub *testnatscallout.Hub) string {
	lines := linesNaming(logs.String(), "NATS refused the daemon a permission")
	lines = append(lines, linesNaming(hub.ServerLog(), "Publish Violation")...)
	lines = append(lines, linesNaming(hub.ServerLog(), "Subscription Violation")...)
	return strings.Join(withoutEarlierDelete(lines), "\n")
}

func requireLogsNoToken(t *testing.T, logged, token string) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("the test's token has %d parts, want a JWT's three", len(parts))
	}
	for name, credential := range map[string]string{"the service token": token, "the service token's claims": parts[1]} {
		if strings.Contains(logged, credential) {
			t.Errorf("the daemon's log holds %s:\n%s", name, logged)
		}
	}
}

func requirePresentedTheFilesToken(t *testing.T, given []string, token string) {
	t.Helper()
	if len(given) == 0 {
		t.Fatal("the auth service was given no token: no CONNECT presented the daemon's service token")
	}
	for i, each := range given {
		if each != token {
			t.Errorf("CONNECT %d of %d presented a token the file never held", i+1, len(given))
		}
	}
}

func TestTheWorkflowConnectsThroughTheAuthServiceByItsServiceToken(t *testing.T) {
	t.Parallel()
	hub, stream := tokenHub(t, readServiceToken)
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
	conn := w.conn.Load()

	requirePresentedTheFilesToken(t, hub.Tokens(), token)
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatalf("the workflow connection's client id: %v", err)
	}
	name := natsauth.ConnectionName("legion-daemon "+cfg.Project, cfg.Revision)
	if listed := hubConnections(t, hub, "auth=true&cid="+strconv.FormatUint(cid, 10)); len(listed) != 1 || listed[0].AuthorizedUser != tokenUser || listed[0].Name != name {
		t.Fatalf("the hub lists the workflow connection as %+v, want one connection named %q authorized as %s", listed, name, tokenUser)
	}

	for _, consumer := range []string{dispatchGrantConsumer, wakeGrantConsumer, keptGrantConsumer} {
		if _, err := stream.Consumer(t.Context(), consumer); err != nil {
			t.Fatalf("the workflow's connect through the auth service created no %s: %v\n%s", consumer, err, tokenPermissionRefusals(logs, hub))
		}
	}
	if _, err := stream.Consumer(t.Context(), githubGrantConsumer); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("the auth service workflow created the retired GitHub durable or failed to read it: %v", err)
	}

	if refusals := tokenPermissionRefusals(logs, hub); refusals != "" {
		t.Fatalf("the daemon's connection was refused a permission:\n%s", refusals)
	}
	requireLogsNoToken(t, logs.String(), token)

	t.Run("control: no credential", func(t *testing.T) {
		control := grantWorkflow(t, &syncBuffer{})
		attempt, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		err := control.connect(attempt, cfg, natsConnection{})
		if err == nil {
			control.closeNATS()
			t.Fatal("the hub admitted the workflow's connection with no credential")
		}
		if !errors.Is(err, nats.ErrAuthorization) {
			t.Fatalf("the connect with no credential failed with %v, want the authorization violation", err)
		}
		testwait.Eventually(t, "the auth service counting a no_credential refusal", func() bool {
			return hub.Refused(t, "no_credential") >= 1
		})
	})
}

func TestABootedDaemonPresentsItsServiceTokenOnEveryConnectionThroughTheAuthService(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	hub, _ := tokenHub(t, readServiceToken)
	token := testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))
	cfg := workflowConfig(t, hub.URL())
	cfg.NatsDaemonServiceTokenFile = tokenFile(t, token)
	var out syncBuffer
	tokens, _ := appTokens(t, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) { installed(w) })
	if err := bootsOn(t, cfg, tokens, calls, 60*time.Second, slog.New(slog.NewTextHandler(&out, nil))); err != nil {
		t.Fatalf("boot with the service token = %v, want the daemon serving\nthe auth service's log:\n%s", err, hub.ServiceLog())
	}

	given := hub.Tokens()
	if len(given) == 0 || given[0] != token {
		t.Fatalf("the auth service was given %d tokens, the first of them not the file's; want the token the file holds first", len(given))
	}
	requirePresentedTheFilesToken(t, given, token)
	logged := out.String()
	want := `level=INFO msg="legion daemon connects to NATS" user=` + tokenAccount + ` paneUser=false seed=service-token scopedIntake=false`
	if strings.Count(logged, "legion daemon connects to NATS") != 1 || !strings.Contains(logged, want) {
		t.Errorf("log =\n%s\nwant exactly one line containing %s", logged, want)
	}
	requireLogsNoToken(t, logged, token)

	if refused := hub.Refused(t, "no_credential"); refused != 0 {
		t.Errorf("the auth service refused %d connections as no_credential, want none\n%s", refused, hub.ServiceLog())
	}
	decided := decidedConnections(t, hub)
	if len(decided) != len(given) {
		t.Errorf("the hub lists %d connections the auth service decided, open or closed, and the service was given %d tokens: one connection for each CONNECT that presented one",
			len(decided), len(given))
	}
	for _, each := range decided {
		if each.AuthorizedUser != tokenUser {
			t.Errorf("the hub lists connection %d %q authorized as %q; every connection but the hub's two static users' should be the daemon's, authorized as %s",
				each.CID, each.Name, each.AuthorizedUser, tokenUser)
		}
	}
}

func newScopedBusRig(t *testing.T, scope string) (*busRig, *testnatscallout.Hub) {
	t.Helper()
	cfg := workflowConfig(t, "")
	hub := testnatscallout.Start(t, "daemon/-/"+scope+"="+tokenAccount, readServiceToken,
		testnatscallout.DaemonProjects(tokenAccount, cfg.Project))
	return newScopedBusRigOn(t, cfg, hub), hub
}

func newScopedBusRigOn(t *testing.T, cfg config.Config, hub *testnatscallout.Hub) *busRig {
	t.Helper()
	cfg.NatsURLs = []string{hub.URL()}
	cfg.NatsDaemonServiceTokenFile = tokenFile(t, testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour)))
	cfg.ScopedNATSIntake = true
	js, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>", "private.*.notifications.>"},
	}); err != nil {
		t.Fatalf("create the notification stream: %v", err)
	}
	return newBusRigOn(newLiveProofThrough(t, cfg, js, true))
}

func showGatedRoot(r *busRig, issue int) {
	r.t.Helper()
	key := r.key(issue)
	r.gatedRoot(key, "spec-"+key, 1)
	r.board.sequence(key, "A1", 1)
	r.board.feed(key, 1)
	r.store(r.issueUpdated(key, "in_progress", 1))
}

func requireScopedIntake(r *busRig, hub *testnatscallout.Hub, issue int) {
	r.t.Helper()
	connections := func() []hubConnection {
		return slices.DeleteFunc(hubConnections(r.t, hub, "auth=true&subs=true"), func(c hubConnection) bool {
			return c.AuthorizedUser != tokenUser
		})
	}
	testwait.Eventually(r.t, "the daemon to connect to the hub", func() bool { return len(connections()) > 0 })
	key := r.key(issue)
	r.board.show(key, "backlog")
	event := r.storeNext(key, func(seq int64) busEvent { return r.issueUpdated(key, "backlog", seq) })
	r.applied(event)
	recorded := r.recorded(key)
	if recorded.StoppedBy != key || recorded.StopSeq != event.Seq || recorded.Status != "backlog" ||
		recorded.DispatchStatus != "backlog" || recorded.LastDispatchSeq != event.Seq {
		r.t.Fatalf("after dispatch-%d, %s is stopped by %q at %d, status %q, Dispatch status %q, cursor %d; want it stopped by itself at %d, backlog in both, cursor %d",
			event.ID, key, recorded.StoppedBy, recorded.StopSeq, recorded.Status, recorded.DispatchStatus, recorded.LastDispatchSeq, event.Seq, event.Seq)
	}

	rows, err := natsgrant.DaemonConsumers(r.cfg.Project)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, row := range rows {
		if !row.Intake {
			continue
		}
		testwait.Eventually(r.t, "the scoped daemon to pull from "+row.Name, func() bool {
			consumer, err := r.js.Consumer(r.t.Context(), "ENVOY_NOTIFICATIONS", row.Name)
			return err == nil && consumer.CachedInfo().NumWaiting > 0
		})
	}
	const report = "notifications.envoy.exceptions.notifications.role.LEGION.example"
	own, replies := natsgrant.InboxPrefix(tokenAccount)+".", 0
	for _, connection := range connections() {
		for _, subject := range connection.Subscriptions {
			if every, wildcard := strings.CutSuffix(subject, ">"); subject == report || wildcard && strings.HasPrefix(report, every) {
				r.t.Errorf("the daemon's connection %q subscribes %s, want no daemon to hear the report of a failed role message", connection.Name, subject)
			}
			if !strings.HasPrefix(subject, nats.InboxPrefix) {
				continue
			}
			replies++
			if !strings.HasPrefix(subject, own) {
				r.t.Errorf("the daemon's connection %q takes replies on %s, want every reply under %s", connection.Name, subject, own)
			}
		}
	}
	if replies == 0 {
		r.t.Error("the hub lists no reply subscription of the daemon")
	}
}

func TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"*", "-"} {
		t.Run("broker scope "+scope, func(t *testing.T) {
			t.Parallel()
			r, hub := newScopedBusRig(t, scope)
			for issue := 1; issue <= 2; issue++ {
				showGatedRoot(r, issue)
			}
			r.boot()
			if lines := linesNaming(r.logs.String(), "legion daemon connects to NATS", `"scopedIntake":true`); len(lines) != 1 {
				t.Errorf("the boot logs %d lines that say it connects to NATS with the scoped intake, want 1", len(lines))
			}
			requireScopedIntake(r, hub, 1)

			hub.StopServer(t)
			hub.StartServer(t)
			requireScopedIntake(r, hub, 2)

			refused := linesNaming(tokenPermissionRefusals(r.logs, hub), "violation")
			if scope == "*" {
				earlier := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + natsgrant.DaemonEarlierConsumers(r.cfg.Project)[0]
				refused = slices.DeleteFunc(refused, func(line string) bool { return strings.Contains(line, earlier) })
			}
			if len(refused) != 0 {
				t.Errorf("the hub refused the daemon:\n%s", strings.Join(refused, "\n"))
			}
		})
	}
}

func TestAScopedBootKeepsAdmissionHeldAfterARefusedRepositoryCut(t *testing.T) {
	t.Parallel()
	r, hub := newScopedBusRig(t, "-")
	const stream = "ENVOY_NOTIFICATIONS"
	const creates = "$JS.API.CONSUMER.CREATE." + stream + "."
	project := r.cfg.Project
	lane := consumernames.DaemonConsumerName(project, consumernames.DaemonPrivateProject)
	cut := creates + lane + "-probe-leader.private." + project + ".notifications.dispatch.project." + project + ".project.updated"
	upstream, err := url.Parse(hub.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := testnats.NewRefusingProxy(t, upstream.Host, cut)
	r.cfg.NatsURLs = []string{"nats://" + proxy.Addr}

	ctx := testwait.Context(t)
	conn := r.js.Conn()
	watch, err := conn.SubscribeSync(creates + ">")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watch.Unsubscribe() })
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	key := r.key(1)
	r.board.show(key, "todo")
	r.board.sequence(key, "A1", 1)
	r.board.feed(key, 1)
	r.boot(func(o *overrides) {
		o.readRetry = &bootprobe.Retry{Initial: 500 * time.Millisecond, Max: 2 * time.Second}
	})
	testwait.Eventually(t, "the recovery of the boot's owed repository to fail on its refused cut", func() bool {
		return slices.ContainsFunc(r.lines(notRecovered+"; recovering them again", map[string]any{
			"repositories": []string{liveRepo},
		}), func(line map[string]any) bool {
			cause, _ := line["error"].(string)
			return strings.Contains(cause, "read the committed stream cut with the stream leader")
		})
	})
	if calls := proxy.Refused(cut); calls == 0 {
		t.Fatal("the failed recovery never sent the cut that the proxy refuses")
	}
	if slices.Contains(slotHolders(t, r.st.Pool()), key) {
		t.Fatalf("%s was admitted after the repository's notification cut failed", key)
	}
	ack, err := r.js.Publish(ctx, "private.PEER.notifications.dispatch.issue.PEER-1.issue.updated", []byte(`{}`))
	if err != nil || ack.Stream != stream || ack.Sequence == 0 {
		t.Fatalf("the stream did not acknowledge an independent publish while recovery was blocked: ack %+v, error %v", ack, err)
	}
	proxy.Allow(cut)
	testwait.Eventually(t, key+" to hold a slot after the repository recovers", func() bool {
		return slices.Contains(slotHolders(t, r.st.Pool()), key)
	})
	testwait.Eventually(t, "the daemon to serve ready after recovery", func() bool {
		status, _ := r.d.request(http.MethodGet, "/readyz", nil, false)
		return status == http.StatusOK
	})
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _, err := watch.Pending()
	if err != nil {
		t.Fatal(err)
	}
	seenDurable, seenCut := false, false
	for range pending {
		msg, err := watch.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(msg.Subject, creates), ".")
		seenDurable = seenDurable || name == lane
		if !strings.HasSuffix(name, "-probe-leader") {
			continue
		}
		var request struct {
			Config jetstream.ConsumerConfig `json:"config"`
		}
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Fatal(err)
		}
		if request.Config.DeliverPolicy == jetstream.DeliverLastPolicy {
			t.Errorf("scoped boot recovery searched retained notifications through %s", name)
		}
		if msg.Subject == cut && request.Config.DeliverPolicy == jetstream.DeliverNewPolicy {
			seenCut = true
		}
	}
	if !seenDurable {
		t.Fatal("the notification watcher saw no request to open the private-project consumer at boot")
	}
	if !seenCut {
		t.Fatal("boot recovery admitted the issue without asking the stream leader for a new-delivery boundary")
	}
}

func TestTheBootWaitsOutARefusalOfItsServiceTokenThroughTheAuthService(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	verifier := &refusingVerifier{}
	verifier.refuseNext(3)
	hub, _ := tokenHub(t, verifier.verify)
	token := testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))
	cfg := workflowConfig(t, hub.URL())
	cfg.NatsDaemonServiceTokenFile = tokenFile(t, token)
	var out syncBuffer
	tokens, _ := appTokens(t, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) { installed(w) })

	readyEarly, stop, polled := make(chan int, 1), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(polled)
		for len(hub.Tokens()) < 4 {
			if response, err := pollClient.Get("http://127.0.0.1:" + strconv.Itoa(cfg.Port) + "/readyz"); err == nil {
				response.Body.Close()
				if presented := len(hub.Tokens()); response.StatusCode == http.StatusOK && presented < 4 {
					readyEarly <- presented
					return
				}
			}
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	var once sync.Once
	stopPolling := func() { once.Do(func() { close(stop); <-polled }) }
	defer stopPolling()

	err := bootsOn(t, cfg, tokens, calls, 60*time.Second, slog.New(slog.NewTextHandler(&out, nil)))
	stopPolling()
	if err != nil {
		t.Fatalf("boot whose token the auth service refuses three times = %v, want the daemon serving once it is admitted\n%s", err, out.String())
	}
	select {
	case presented := <-readyEarly:
		t.Fatalf("/readyz answered 200 with %d CONNECTs presented, before the token was admitted", presented)
	default:
	}
	given := hub.Tokens()
	if len(given) < 4 {
		t.Fatalf("the daemon presented its token %d times, want at least four: three refused, then admitted", len(given))
	}
	requirePresentedTheFilesToken(t, given, token)
	if refused := hub.Refused(t, "service_token_not_verified"); refused != 3 {
		t.Errorf("the auth service refused the token %d times, want the verifier's three\n%s", refused, hub.ServiceLog())
	}
	if waited := linesNaming(out.String(), "boot probe failed transiently", "connect Envoy NATS", "authorization violation"); len(waited) != 3 {
		t.Errorf("the boot logged %d refused attempts of its NATS connect naming the refusal, want 3\n%s", len(waited), out.String())
	}
	requireLogsNoToken(t, out.String(), token)
}

func TestCheckStartNamesTheAccountOfTheDaemonsServiceToken(t *testing.T) {
	// Not parallel: it calls t.Setenv (LEGION_OMP_PATH), since CheckStart resolves Oh My Pi from the process's own environment (os.Getenv), as `legion config check` does.
	omp, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_OMP_PATH", omp)
	paneSeed, paneUser := testnkeys.User(t)
	daemonSeed, daemonUser := testnkeys.User(t)
	token := testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))
	file := tokenFile(t, token)
	for _, tc := range []struct {
		name                  string
		tokenFile, daemonSeed string
		env                   map[string]string
		want                  CheckedNATS
	}{
		{name: "the service token by its key", tokenFile: file,
			want: CheckedNATS{PaneUser: paneUser, DaemonServiceAccount: tokenAccount}},
		{name: "the service token by its variable", env: map[string]string{"NATS_DAEMON_SERVICE_TOKEN_FILE": file},
			want: CheckedNATS{PaneUser: paneUser, DaemonServiceAccount: tokenAccount}},
		{name: "a daemon seed", daemonSeed: daemonSeed,
			want: CheckedNATS{PaneUser: paneUser, DaemonUser: daemonUser}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, paneSeed+"\n")
			cfg.NatsDaemonServiceTokenFile = tc.tokenFile
			if tc.daemonSeed != "" {
				cfg.NatsDaemonNkeySeedFile = testnkeys.SeedFile(t, tc.daemonSeed+"\n")
			}

			checked, _, err := CheckStart(cfg, tmuxCheckEnviron(cfg.StateDir, tc.env), "")

			printed := fmt.Sprintf("%+v", checked)
			for name, credential := range map[string]string{"the service token": token, "the daemon seed": daemonSeed, "the pane seed": paneSeed} {
				if strings.Contains(printed, credential) {
					t.Fatalf("CheckStart answered %s", name)
				}
			}
			if err != nil || checked != tc.want {
				t.Fatalf("CheckStart = %+v, %v; want %+v", checked, err, tc.want)
			}
		})
	}
}
