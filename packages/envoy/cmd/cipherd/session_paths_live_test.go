//go:build unix

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testpool"
)

const (
	pathHubAudience = "envoy-nats"
	pathOperator    = "system:serviceaccount:envoy-operator:envoy-operator"
	pathInstall     = "example-host 1.2.3"
	offersNative    = "BROKER_NATS_SESSION_PROFILES=legacy,native"
	startsOnNative  = "BROKER_NATS_NEW_SESSION_PATH=native"
	restores        = "BROKER_NATS_SESSION_PROFILES=restore"
)

type pathStand struct {
	server                   *testnats.Server
	hub, databaseURL, binary string
	keys                     testnats.CalloutKeys
	env                      []string
	cluster                  *oidctest.Issuer
	key                      *oidctest.Key
	brokers                  []*brokerProcess
	contexts, presented      sync.Map
	paths                    func() sessionpath.Store
	fromPathLasts            string
}

func pathBuild(fromPathLasts string) cmdtest.Command { return timedBuild("5s", "2s", fromPathLasts) }

func timedBuild(login, reserve, fromPathLasts string) cmdtest.Command {
	return cmdtest.Command{
		Name: "cipherd-test-native",
		Flags: []string{"-tags", "cipher_test_time_unit", "-ldflags",
			"-X github.com/sjawhar/envoy/internal/cipher/natscallout.sessionLifeBuild=" + login +
				" -X github.com/sjawhar/envoy/internal/cipher/sessionlist.reserveBuild=" + reserve +
				" -X github.com/sjawhar/envoy/internal/cipher/sessionpath.fromPathLastsBuild=" + fromPathLasts +
				" -X github.com/sjawhar/envoy/internal/cipher/ends.lastsElsewhereBuild=" + fromPathLasts},
	}
}

func deployedTimesBuild() cmdtest.Command {
	return cmdtest.Command{Name: "cipherd-test-time-unit", Flags: []string{"-tags", "cipher_test_time_unit"}}
}

func fromPathLastsOf(build cmdtest.Command) string {
	_, set, _ := strings.Cut(strings.Join(build.Flags, " "), "sessionpath.fromPathLastsBuild=")
	lasts, _, _ := strings.Cut(set, " ")
	return lasts
}

func pathsOf(t *testing.T, databaseURL string) func() sessionpath.Store {
	t.Helper()
	return sync.OnceValue(func() sessionpath.Store {
		pool, err := testpool.NewPool(context.Background(), databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		var schema string
		if err := pool.QueryRow(t.Context(), `select current_schema()`).Scan(&schema); err != nil {
			t.Fatal(err)
		}
		return sessionpath.Store{Pool: pool, Schema: schema}
	})
}

func newPathStand(t *testing.T) *pathStand {
	t.Helper()
	return newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
}

func newPathStandWithDeployedTimes(t *testing.T) *pathStand {
	t.Helper()
	return newPathStandOn(t, storetest.URL(t), deployedTimesBuild())
}

func newPathStandOn(t *testing.T, databaseURL string, build cmdtest.Command, observers ...testnats.StaticUser) *pathStand {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	server, hub := testnats.StartWithCalloutServer(t, keys, observers...)
	s := newPathStandAt(t, databaseURL, build, keys, hub)
	s.server = server
	return s
}

func newPathStandAt(t *testing.T, databaseURL string, build cmdtest.Command, keys testnats.CalloutKeys, hub string) *pathStand {
	t.Helper()
	cluster, github := oidctest.New(t), oidctest.New(t)
	key := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	s := &pathStand{
		hub: hub, databaseURL: databaseURL, keys: keys, cluster: cluster, key: key,
		binary: cmdtest.BuildCommand(t, build), paths: pathsOf(t, databaseURL), fromPathLasts: fromPathLastsOf(build),
	}
	s.env = append(append(exchangeEnv(t, s.databaseURL, cluster, github, longAccessSeconds), calloutSeedEnv(t, keys)...),
		giveUpLine(t), "BROKER_NATS_URLS="+s.hub, "BROKER_NATS_K8S_AUDIENCE="+pathHubAudience,
		"BROKER_NATS_SERVICES=operator/-/*="+pathOperator, "BROKER_NATS_NATIVE_INSTALL="+pathInstall)
	return s
}

func (s *pathStand) start(t *testing.T, settings ...[]string) {
	t.Helper()
	s.startUntilAnswering(t, s.hub, settings...)
}

func (s *pathStand) startUntilAnswering(t *testing.T, servers string, settings ...[]string) {
	t.Helper()
	for _, broker := range s.brokers {
		stopBroker(t, broker)
	}
	s.brokers = nil
	for _, own := range settings {
		s.brokers = append(s.brokers, startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, own)}))
	}
	for _, broker := range s.brokers {
		broker.AwaitRecord(t, "broker: the NATS auth service is answering", map[string]any{"servers": servers})
	}
}

