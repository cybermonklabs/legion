//go:build unix

package main

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dpopproof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type brokerFront struct {
	url    string
	broker atomic.Pointer[brokerProcess]

	mu       sync.Mutex
	answered []time.Time
}

func (p pathSession) brokerFront(t *testing.T, broker *brokerProcess) *brokerFront {
	t.Helper()
	front := &brokerFront{}
	front.broker.Store(broker)
	server := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			target := &url.URL{Scheme: "http", Host: front.broker.Load().Addr}
			r.SetURL(target)
			signed, err := dpopproof.Sign(p.proof, r.In.Method, target.String()+r.In.URL.Path, "", "")
			if err != nil {
				t.Error(err)
			}
			r.Out.Header.Set("DPoP", signed)
		},
		ModifyResponse: func(*http.Response) error {
			front.mu.Lock()
			defer front.mu.Unlock()
			front.answered = append(front.answered, time.Now())
			return nil
		},
	})
	t.Cleanup(server.Close)
	front.url = server.URL
	return front
}

func (f *brokerFront) answers() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.answered)
}

func (f *brokerFront) awaitAnswers(t *testing.T, want int) time.Time {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the program to ask for %d tokens", want), func() ([]time.Time, bool) {
		answers := f.answers()
		return answers, len(answers) >= want
	})[want-1]
}

func (p pathSession) tokenFileClient(t *testing.T, broker *brokerProcess) *cipherclient.Client {
	t.Helper()
	status, answer := newLiveBroker(broker.Addr, p.proof).exchange(t, p.form(t))
	lasts, _ := answer["expires_in"].(float64)
	if status != http.StatusOK || lasts <= 0 {
		t.Fatalf("the token request for a token file = %d with a token for %v s, want 200 with a live one", status, lasts)
	}
	token, _ := answer["access_token"].(string)
	p.keepContext(t, token, answer)
	file := map[string]any{"session": p.name, "expires_at": time.Now().Add(time.Duration(lasts) * time.Second).Format(time.RFC3339)}
	for _, name := range []string{"access_token", "token_type", "envoy_path", "envoy_path_problem", "envoy_list_differs"} {
		file[name] = answer[name]
	}
	content, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(p.proof)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityTokenFile, cipherclient.TokenFileVar: filepath.Join(dir, "token.json"),
		cipherclient.KeyDirVar: dir, cipherclient.SessionVar: p.name,
	}
	for path, content := range map[string][]byte{
		env[cipherclient.TokenFileVar]:               content,
		filepath.Join(dir, cipherclient.RoleKeyFile): pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}),
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	client, err := cipherclient.NewTokenFileClient(func(name string) string { return env[name] }, false, "")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func requireToldAnotherList(t *testing.T, client *cipherclient.Client, whose, differs string) {
	t.Helper()
	token, err := client.Token(t.Context())
	if err != nil {
		t.Fatalf("%s has no token: %v", whose, err)
	}
	if token.Path != "native" || token.PathProblem != cipherclient.PathAnotherList || token.ListDiffers != differs {
		t.Errorf("%s is told the path %q, the problem %q and the parts %q, want native, another_list and %q", whose, token.Path, token.PathProblem, token.ListDiffers, differs)
	}
}

func (s *pathStand) sessionWithAHeldList(t *testing.T, name string) (p pathSession, end func()) {
	t.Helper()
	p = s.session(t, name)
	first := p.admittedOn(t, s.brokers[0], "native")
	return p, func() {
		t.Helper()
		first.Close()
		endList(t, connectTo(t, s.databaseURL), name)
	}
}

func TestAProgramWithAnotherListComesInByItselfOnceTheFirstOneIsFree(t *testing.T) {
	t.Parallel()
	const refusalsWhileItWaits, tokensAtItsStart, tokensAtItsSecondRefusal = 6, 1, 1
	s := newPathStandWithDeployedTimes(t)
	s.startWithEntries(t, twoLists()...)
	p, end := s.sessionWithAHeldList(t, "ses_that_waits")
	front := p.brokerFront(t, s.brokers[1])
	asking, reading := p.clientAt(t, front.url), p.tokenFileClient(t, s.brokers[1])
	countAsking, askingRefused := countRefusals()
	countReading, readingRefused := countRefusals()
	askedUntilIn := make(chan int, 1)
	program := p.program(t, asking, countAsking, nats.RetryOnFailedConnect(true),
		nats.ConnectHandler(func(*nats.Conn) { askedUntilIn <- len(front.answers()) }))
	fileProgram := p.program(t, reading, countReading, nats.RetryOnFailedConnect(true))

	awaitRefusals(t, "the hub to refuse the waiting program again and again", askingRefused, refusalsWhileItWaits)
	awaitRefusals(t, "the hub to refuse the program with a token file again and again", readingRefused, refusalsWhileItWaits)
	requireToldAnotherList(t, asking, "the waiting program", "projects")
	requireToldAnotherList(t, reading, "the program with a token file", "projects")
	if program.IsConnected() || fileProgram.IsConnected() {
		t.Error("a program with another list is in while the first list is held")
	}
	end()
	free := time.Now()
	p.awaitBackOn(t, program, "native")
	p.awaitBackOn(t, fileProgram, "native")
	if took := time.Since(free); took > time.Minute {
		t.Errorf("the programs were in %s after the first list was free, want one minute at most", took)
	}
	if asked, want := testwait.Receive(t, "the count of the tokens that the program asked for", askedUntilIn), tokensAtItsStart+tokensAtItsSecondRefusal; asked > want {
		t.Errorf("the program asked for %d tokens until it was in, want at most %d: %d at its start and %d at its second refusal",
			asked, want, tokensAtItsStart, tokensAtItsSecondRefusal)
	}
}

func TestAProgramWhoseListWasChangedKeepsItsRunningConnection(t *testing.T) {
	t.Parallel()
	const tokensAtItsStart = 2
	s := newPathStand(t)
	s.startWithEntries(t, twoLists()...)
	type changed struct {
		session pathSession
		client  *cipherclient.Client
		conn    *nats.Conn
	}
	tries := 0
	program := testwait.Until(t, "a program to be told of another list before its login's end", func() (changed, bool) {
		tries++
		p := s.session(t, fmt.Sprintf("ses_whose_list_changes_%d", tries))
		front := p.brokerFront(t, s.brokers[0])
		client := p.clientAt(t, front.url)
		conn := p.program(t, client)
		front.awaitAnswers(t, tokensAtItsStart)
		cid, err := conn.GetClientID()
		if err != nil {
			conn.Close()
			return changed{}, false
		}
		front.broker.Store(s.brokers[1])
		client.Wake()
		told := front.awaitAnswers(t, tokensAtItsStart+1)
		ended := s.ended(t, cid)
		if ended.Stop.Before(told) {
			conn.Close()
			return changed{}, false
		}
		if ended.Reason != "Authentication Expired" {
			t.Errorf("the hub ended the running connection of the program whose list was changed for %q, want its login's own end", ended.Reason)
		}
		return changed{p, client, conn}, true
	})
	requireToldAnotherList(t, program.client, "the program whose list was changed", "projects")
	program.session.awaitBackOn(t, program.conn, "native")
	db := connectTo(t, s.databaseURL)
	testwait.Until(t, "the program to hold its new list, with the project "+otherProject, func() (*storedList, bool) {
		stored := storedListOf(t, db, program.session.name)
		return stored, stored != nil && slices.Equal(stored.list.Projects, []string{otherProject})
	})
}
