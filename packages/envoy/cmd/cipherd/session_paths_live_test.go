//go:build unix

package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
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
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	pathHubAudience = "envoy-nats"
	pathOperator    = "system:serviceaccount:envoy-operator:envoy-operator"
	pathInstall     = "example-host 1.2.3"
	offersNative    = "BROKER_NATS_SESSION_PROFILES=legacy,native"
	startsOnNative  = "BROKER_NATS_NEW_SESSION_PATH=native"
	restores        = "BROKER_NATS_SESSION_PROFILES=restore"
)

// pathStand is auth processes on one database that answer one real hub. Their build has a grant for
// native, a login that lasts 5 s and a path before a change that ends 7 s after it.
type pathStand struct {
	hub, databaseURL, binary string
	env                      []string
	cluster                  *oidctest.Issuer
	key                      *oidctest.Key
	brokers                  []*brokerProcess
}

func newPathStand(t *testing.T) *pathStand {
	t.Helper()
	cluster, github := oidctest.New(t), oidctest.New(t)
	key := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	keys := testnats.NewCalloutKeys(t)
	s := &pathStand{
		hub: testnats.StartWithCallout(t, keys), databaseURL: storetest.URL(t), cluster: cluster, key: key,
		binary: cmdtest.BuildCommand(t, cmdtest.Command{
			Name: "cipherd-test-native",
			Flags: []string{"-tags", "cipher_test_time_unit", "-ldflags", "-X main.nativeGrantBuild=test.native.SESSION.>,_INBOX.>" +
				" -X github.com/sjawhar/envoy/internal/cipher/natscallout.sessionLifeBuild=5s" +
				" -X github.com/sjawhar/envoy/internal/cipher/sessionpath.fromPathLastsBuild=7s"},
		}),
	}
	s.env = append(append(exchangeEnv(t, s.databaseURL, cluster, github, longAccessSeconds), calloutSeedEnv(t, keys)...),
		giveUpLine(t), "BROKER_NATS_URLS="+s.hub, "BROKER_NATS_K8S_AUDIENCE="+pathHubAudience,
		"BROKER_NATS_SERVICES=operator/-/*="+pathOperator, "BROKER_NATS_NATIVE_INSTALL="+pathInstall)
	return s
}

// start ends the processes that run and starts one with each of settings.
func (s *pathStand) start(t *testing.T, settings ...[]string) {
	t.Helper()
	for _, broker := range s.brokers {
		stopBroker(t, broker)
	}
	s.brokers = nil
	for _, own := range settings {
		s.brokers = append(s.brokers, startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, own)}))
	}
	for _, broker := range s.brokers {
		broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
	}
}

func (s *pathStand) operatorToken(t *testing.T) string {
	t.Helper()
	claims := s.cluster.Claims(pathOperator, pathHubAudience)
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(10*time.Minute).Unix()
	return s.cluster.Mint(t, s.key, claims)
}

type pathAsked struct {
	Transfer string `json:"transfer,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"`
	Place    int    `json:"place,omitempty"`
}

func moveID(move int) string { return fmt.Sprintf("%032x", move) }

func (s *pathStand) ask(t *testing.T, session string, asked pathAsked) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(asked)
	if err != nil {
		t.Fatal(err)
	}
	return newPlainBroker(s.brokers[0].Addr).callAs(t, http.MethodPut, "/v1/nats/sessions/"+session+"/path", s.operatorToken(t), "application/json", string(body))
}

// pathAskEvery keeps the repeats below the limit of one address's requests.
const pathAskEvery = 250 * time.Millisecond

