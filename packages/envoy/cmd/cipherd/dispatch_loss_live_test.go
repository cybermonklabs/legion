//go:build unix

package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testpool"
)

const (
	unrelatedPerson = "unrelated@example.com"
	becomesLimited  = "becomes-limited@example.com"
)

type listCount struct {
	mu    sync.Mutex
	asked []string
}

func (c *listCount) note(server string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, server)
}

func (c *listCount) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

func countLists(t *testing.T, target string) (hub string, lists *listCount) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	lists = &listCount{}
	ctx, stop := context.WithCancel(context.Background())
	var passing sync.WaitGroup
	passing.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			passing.Go(func() { lists.pass(ctx, client, strings.TrimPrefix(target, "nats://")) })
		}
	})
	t.Cleanup(func() {
		stop()
		_ = listener.Close()
		passing.Wait()
	})
	return "nats://" + listener.Addr().String(), lists
}

func (c *listCount) pass(ctx context.Context, client net.Conn, target string) {
	server, err := net.Dial("tcp", target)
	if err != nil {
		_ = client.Close()
		return
	}
	closeBoth := func() {
		_ = client.Close()
		_ = server.Close()
	}
	defer context.AfterFunc(ctx, closeBoth)()
	var answers sync.WaitGroup
	defer answers.Wait()
	answers.Go(func() {
		defer closeBoth()
		_, _ = io.Copy(client, server)
	})
	defer closeBoth()
	lines := bufio.NewReader(client)
	for {
		line, payload, fields, err := testnats.ReadMessage(lines, "PUB", "HPUB")
		if err != nil {
			return
		}
		if len(fields) > 1 && fields[1] == "$SYS.REQ.SERVER.PING.CONNZ" {
			var question struct {
				Server string `json:"server_name"`
			}
			if json.Unmarshal(payload, &question) == nil && question.Server != "" {
				c.note(question.Server)
			}
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

type fromAddress struct {
	http.RoundTripper
	address string
}

func (f fromAddress) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("X-Forwarded-For", f.address)
	return f.RoundTripper.RoundTrip(request)
}

type personMachine struct {
	*pathStand
	proof  *ecdsa.PrivateKey
	access string
	asked  *atomic.Int64
}

func (s *pathStand) personMachine(t *testing.T, who string, asked *atomic.Int64) personMachine {
	t.Helper()
	key := proofKey(t)
	access, _ := newLiveBroker(s.brokers[0].Addr, key).machineLoginAs(t, key, accountToken(t, s.cluster, s.key, apiAccount), who, "machine-of-"+strings.ReplaceAll(who, "@", "."))
	return personMachine{s, key, access, asked}
}

func (m personMachine) token(ctx context.Context, session, projects string) (string, error) {
	n := m.asked.Add(1)
	form := with(machineTrade(m.access, session, projects), oauthwire.FormPaths, "legacy native")
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+m.brokers[0].Addr+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", formContentType)
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(m.proof, fromAddress{brokerTransport, fmt.Sprintf("192.0.%d.%d", n>>8, n&255)})}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var answer struct {
		Token   string `json:"access_token"`
		Path    string `json:"envoy_path"`
		Refusal string `json:"error_description"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK || answer.Token == "" || answer.Path != "native" {
		return "", fmt.Errorf("the token of %s for %s = %d on the path %q: %s", session, projects, response.StatusCode, answer.Path, answer.Refusal)
	}
	return answer.Token, nil
}

func (m personMachine) session(name string) pathSession {
	return pathSession{pathStand: m.pathStand, name: name, proof: m.proof}
}

func (m personMachine) letIn(ctx context.Context, name, projects, address string) (conn *nats.Conn, token string, err error) {
	if token, err = m.token(ctx, name, projects); err != nil {
		return nil, "", err
	}
	for range 20 {
		if conn, err = m.session(name).signInAt(address, token); !errors.Is(err, nats.ErrAuthorization) {
			break
		}
	}
	if err != nil {
		return nil, "", fmt.Errorf("the sign-in of %s: %w", name, err)
	}
	return conn, token, nil
}

type signedStand struct {
	*cutStand
	source   *followerSource
	lists    *listCount
	dispatch string
	asked    atomic.Int64
	placed   int
}

func newSignedStand(t *testing.T) *signedStand {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	mailSeed, mailKey := testnats.User(t)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hubprocess", Target: "../../internal/testnats/cmd/hubprocess"})
	hubs := testnats.StartCalloutHubProcesses(t, binary, keys, func(_, address string) string { return address },
		testnats.StaticUser{NKey: mailKey, Publish: []string{">"}, Subscribe: []string{">"}})
	s := &cutStand{hubs: hubs, door: startHubDoor(t, hubs), mailSeed: mailSeed}
	hub, lists := countLists(t, s.door.url)
	s.pathStand = newPathStandAt(t, storetest.URL(t), nativeBuild(""), keys, hub)
	db, err := testpool.NewPool(t.Context(), s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	s.db = db

	source := newFollowerSource(t)
	source.wait = accesswire.MaxWait
	members := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"PP": {Visibility: "public"}, "QQ": {Visibility: "public"}, "RR": {Visibility: "public"}, "SS": {Visibility: "public"}, project: {Visibility: "private", Owner: person}},
		map[string]string{person: projectaccess.MemberFull, losesP: projectaccess.MemberFull, keepsP: projectaccess.MemberFull,
			becomesLimited: projectaccess.MemberFull, unrelatedPerson: projectaccess.MemberFull})
	behind, err := url.Parse(members.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(behind)
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireNoReport(t, r)
		if r.URL.Path == "/api/v2/access/list" {
			source.server.Config.Handler.ServeHTTP(w, r)
			return
		}
		r.Header.Set("Authorization", "Bearer "+members.Token)
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(dispatch.Close)
	s.env = append(s.env, "BROKER_TRUSTED_PROXY_HEADER=X-Forwarded-For", "BROKER_NATS_SERVER_NAMES=n1,n2,n3",
		"BROKER_NATS_SERVICES=operator/-/*="+pathOperator+" jsread/-/*="+cutReader+" connection-cut/-/*="+cutBroker,
		natscred.ServiceTokenFileEnvVar+"="+writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")))
	s.sendFrom(t, hubs[0])
	t.Logf("each client is nats.go %s, and each server of the hub is nats-server %s", nats.Version, testnats.ServerVersion())
	return &signedStand{cutStand: s, source: source, lists: lists, dispatch: dispatch.URL}
}

func (s *signedStand) startCopies(t *testing.T, follows ...bool) {
	t.Helper()
	var settings [][]string
	for _, keys := range follows {
		settings = append(settings, append(s.source.env(t, keys), "BROKER_PROJECT_ACCESS_URL="+s.dispatch, offersNative, startsOnNative))
	}
	s.startCutting(t, settings...)
}

func (s *signedStand) awaitList(t *testing.T, number int64) {
	t.Helper()
	address, err := url.Parse(s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	access := &people.Access{Keys: s.source.keys, CutOn: true}
	testwait.Until(t, fmt.Sprintf("list %d to be stored", number), func() (people.State, bool) {
		state, err := readAppliedList(testwait.Context(t), s.db, address.Query().Get("search_path"), access)
		return state, err == nil && state.Usable && state.Source.Record.Number() == number
	})
}

func (s *signedStand) awaitCuts(t *testing.T, cause string) {
	t.Helper()
	testwait.Until(t, "the cuts to be finished, one of them "+cause, func() (int, bool) {
		finished := valueOf[int](t, s.cutStand, `select count(*) from nats_cuts where cause = $1 and finished_at is not null`, cause)
		return finished, finished > 0 && s.openCuts(t) == 0
	})
}

func requireStay(t *testing.T, stay map[string]*nats.Conn, when string) {
	t.Helper()
	for who, conn := range stay {
		if err := conn.FlushTimeout(5 * time.Second); err != nil {
			t.Errorf("others-stay: the connection of %s ended %s: %v (%v)", who, when, err, conn.LastError())
		}
	}
}

func (s *cutStand) openCuts(t *testing.T) int {
	t.Helper()
	return valueOf[int](t, s, `select count(*) from nats_cuts where finished_at is null`)
}

func TestDispatchLossCutsOnlyAffectedConnections(t *testing.T) {
	// Not parallel: it holds the end of 1,000 connections to ten seconds of the wall clock.
	const total, together = 1000, 24
	began := time.Now()
	stand := newSignedStand(t)
	stand.startCopies(t, true)
	stand.awaitList(t, 10)
	stand.awaitCuts(t, "list_reconciled")
	s, source, lists := stand.cutStand, stand.source, stand.lists
	ctx := testwait.Context(t)
	loses, named, unrelated := s.personMachine(t, losesP, &stand.asked), s.personMachine(t, keepsP, &stand.asked), s.personMachine(t, unrelatedPerson, &stand.asked)
	addressOf := func(i int) string {
		if hub := s.hubs[i%len(s.hubs)]; i%2 == 0 {
			return hub.URL()
		} else {
			return hub.WebSocketURL()
		}
	}

	lost, tokens := make([]*nats.Conn, total), make([]string, total)
	nameOf := func(i int) string { return fmt.Sprintf("ses_loses_p_%d", i) }
	var next atomic.Int64
	var signing sync.WaitGroup
	for range together {
		signing.Go(func() {
			for i := int(next.Add(1)) - 1; i < total && !t.Failed(); i = int(next.Add(1)) - 1 {
				var err error
				if lost[i], tokens[i], err = loses.letIn(ctx, nameOf(i), "PP QQ", addressOf(i)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	signing.Wait()
	t.Cleanup(func() {
		for _, conn := range lost {
			if conn != nil {
				conn.Close()
			}
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	stay := map[string]*nats.Conn{}
	for i := range 2 * len(s.hubs) {
		for who, one := range map[string]struct {
			machine  personMachine
			projects string
		}{"somebody named for PP": {named, "PP QQ"}, "somebody else in QQ": {unrelated, "QQ"}, "the same person in QQ alone": {loses, "QQ"}} {
			conn, _, err := one.machine.letIn(ctx, fmt.Sprintf("ses_stays_%s_%d", strings.ReplaceAll(who, " ", "_"), i), one.projects, addressOf(i))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			stay[fmt.Sprintf("%s, %d", who, i)] = conn
		}
		stay[fmt.Sprintf("a platform service, %d", i)] = requireServiceIn(t, addressOf(i), s.platformToken(t, cutReader), "a platform service")
	}
	if held := valueOf[int](t, s, `select count(*) from session_lists where projects = '{PP,QQ}' and identity = $1`, "person:"+losesP); held != total {
		t.Fatalf("%d sessions of the person hold PP and QQ, want %d", held, total)
	}
	requireStay(t, stay, "before the change")
	t.Logf("%d sessions were in %s after the start", total, time.Since(began).Round(time.Millisecond))

	before, changed := len(lists.all()), time.Now()
	source.set(t, 11, accesswire.Preparing)
	left := func() int {
		return len(slices.DeleteFunc(slices.Clone(lost), func(conn *nats.Conn) bool { return conn.IsClosed() }))
	}
	for left() > 0 && time.Since(changed) < cutBound {
		testwait.Pause(5 * time.Millisecond)
	}
	took := time.Since(changed)
	if still := left(); still > 0 {
		t.Fatalf("all-end-in-time: %d of %d connections that hold PP stand %s after the source had the new list, want none", still, total, took.Round(time.Millisecond))
	}
	t.Logf("the last of %d connections ended %s after the source had the new list", total, took.Round(time.Millisecond))
	if asked := lists.all()[before:]; len(asked) < len(s.hubs) || len(asked) > 10*len(s.hubs) {
		t.Errorf("one-census: the servers were asked for %d lists to end %d connections, want some for each look and none for each connection", len(asked), total)
	}
	requireStay(t, stay, "with the ones that lost PP")

	back := loses.session(nameOf(0))
	back.requireRefused(t, testwait.Receive(t, "the hub's answer to the old token", back.signInMeanwhileAt(addressOf(0), tokens[0])), "with a token that still names PP")
	renewed, err := loses.token(ctx, back.name, "QQ")
	if err != nil {
		t.Fatal(err)
	}
	conn := testwait.UntilPolling(t, pathAskEvery, "keeps-q: the session to be let in with QQ alone", func() (*nats.Conn, bool) {
		conn, err := back.signInAt(addressOf(1), renewed)
		return conn, err == nil
	})
	t.Cleanup(conn.Close)
	stay["the renewed session in QQ"] = conn
	mail := s.nativeMail(t, back, conn)
	testwait.Until(t, "the loss to be finished", func() (int, bool) {
		open := s.openCuts(t)
		return open, open == 0
	})
	requireStay(t, stay, "before the loss was finished")
	mail.requireFlows(t, "the renewed session")
	t.Logf("the case took %s", time.Since(began).Round(time.Millisecond))
}