func (s *pathStand) platformToken(t *testing.T, account string) string {
	t.Helper()
	claims := s.cluster.Claims(account, pathHubAudience)
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(time.Hour).Unix()
	return s.cluster.Mint(t, s.key, claims)
}

func (s *pathStand) operatorToken(t *testing.T) string {
	t.Helper()
	return s.platformToken(t, pathOperator)
}

type pathAsked struct {
	Transfer string `json:"transfer,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"`
	Place    int    `json:"place,omitempty"`
	After    string `json:"after,omitempty"`
}

func moveID(move int) string { return fmt.Sprintf("%032x", move) }

func (s *pathStand) ask(t *testing.T, session string, asked pathAsked) (int, map[string]any) {
	t.Helper()
	return s.askOf(t, s.brokers[0], session, asked)
}

func (s *pathStand) askOf(t *testing.T, broker *brokerProcess, session string, asked pathAsked) (int, map[string]any) {
	t.Helper()
	return s.askAs(t, broker, s.operatorToken(t), session, asked)
}

func (s *pathStand) askAs(t *testing.T, broker *brokerProcess, bearer, session string, asked pathAsked) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(asked)
	if err != nil {
		t.Fatal(err)
	}
	return newPlainBroker(broker.Addr).callAs(t, http.MethodPut, "/v1/nats/sessions/"+session+"/path", bearer, "application/json", string(body))
}

const pathAskEvery = 250 * time.Millisecond

