package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/lossdispatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lossToldAfter  = 3 * time.Second
	lossBound      = 10 * time.Second
	lossAskedEvery = 250 * time.Millisecond

	lossOwner = "owner@example.com"
)

// lossHTTP is a Dispatch, a broker and a listener. Dispatch and the listener count by clock how long an
// answer of the broker holds.
type lossHTTP struct {
	clock      *clocktest.Fake
	dispatch   *lossdispatchtest.Dispatch
	broker     *ciphertest.Rig
	logins     *ciphertest.Client
	tokenFile  string
	protected  string
	listener   *brokerRig
	projects   int
	otherwhere lossCaller
}

type lossCaller struct {
	proofs *ciphertokentest.Caller
	token  string
}

func newLossHTTP(t *testing.T) *lossHTTP {
	t.Helper()
	s := &lossHTTP{clock: clocktest.New(time.Now()), dispatch: lossdispatchtest.New(t)}
	file := func(name, token string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	s.broker = ciphertest.NewRig(t, ciphertest.WithDispatchAccess(s.dispatch.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", file("broker", s.dispatch.Token)), s.clock.Now))
	s.logins = ciphertest.NewClient(t, s.broker.URL, strings.TrimPrefix(s.broker.URL, "http://"))
	s.logins.UIToken, s.logins.DPoP = s.broker.UIToken, cipherclient.NewDPoPTransport
	s.tokenFile = file("dispatch", s.broker.UIToken)
	s.protected = s.dispatch.ServeTokensOf(t, s.broker.URL, s.tokenFile, s.clock.Now)

	rig, tokens := delegationListener(t, s.broker, ciphertest.NewSigningKey(t))
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: s.broker.URL, Account: tokens.config.account(), Origins: tokens.config.origins(), Replay: tokens.proofs,
		ServesDelegation: true, AsksCurrentProjects: true, Address: listenerSourceAddress, Now: s.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	tokens.verifier.Store(verifier)
	s.listener = rig

	s.dispatch.AddPeople(t, lossOwner, "stays@example.com")
	s.otherwhere = s.signsIn(t, "stays@example.com", s.publicProject(t))
	return s
}

func (s *lossHTTP) publicProject(t *testing.T) string {
	t.Helper()
	s.projects++
	project := fmt.Sprintf("P%d", s.projects)
	s.dispatch.AddProject(t, project, lossOwner)
	return project
}

func (s *lossHTTP) tellBroker(t *testing.T) {
	t.Helper()
	s.dispatch.SendTo(s.broker.URL, s.tokenFile)
	s.dispatch.AwaitTold(t)
	s.dispatch.StopSending()
}

func (s *lossHTTP) signsIn(t *testing.T, person, project string) lossCaller {
	t.Helper()
	key, box := ciphertest.NewSigningKey(t), strings.TrimSuffix(person, "@example.com")
	login := s.logins.DeviceLogin(t, key, person, box)
	s.logins.ApproveMachineLogin(t, person, login.UserCode)
	machine, err := s.logins.DeviceToken(t, key, login)
	if err != nil {
		t.Fatalf("log %s's machine in: %v", person, err)
	}
	traded := ciphertest.TokenForm(t, s.broker.URL, key, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {machine.AccessToken}, "subject_token_type": {oauthwire.SubjectTokenTypeAccessToken},
		"session": {"ses_" + box}, oauthwire.FormProjects: {project},
	})
	if traded.Status != http.StatusOK || traded.AccessToken == "" {
		t.Fatalf("%s's trade for %s = %d %s, want 200 with an access token", person, project, traded.Status, traded.Body)
	}
	return lossCaller{proofs: ciphertokentest.NewCallerWith(t, key), token: traded.AccessToken}
}

// ask sends a request that rests on the token alone to each route: neither route names a project, so none
// of them refuses for what the person sees.
func (s *lossHTTP) ask(t *testing.T, who lossCaller) map[string]int {
	t.Helper()
	signed := who.proofs.Signed(t, http.MethodGet, s.protected+"/api/v1/projects", who.token)
	answer, err := http.DefaultClient.Do(signed.WithContext(testwait.Context(t)))
	if err != nil {
		t.Fatalf("ask Dispatch: %v", err)
	}
	answer.Body.Close()
	recorder := httptest.NewRecorder()
	s.listener.handler.ServeHTTP(recorder, brokerTokenRequest(t, who.proofs, http.MethodGet, "/v1/sessions", who.token, ""))
	return map[string]int{"Dispatch": answer.StatusCode, "the listener": recorder.Code}
}

func (s *lossHTTP) requireTaken(t *testing.T, when string, who lossCaller) {
	t.Helper()
	for route, status := range s.ask(t, who) {
		if status != http.StatusOK {
			t.Fatalf("%s, %s answers %d, want 200", when, route, status)
		}
	}
}

func TestDispatchRemovalAndHoldStopHTTPWithinTenSeconds(t *testing.T) {
	t.Parallel()
	s := newLossHTTP(t)
	for name, part := range map[string]struct {
		private bool
		lose    func(t *testing.T, project, person string)
	}{
		"removed": {true, func(t *testing.T, project, person string) { s.dispatch.RemovePerson(t, project, person) }},
		"private": {false, func(t *testing.T, project, _ string) { s.dispatch.MakePrivate(t, project) }},
		"limited": {false, func(t *testing.T, _, person string) { s.dispatch.Limit(t, person) }},
	} {
		t.Run(name, func(t *testing.T) {
			person, project := name+"@example.com", s.publicProject(t)
			s.dispatch.AddPeople(t, person)
			if part.private {
				s.dispatch.AddPerson(t, project, person)
				s.dispatch.MakePrivate(t, project)
				s.tellBroker(t)
			}
			loses := s.signsIn(t, person, project)
			s.requireTaken(t, "before the loss", loses)
			s.clock.Advance(oauthwire.MaxAcceptedValidFor)

			part.lose(t, project, person)
			s.clock.Advance(lossToldAfter - time.Millisecond)
			s.requireTaken(t, "just before the broker is told", loses)
			s.clock.Advance(time.Millisecond)
			s.tellBroker(t)
			last := map[string]time.Duration{}
			for after := lossToldAfter; after <= lossBound+lossToldAfter; after += lossAskedEvery {
				for route, status := range s.ask(t, loses) {
					switch status {
					case http.StatusOK:
						last[route] = after
					case http.StatusUnauthorized:
					default:
						t.Fatalf("%s after the loss, %s answers %d, want 200 or 401", after, route, status)
					}
				}
				s.requireTaken(t, after.String()+" after another person's loss", s.otherwhere)
				s.clock.Advance(lossAskedEvery)
			}
			for route, passed := range last {
				t.Logf("%s took its last request %s after the loss", route, passed)
				if passed > lossBound {
					t.Errorf("%s took a request %s after the loss, want none after %s", route, passed, lossBound)
				}
			}
			if used := lossToldAfter + oauthwire.MaxValidFor - 2*lossAskedEvery; len(last) != 2 || min(last["Dispatch"], last["the listener"]) < used {
				t.Errorf("the last requests passed after %v, want each after %s or later: the answer from just before the note has to be in use", last, used)
			}
		})
	}
}