// moved asks for the change again until no login on the path before it is left.
func (s *pathStand) moved(t *testing.T, session string, asked pathAsked) {
	t.Helper()
	testwait.UntilPolling(t, pathAskEvery, "the end of the path before the change", func() (map[string]any, bool) {
		status, answer := s.ask(t, session, asked)
		if status != http.StatusOK || answer["path"] != asked.To {
			t.Fatalf("the change of %s to %s = %d %v, want 200 with that path", session, asked.To, status, answer)
		}
		return answer, answer["from_path_ended"] != false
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

type pathSession struct {
	*pathStand
	name  string
	proof *ecdsa.PrivateKey
}

func (s *pathStand) session(t *testing.T, name string) pathSession {
	t.Helper()
	p := pathSession{pathStand: s, name: name, proof: proofKey(t)}
	newLiveBroker(s.brokers[0].Addr, p.proof).registered(t, mintPodToken(t, s.cluster, s.key, podAccount, enrolmentAudience, "pod-of-"+name),
		name, accountToken(t, s.cluster, s.key, registrarAccount))
	return p
}

func (p pathSession) podToken(t *testing.T) string {
	t.Helper()
	return mintPodToken(t, p.cluster, p.key, podAccount, exchangeAudience, "pod-of-"+p.name)
}

// token is a token of the session from one process for a program that can run both paths, with the
// path and the problem that the answer names.
func (p pathSession) token(t *testing.T, broker *brokerProcess) (token, path, problem string) {
	t.Helper()
	status, answer := newLiveBroker(broker.Addr, p.proof).exchange(t, with(exchangeForm(p.podToken(t), p.name), "envoy_paths", "legacy native"))
	token, _ = answer["access_token"].(string)
	path, _ = answer["envoy_path"].(string)
	problem, _ = answer["envoy_path_problem"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the token request of %s = %d with an access token %t, want 200 with one", p.name, status, token != "")
	}
	return token, path, problem
}

func (p pathSession) signIn(token string) (*nats.Conn, error) {
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(p.proof, token, string(nonce))
		return []byte(proof), err
	}
	return nats.Connect(p.hub, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
		nats.Timeout(10*time.Second), nats.NoReconnect())
}

// pathOf is the path whose rights the server gives conn, "" where it gives neither path's.
func pathOf(conn *nats.Conn, session string) (string, error) {
	grant, err := natsgrant.Session(session)
	if err != nil {
		return "", err
	}
	for _, probe := range []struct{ path, subject string }{
		{"native", "test.native." + session + ".mail"},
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

func (p pathSession) requireAdmittedOn(t *testing.T, want string) {
	t.Helper()
	token, told, problem := p.token(t, p.brokers[0])
	if told != want || problem != "" {
		t.Fatalf("a token of %s names the path %q and the problem %q, want %q and none", p.name, told, problem, want)
	}
	conn, err := p.signIn(token)
	if err != nil {
		t.Fatalf("%s was refused at the hub: %v", p.name, err)
	}
	defer conn.Close()
	if got, err := pathOf(conn, p.name); err != nil || got != want {
		t.Fatalf("%s has the rights of the path %q (%v), want %q", p.name, got, err, want)
	}
}

func TestTwoAuthProcessesKeepOnePathForASessionWhateverTheirSettingsSay(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative}, []string{offersNative})
	var sessions []pathSession
	stored := map[string]string{}
	for i := range 8 {
		p := s.session(t, fmt.Sprintf("ses_first_%d", i))
		sessions = append(sessions, p)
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
		var together sync.WaitGroup
		for k := range attempts {
			together.Go(func() { attempts[k].conn, attempts[k].err = p.signIn(attempts[k].token) })
		}
		together.Wait()
		stored[p.name] = s.stored(t, p.name)
		admitted := 0
		for k := range attempts {
			a := attempts[k]
			if a.err != nil {
				continue
			}
			admitted++
			if got, err := pathOf(a.conn, p.name); err != nil || got != a.told || got != stored[p.name] {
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

func TestAMovedSessionsProgramComesBackOnItsNewPathByItself(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	p := s.session(t, "ses_moved")
	identity := filepath.Join(t.TempDir(), "identity")
	if err := os.WriteFile(identity, []byte(p.podToken(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New("http://" + s.brokers[1].Addr), Key: p.proof, Subject: cipherclient.NewProjectedToken(identity),
		Session: p.name, Paths: []string{"legacy", "native"},
	})
	if err != nil {
		t.Fatal(err)
	}
	option, keeper := natscred.Session(client)
	conn, err := nats.Connect(s.hub, nats.IgnoreAuthErrorAbort(), nats.MaxReconnects(-1), nats.ReconnectWait(time.Second), nats.Timeout(10*time.Second), option)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	kept, stop := context.WithCancel(t.Context())
	defer stop()
	go keeper.Keep(kept, conn)

	if got, err := pathOf(conn, p.name); err != nil || got != "legacy" {
		t.Fatalf("before its move the program has the rights of %q (%v), want legacy", got, err)
	}
	s.moved(t, p.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	ended := time.Now()
	testwait.Until(t, "the program to come back on native", func() (string, bool) {
		if !conn.IsConnected() {
			return "not connected: " + fmt.Sprint(conn.LastError()), false
		}
		got, err := pathOf(conn, p.name)
		return fmt.Sprintf("%q (%v)", got, err), err == nil && got == "native"
	})
	if took := time.Since(ended); took > time.Minute {
		t.Errorf("the program came back on native %s after its old login's end, want one minute at most", took)
	}
	if held, err := client.Token(t.Context()); err != nil || held.Path != "native" || time.Until(held.Expiry) < longAccessSeconds*time.Second/2 {
		t.Errorf("the program holds a token for %+v (%v), want a new one that names native", held, err)
	}
}

var pathTables = []string{"session_paths", "session_path_changes"}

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

func TestAfterARestoreNoSessionIsInBeforeTheOperatorSetItsPath(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative}, []string{offersNative})
	there := pathAsked{Transfer: moveID(1), From: "legacy", To: "native"}
	begin := func(t *testing.T, p pathSession, broker int) {
		t.Helper()
		token, _, _ := p.token(t, s.brokers[broker])
		conn, err := p.signIn(token)
		if err != nil {
			t.Fatalf("the first connection of %s: %v", p.name, err)
		}
		conn.Close()
	}
	rows := []struct {
		name          string
		before, after func(*testing.T, pathSession)
		request       pathAsked
		want          string
		session       pathSession
	}{
		{name: "moved", before: func(t *testing.T, p pathSession) { begin(t, p, 1) },
			after:   func(t *testing.T, p pathSession) { s.moved(t, p.name, there) },
			request: pathAsked{Transfer: moveID(1), From: "any", To: "native", Place: 1}, want: "native"},
		{name: "began-and-moved", after: func(t *testing.T, p pathSession) {
			begin(t, p, 1)
			s.moved(t, p.name, pathAsked{Transfer: moveID(3), From: "legacy", To: "native"})
		}, request: pathAsked{Transfer: moveID(3), From: "any", To: "native", Place: 1}, want: "native"},
		{name: "began-on-native", after: func(t *testing.T, p pathSession) { begin(t, p, 0) },
			request: pathAsked{From: "any", To: "native"}, want: "native"},
		{name: "moved-there-and-back", before: func(t *testing.T, p pathSession) {
			begin(t, p, 1)
			s.moved(t, p.name, pathAsked{Transfer: moveID(4), From: "legacy", To: "native"})
		}, after: func(t *testing.T, p pathSession) {
			s.moved(t, p.name, pathAsked{Transfer: moveID(2), From: "native", To: "legacy"})
		}, request: pathAsked{Transfer: moveID(2), From: "any", To: "legacy", Place: 2}, want: "legacy"},
		{name: "asleep-since-before-the-operators-step", request: pathAsked{From: "none", To: "legacy"}, want: "legacy"},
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
	}

	s.start(t, []string{restores}, []string{restores})
	s.copyPathTables(t, true)
	for _, row := range rows {
		token, told, problem := row.session.token(t, s.brokers[1])
		if told != "" || problem != "try_again" {
			t.Errorf("%s: during the restore a token names the path %q and the problem %q, want none and try_again", row.name, told, problem)
		}
		if conn, err := row.session.signIn(token); err == nil {
			conn.Close()
			t.Errorf("%s: the hub admitted the session before the restore was over", row.name)
		}
	}
	operator, err := nats.Connect(s.hub, nats.UserInfo(natscred.ServiceUser, s.operatorToken(t)), nats.NoReconnect(), nats.Timeout(10*time.Second))
	if err != nil {
		t.Fatalf("the operator cannot connect during the restore: %v", err)
	}
	operator.Close()
	for _, row := range rows {
		status, answer := s.ask(t, row.session.name, row.request)
		if status != http.StatusOK || answer["path"] != row.want {
			t.Errorf("%s: the operator's request = %d %v, want 200 with the path %s", row.name, status, answer, row.want)
		}
	}

	s.start(t, []string{offersNative}, []string{offersNative})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) { row.session.requireAdmittedOn(t, row.want) })
	}
}