// tryChange makes a change in the store of the stand's brokers, since their route takes none but a restore's.
// The path before it then lasts as long as those brokers let it last, and not for this process's own time.
func (s *pathStand) tryChange(t *testing.T, session string, asked pathAsked) (sessionpath.Changed, *sessionpath.ChangeRefused) {
	t.Helper()
	ctx, store, rules := testwait.Context(t), s.paths(), sessionpath.Rules{Offer: sessionpath.Offered}
	if asked.From == sessionpath.FromAny && asked.After == "" {
		rules.Offer = sessionpath.Restoring
	}
	if asked.After == "" && (asked.From == "legacy" || asked.From == "native") {
		state, err := store.Read(ctx, session)
		if err != nil {
			t.Fatal(err)
		}
		if asked.After = state.Link; asked.After == "" {
			asked.After = strings.Repeat("0", 64)
		}
	}
	changed, refused, err := store.Change(ctx, rules, sessionpath.ChangeRequest{
		Session: session, Transfer: asked.Transfer, From: asked.From, To: asked.To, After: asked.After, Place: int64(asked.Place),
		By: pathOperator, Operator: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if refused == nil && changed.Change != nil && rules.Offer != sessionpath.Restoring && s.fromPathLasts != "" {
		if err := store.Pool.QueryRow(ctx, `update session_path_changes set from_path_ends = at + $3::text::interval
			where session = $1 and place = $2 returning from_path_ends`, session, changed.Change.Place, s.fromPathLasts).Scan(&changed.Change.FromPathEnds); err != nil {
			t.Fatal(err)
		}
	}
	return changed, refused
}

func (s *pathStand) change(t *testing.T, session string, asked pathAsked) sessionpath.Changed {
	t.Helper()
	changed, refused := s.tryChange(t, session, asked)
	if refused != nil || changed.Path != asked.To {
		t.Fatalf("the change of %s to %s = %+v, refused as %+v, want that path", session, asked.To, changed, refused)
	}
	return changed
}

func (s *pathStand) moved(t *testing.T, session string, asked pathAsked) {
	t.Helper()
	testwait.UntilPolling(t, pathAskEvery, "the end of the path before the change", func() (sessionpath.Changed, bool) {
		changed := s.change(t, session, asked)
		return changed, changed.Change == nil || changed.FromPathEnded
	})
}

func (s *pathStand) move(t *testing.T, session string, asked pathAsked) {
	t.Helper()
	testwait.UntilPolling(t, pathAskEvery, "the change of "+session+" to "+asked.To, func() (*sessionpath.ChangeRefused, bool) {
		changed, refused := s.tryChange(t, session, asked)
		if refused != nil && refused.Code == sessionpath.RefusedChangeOpen {
			return refused, false
		}
		if refused != nil || changed.Path != asked.To {
			t.Fatalf("the change of %s to %s = %+v, refused as %+v, want that path", session, asked.To, changed, refused)
		}
		return nil, true
	})
}

func (s *pathStand) stored(t *testing.T, session string) string {
	t.Helper()
	status, answer := newPlainBroker(s.brokers[0].Addr).callAs(t, http.MethodGet, "/v1/nats/sessions/"+session+"/path", s.operatorToken(t), "", "")
	path, _ := answer["path"].(string)
	if status != http.StatusOK || path == "" {
		t.Fatalf("the stored path of %s = %d %v, want 200 with a path", session, status, answer)
	}
	return path
}

type storedPathAnswer struct{ path, problem, install, differs string }

func (s *pathStand) storedPathOf(t *testing.T, broker *brokerProcess, token string, serves ...string) storedPathAnswer {
	t.Helper()
	live := newPlainBroker(broker.Addr)
	status, answer := live.post(t, live.plain, "/v1/oauth/introspect",
		url.Values{"token": {token}, oauthwire.FormPath: {oauthwire.FormPathStored}, oauthwire.FormServes: serves}, accountToken(t, s.cluster, s.key, listenerAccount))
	if status != http.StatusOK || answer["active"] != true {
		t.Fatalf("the listener's introspection = %d %v, want 200 with a live token", status, answer)
	}
	field := func(name string) string {
		text, _ := answer[name].(string)
		return text
	}
	return storedPathAnswer{field("envoy_stored_path"), field("envoy_path_problem"), field("envoy_path_install"), field("envoy_list_differs")}
}

type pathSession struct {
	*pathStand
	name, account string
	proof         *ecdsa.PrivateKey
	now           func() time.Time
	clockRate     int
}

func (s *pathStand) session(t *testing.T, name string) pathSession {
	t.Helper()
	return s.sessionOf(t, podAccount, name)
}

func (s *pathStand) sessionOf(t *testing.T, account, name string) pathSession {
	t.Helper()
	p := pathSession{pathStand: s, name: name, account: account, proof: proofKey(t)}
	newLiveBroker(s.brokers[0].Addr, p.proof).registered(t, mintPodToken(t, s.cluster, s.key, account, enrolmentAudience, "pod-of-"+name),
		name, accountToken(t, s.cluster, s.key, registrarAccount))
	return p
}

func (p pathSession) podToken(t *testing.T) string {
	t.Helper()
	return mintPodToken(t, p.cluster, p.key, p.account, exchangeAudience, "pod-of-"+p.name)
}

func (p pathSession) form(t *testing.T, replaces ...string) url.Values {
	t.Helper()
	form := with(exchangeForm(p.podToken(t), p.name), oauthwire.FormPaths, "legacy native")
	if len(replaces) > 0 {
		form.Set(oauthwire.FormReplaces, strings.Join(replaces, " "))
	}
	return form
}

func (p pathSession) token(t *testing.T, broker *brokerProcess, replaces ...string) (token, path, problem string) {
	t.Helper()
	return p.tokenFor(t, broker, p.form(t, replaces...))
}

func (p pathSession) releasedToken(t *testing.T, broker *brokerProcess) string {
	t.Helper()
	token, path, problem := p.tokenFor(t, broker, exchangeForm(p.podToken(t), p.name))
	if path != "" || problem != "" {
		t.Errorf("a request without the paths' field is answered the path %q and the problem %q, want neither", path, problem)
	}
	return token
}

func (p pathSession) tokenFor(t *testing.T, broker *brokerProcess, form url.Values) (token, path, problem string) {
	t.Helper()
	status, answer := newLiveBroker(broker.Addr, p.proof).exchange(t, form)
	token, _ = answer["access_token"].(string)
	path, _ = answer["envoy_path"].(string)
	problem, _ = answer["envoy_path_problem"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the token request of %s = %d with an access token %t, want 200 with one", p.name, status, token != "")
	}
	p.keepContext(t, token, answer)
	return token, path, problem
}

func (p pathSession) keepContext(t *testing.T, token string, answer map[string]any) {
	t.Helper()
	stated, err := json.Marshal(answer[oauthwire.ExtraAuthority])
	if err != nil {
		t.Fatal(err)
	}
	var authority native.TokenAnswer
	if err := json.Unmarshal(stated, &authority); err != nil {
		t.Fatalf("the token request of %s is answered an authority that cannot be read: %v", p.name, err)
	}
	if !native.ValidNativeSessionID(p.name) {
		return
	}
	contextID, err := authority.ContextID(p.name)
	if err != nil {
		t.Fatal(err)
	}
	p.contexts.Store(token, contextID)
}

func (p pathSession) contextOf(token string) (string, error) {
	kept, _ := p.contexts.Load(token)
	contextID, ok := kept.(string)
	if !ok {
		return "", fmt.Errorf("the test kept no context of the token that %s presents", p.name)
	}
	return contextID, nil
}

func (p pathSession) presents(conn *nats.Conn, contextID func() (string, error)) {
	p.presented.Store(conn, contextID)
}

func (p pathSession) contextAt(conn *nats.Conn) (string, error) {
	presented, _ := p.presented.Load(conn)
	contextID, ok := presented.(func() (string, error))
	if !ok {
		return "", fmt.Errorf("the test does not know what a connection of %s presents", p.name)
	}
	return contextID()
}

func (p pathSession) signIn(token string) (*nats.Conn, error) { return p.signInAt(p.hub, token) }

func (p pathSession) signInAt(hub, token string) (*nats.Conn, error) {
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(p.proof, token, string(nonce))
		return []byte(proof), err
	}
	conn, err := nats.Connect(hub, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
		nats.Timeout(10*time.Second), nats.NoReconnect())
	if err == nil {
		p.presents(conn, func() (string, error) { return p.contextOf(token) })
	}
	return conn, err
}

type signedIn struct {
	conn *nats.Conn
	err  error
	took time.Duration
}

func (p pathSession) signInMeanwhile(token string) <-chan signedIn {
	return p.signInMeanwhileAt(p.hub, token)
}

func (p pathSession) signInMeanwhileAt(hub, token string) <-chan signedIn {
	in := make(chan signedIn, 1)
	go func() {
		began := time.Now()
		conn, err := p.signInAt(hub, token)
		in <- signedIn{conn, err, time.Since(began)}
	}()
	return in
}

func (p pathSession) requireRefused(t *testing.T, in signedIn, when string) {
	t.Helper()
	if in.err == nil {
		in.conn.Close()
		t.Errorf("the hub admitted %s %s", p.name, when)
	} else if !errors.Is(in.err, nats.ErrAuthorization) {
		t.Errorf("the sign-in of %s %s ended with %v, want the hub's refusal", p.name, when, in.err)
	}
}

func (p pathSession) refused(t *testing.T, token, when string) {
	t.Helper()
	p.requireRefused(t, testwait.Receive(t, "the hub's answer to "+p.name, p.signInMeanwhile(token)), when)
}

func (p pathSession) pathOf(conn *nats.Conn) (string, error) {
	grant, err := natsgrant.Session(p.name)
	if err != nil {
		return "", err
	}
	contextID, err := p.contextAt(conn)
	if err != nil {
		return "", err
	}
	heartbeatAnswers, err := native.SessionServiceReplyPrefix(p.name, contextID)
	if err != nil {
		return "", err
	}
	for _, probe := range []struct{ path, subject string }{
		{"native", heartbeatAnswers + ".>"},
		{"legacy", strings.TrimSuffix(grant.Subscribe[0], ".>")},
	} {
		sub, err := conn.SubscribeSync(probe.subject)
		if err != nil {
			return "", err
		}
		if err := conn.FlushTimeout(5 * time.Second); err != nil {
			return "", err
		}
		if last := conn.LastError(); last == nil || !strings.Contains(last.Error(), probe.subject) {
			return probe.path, sub.Unsubscribe()
		}
	}
	return "", nil
}

func (s *pathStand) unreadPaths(t *testing.T) float64 {
	t.Helper()
	return s.decided(t, "path_try_again")
}

// unreadSignIns counts the sign-ins that ended because a read of the session's path or of its end ran out of time.
func (s *pathStand) unreadSignIns(t *testing.T) float64 {
	t.Helper()
	return s.decided(t, "path_try_again", "login_database_unread")
}

func (s *pathStand) decided(t *testing.T, decisions ...string) float64 {
	t.Helper()
	count := 0.0
	for _, broker := range s.brokers {
		for labels, refused := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
			if slices.ContainsFunc(decisions, func(decision string) bool { return strings.Contains(labels, `"`+decision+`"`) }) {
				count += refused
			}
		}
	}
	return count
}

func (s *pathStand) refusedUnread(t *testing.T, before float64) bool {
	t.Helper()
	return testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool { return s.unreadSignIns(t) > before })
}

func (p pathSession) missedItsPath(t *testing.T, before float64, waited time.Duration) bool {
	t.Helper()
	missed := p.refusedUnread(t, before)
	if missed && waited < hubPathLimit {
		t.Fatalf("%s was refused as unread after %s, before a read of its path or its end could run out of its time", p.name, waited)
	}
	return missed
}

func (p pathSession) letIn(t *testing.T, signIn func() (*nats.Conn, error)) *nats.Conn {
	t.Helper()
	var conn *nats.Conn
	testwait.WithinPolling(t, time.Minute, pathAskEvery, p.name+" to be admitted at the hub", func() bool {
		unread, began := p.unreadSignIns(t), time.Now()
		var err error
		if conn, err = signIn(); err == nil {
			return true
		}
		took := time.Since(began)
		if !p.missedItsPath(t, unread, took) {
			t.Fatalf("%s was refused at the hub: %v", p.name, err)
		}
		t.Logf("%s signs in again: the auth service could not read its path or its end after %s", p.name, took)
		return false
	})
	t.Cleanup(conn.Close)
	return conn
}

func (p pathSession) admitted(t *testing.T, token, want string) *nats.Conn {
	t.Helper()
	return p.admittedAt(t, p.hub, token, want)
}

func (p pathSession) admittedAt(t *testing.T, hub, token, want string) *nats.Conn {
	t.Helper()
	conn := p.letIn(t, func() (*nats.Conn, error) { return p.signInAt(hub, token) })
	if got, err := p.pathOf(conn); err != nil || got != want {
		t.Fatalf("%s has the rights of the path %q (%v), want %q", p.name, got, err, want)
	}
	return conn
}

func (p pathSession) admittedOn(t *testing.T, broker *brokerProcess, want string) *nats.Conn {
	t.Helper()
	token, told, problem := p.token(t, broker)
	if told != want || problem != "" {
		t.Fatalf("a token of %s names the path %q and the problem %q, want %q and none", p.name, told, problem, want)
	}
	return p.admitted(t, token, want)
}

func (p pathSession) requireAdmittedOn(t *testing.T, want string) {
	t.Helper()
	p.admittedOn(t, p.brokers[0], want).Close()
}

func TestTwoAuthProcessesKeepOnePathForASessionWhateverTheirSettingsSay(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative}, []string{offersNative})
	var sessions []pathSession
	stored := map[string]string{}
	pairs := 0
	for len(sessions) < 8 {
		pairs++
		p := s.session(t, fmt.Sprintf("ses_first_%d", pairs))
		type attempt struct {
			token, told string
			conn        *nats.Conn
			err         error
		}
		attempts := make([]attempt, len(s.brokers))
		for k, want := range []string{"native", "legacy"} {
			a := &attempts[k]
			if a.token, a.told, _ = p.token(t, s.brokers[k]); a.told != want {
				t.Fatalf("process %d told %s the path %q before its first connection, want its own setting's, %q", k, p.name, a.told, want)
			}
		}
		unread := s.unreadSignIns(t)
		var together sync.WaitGroup
		for k := range attempts {
			together.Go(func() { attempts[k].conn, attempts[k].err = p.signIn(attempts[k].token) })
		}
		together.Wait()
		if attempts[0].err != nil && attempts[1].err != nil && s.refusedUnread(t, unread) {
			continue
		}
		sessions = append(sessions, p)
		stored[p.name] = s.stored(t, p.name)
		admitted := 0
		for k := range attempts {
			a := attempts[k]
			if a.err != nil {
				continue
			}
			admitted++
			if got, err := p.pathOf(a.conn); err != nil || got != a.told || got != stored[p.name] {
				t.Errorf("%s was told %s and has the rights of %q (%v), and %s is stored; want the same path three times", p.name, a.told, got, err, stored[p.name])
			}
			a.conn.Close()
		}
		if admitted != 1 {
			t.Errorf("%d of the two first connections of %s were admitted, want one: %v and %v", admitted, p.name, attempts[0].err, attempts[1].err)
		}
	}
	for k, broker := range s.brokers {
		if len(scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total")) == 0 {
			t.Errorf("process %d decided no sign-in, so this run says nothing about two processes", k)
		}
	}
	for _, later := range []struct {
		name     string
		settings []string
	}{
		{"new sessions start on legacy", []string{offersNative}},
		{"new sessions start on native", []string{offersNative, startsOnNative}},
		{"native is not offered", nil},
	} {
		s.start(t, later.settings, later.settings)
		for _, p := range sessions {
			t.Run(later.name+"/"+p.name, func(t *testing.T) { p.requireAdmittedOn(t, stored[p.name]) })
		}
	}
}

func (p pathSession) client(t *testing.T, broker *brokerProcess) *cipherclient.Client {
	t.Helper()
	return p.clientAt(t, "http://"+broker.Addr)
}

func (p pathSession) clientAt(t *testing.T, brokerURL string) *cipherclient.Client {
	t.Helper()
	return p.clientOf(t, brokerURL, p.podToken(t))
}

// clientOf is the client of p's program that trades the pod token podToken at brokerURL.
func (p pathSession) clientOf(t *testing.T, brokerURL, podToken string) *cipherclient.Client {
	t.Helper()
	identity := filepath.Join(t.TempDir(), "identity")
	if err := os.WriteFile(identity, []byte(podToken), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(brokerURL), Key: p.proof, Subject: cipherclient.NewProjectedToken(identity),
		Session: p.name, Paths: []string{"legacy", "native"}, Now: p.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func (p pathSession) program(t *testing.T, client *cipherclient.Client, options ...nats.Option) *nats.Conn {
	t.Helper()
	return p.programAt(t, p.hub, client, options...)
}

func (p pathSession) programAt(t *testing.T, hub string, client *cipherclient.Client, options ...nats.Option) *nats.Conn {
	t.Helper()
	option, keeper := natscred.Session(client)
	keptOnceIn := func(o *nats.Options) error {
		connected := o.ConnectedCB
		o.ConnectedCB = func(conn *nats.Conn) {
			if connected != nil {
				connected(conn)
			}
			go keeper.Keep(t.Context(), conn)
		}
		return nil
	}
	options = append(options, nats.IgnoreAuthErrorAbort(), nats.MaxReconnects(-1), nats.ReconnectWait(time.Second), nats.Timeout(10*time.Second), keptOnceIn, option)
	conn := p.letIn(t, func() (*nats.Conn, error) {
		conn, err := nats.Connect(hub, options...)
		if err != nil {
			keeper.Failed(err)
		}
		return conn, err
	})
	p.presents(conn, func() (string, error) {
		token, err := client.Token(t.Context())
		if err != nil {
			return "", err
		}
		authority, err := token.Authority()
		if errors.Is(err, cipherclient.ErrNoAuthority) {
			return p.contextOf(token.AccessToken)
		}
		if err != nil {
			return "", err
		}
		return authority.ContextID(p.name)
	})
	return conn
}

func (p pathSession) awaitBackOn(t *testing.T, conn *nats.Conn, want string) {
	t.Helper()
	testwait.Until(t, "the program of "+p.name+" to come back on "+want, func() (string, bool) {
		if !conn.IsConnected() {
			return "not connected: " + fmt.Sprint(conn.LastError()), false
		}
		got, err := p.pathOf(conn)
		return fmt.Sprintf("%q (%v)", got, err), err == nil && got == want
	})
}

func TestAMovedSessionsProgramComesBackOnItsNewPathByItself(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	p := s.session(t, "ses_moved")
	client := p.client(t, s.brokers[1])
	conn := p.program(t, client)

	if got, err := p.pathOf(conn); err != nil || got != "legacy" {
		t.Fatalf("before its move the program has the rights of %q (%v), want legacy", got, err)
	}
	asked := time.Now()
	s.moved(t, p.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	p.awaitBackOn(t, conn, "native")
	if took := time.Since(asked); took > time.Minute {
		t.Errorf("the program was back on its new path %s after the move was asked for, want one minute at most", took)
	}
	if held, err := client.Token(t.Context()); err != nil || held.Path != "native" || time.Until(held.Expiry) < longAccessSeconds*time.Second/2 {
		t.Errorf("the program holds a token for %+v (%v), want a new one that names native", held, err)
	}
}

var pathTables = []string{"session_paths", "session_path_changes", "session_path_refusals"}

func (s *pathStand) copyPathTables(t *testing.T, restore bool) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, table := range pathTables {
		statement := `create table backup_of_` + table + ` as table ` + table
		if restore {
			if _, err := conn.Exec(t.Context(), `truncate `+table); err != nil {
				t.Fatal(err)
			}
			statement = `insert into ` + table + ` table backup_of_` + table
		}
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *pathStand) holdWriters(t *testing.T, key ed25519.PrivateKey) {
	t.Helper()
	const holdID = "restore-1"
	for before, step := range []struct {
		method, path, phase, holdID, gen string
		names                            int
	}{
		{http.MethodPost, "/v1/nats-hold/restore", "released", "", "gen", 1},
		{http.MethodPut, "/v1/nats-hold", "prepare", holdID, "expected_gen", 1},
		{http.MethodPut, "/v1/nats-hold", "held", holdID, "expected_gen", 2},
	} {
		signedAt := time.Now().UTC().Truncate(time.Microsecond)
		sig, err := signedrecord.Sign(key, signedrecord.HoldRow(uint64(before+1), step.phase, step.holdID, signedAt))
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(map[string]any{
			step.gen: step.names, "phase": step.phase, "hold_id": step.holdID, "reason": "a restore",
			"signed_at": signedAt.Format(time.RFC3339Nano), "sig": sig,
		})
		if err != nil {
			t.Fatal(err)
		}
		if status, answer := newPlainBroker(s.brokers[0].Addr).callAs(t, step.method, step.path, s.operatorToken(t), "application/json", string(body)); status != http.StatusOK {
			t.Fatalf("the writers' hold at %s = %d %v, want 200", step.phase, status, answer)
		}
	}
}

func (s *pathStand) requireOperatorWritesAndReads(t *testing.T) {
	t.Helper()
	operator, err := nats.Connect(s.hub, nats.UserInfo(natscred.ServiceUser, s.operatorToken(t)), nats.CustomInboxPrefix(natsgrant.OperatorInbox),
		nats.NoReconnect(), nats.Timeout(10*time.Second))
	if err != nil {
		t.Fatalf("the operator cannot connect: %v", err)
	}
	defer operator.Close()
	type answer struct {
		Error   *struct{ Description string } `json:"error"`
		Config  struct{ Name string }         `json:"config"`
		Streams []string                      `json:"streams"`
	}
	request := func(subject, body string) answer {
		t.Helper()
		reply, err := operator.RequestWithContext(testwait.Context(t), subject, []byte(body))
		if err != nil {
			t.Fatalf("the operator's request %s: %v (%v)", subject, err, operator.LastError())
		}
		var got answer
		if err := json.Unmarshal(reply.Data, &got); err != nil || got.Error != nil {
			t.Fatalf("the hub answered the operator's request %s with %s (%v)", subject, reply.Data, err)
		}
		return got
	}
	const stream = natsgrant.HoldBarrierStream
	written := request("$JS.API.STREAM.CREATE."+stream, `{"name":"`+stream+`","subjects":["_`+stream+`.restore-1"],"storage":"memory","num_replicas":1,"max_msgs":1}`)
	if written.Config.Name != stream {
		t.Errorf("the hub answered the operator's write with the stream %q, want %q", written.Config.Name, stream)
	}
	if read := request("$JS.API.STREAM.NAMES", ""); !slices.Contains(read.Streams, stream) {
		t.Errorf("the hub answered the operator's read with the streams %q, want %q among them", read.Streams, stream)
	}
}

func TestAfterARestoreNoSessionIsInBeforeTheOperatorSetItsPath(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative}, []string{offersNative})
	type kept struct{ token, told string }
	fromBefore := map[string]kept{}
	begin := func(t *testing.T, p pathSession, broker int, replaces ...string) {
		t.Helper()
		token, told, _ := p.token(t, s.brokers[broker], replaces...)
		p.admitted(t, token, told).Close()
		fromBefore[p.name] = kept{token, told}
	}
	there := func(move int) pathAsked { return pathAsked{Transfer: moveID(move), From: "legacy", To: "native"} }
	back := func(move int) pathAsked { return pathAsked{Transfer: moveID(move), From: "native", To: "legacy"} }
	givenUp := func(t *testing.T, p pathSession, move int) {
		t.Helper()
		if changed, refused := s.tryChange(t, p.name, there(move)); refused == nil || refused.Code != sessionpath.RefusedOtherPath {
			t.Errorf("%s: the move that is given up = %+v, refused as %+v, want the refusal other_path", p.name, changed, refused)
		}
	}
	rows := []struct {
		name          string
		before, after func(*testing.T, pathSession)
		told          string
		session       pathSession
	}{
		{name: "moved", before: func(t *testing.T, p pathSession) { begin(t, p, 1) },
			after: func(t *testing.T, p pathSession) { s.move(t, p.name, there(1)) }, told: "legacy"},
		{name: "began-and-moved", after: func(t *testing.T, p pathSession) {
			begin(t, p, 1)
			s.move(t, p.name, there(3))
		}, told: "legacy"},
		{name: "began-on-native", after: func(t *testing.T, p pathSession) { begin(t, p, 0) }, told: "native"},
		{name: "successor-of-a-moved-one", after: func(t *testing.T, p pathSession) { begin(t, p, 1, "ses_moved") }, told: "native"},
		{name: "moved-and-a-later-move-given-up", before: func(t *testing.T, p pathSession) { begin(t, p, 1) },
			after: func(t *testing.T, p pathSession) {
				s.move(t, p.name, there(5))
				givenUp(t, p, 6)
			}, told: "legacy"},
		{name: "began-on-native-and-a-move-given-up", after: func(t *testing.T, p pathSession) {
			begin(t, p, 0)
			givenUp(t, p, 7)
		}, told: "native"},
		{name: "moved-again-and-ended-its-list-itself", before: func(t *testing.T, p pathSession) {
			begin(t, p, 0)
			s.move(t, p.name, back(8))
		}, after: func(t *testing.T, p pathSession) { s.move(t, p.name, there(9)) }, told: "native"},
		{name: "moved-there-and-back", before: func(t *testing.T, p pathSession) {
			begin(t, p, 1)
			s.move(t, p.name, there(4))
		}, after: func(t *testing.T, p pathSession) { s.move(t, p.name, back(2)) }, told: "legacy"},
		{name: "asleep-since-before-the-backup"},
	}
	for i := range rows {
		rows[i].session = s.session(t, "ses_"+rows[i].name)
		if rows[i].before != nil {
			rows[i].before(t, rows[i].session)
		}
	}
	s.copyPathTables(t, false)
	for _, row := range rows {
		if row.after != nil {
			row.after(t, row.session)
		}
		if got := fromBefore[row.session.name].told; got != row.told {
			t.Errorf("%s: before the restore a token names the path %q, want %q", row.name, got, row.told)
		}
	}
	requireNobodyIn := func(when string) {
		t.Helper()
		type attempt struct {
			session     pathSession
			token, with string
			in          <-chan signedIn
		}
		var attempts []attempt
		for _, row := range rows {
			if early := fromBefore[row.session.name]; early.token != "" {
				attempts = append(attempts, attempt{session: row.session, token: early.token, with: "with its token from before the restore, "})
			}
			token, told, problem := row.session.token(t, s.brokers[1])
			if told != "" || problem != "try_again" {
				t.Errorf("%s: a token names the path %q and the problem %q %s, want none and try_again", row.name, told, problem, when)
			}
			attempts = append(attempts, attempt{session: row.session, token: token, with: "with a token from the restore, "})
		}
		for i := range attempts {
			attempts[i].in = attempts[i].session.signInMeanwhile(attempts[i].token)
		}
		for _, a := range attempts {
			a.session.requireRefused(t, testwait.Receive(t, "the hub's answer to "+a.session.name, a.in), a.with+when)
		}
	}
	requireStoredForTheListener := func(when string, want storedPathAnswer) {
		t.Helper()
		moved := rows[0].session.name
		if got := s.storedPathOf(t, s.brokers[1], fromBefore[moved].token); got != want {
			t.Errorf("the listener asks for the stored path of %s %s and is answered %+v, want %+v", moved, when, got, want)
		}
	}
	unknown := storedPathAnswer{path: "unknown", problem: "try_again"}

	holdKey, holdPublic := holdKeyText(t)
	restoring := []string{restores, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic}
	s.start(t, restoring, restoring)
	s.copyPathTables(t, true)
	s.holdWriters(t, holdKey)
	requireNobodyIn("before the operator's request")
	requireStoredForTheListener("before the operator's request", unknown)
	s.requireOperatorWritesAndReads(t)
	for _, row := range rows {
		if status, answer := s.ask(t, row.session.name, pathAsked{From: "any", To: "native"}); status != http.StatusOK || answer["path"] != "native" {
			t.Errorf("%s: the operator's request = %d %v, want 200 with the path native", row.name, status, answer)
		}
	}
	requireNobodyIn("after the operator's request")
	requireStoredForTheListener("after the operator's request", unknown)

	s.start(t, []string{offersNative}, []string{offersNative})
	requireStoredForTheListener("after the restore", storedPathAnswer{path: "native"})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			switch early := fromBefore[row.session.name]; {
			case early.token == "":
			case early.told == "native":
				row.session.admitted(t, early.token, "native").Close()
			default:
				row.session.refused(t, early.token, "with its token from before its move")
			}
			row.session.requireAdmittedOn(t, "native")
		})
	}
}
