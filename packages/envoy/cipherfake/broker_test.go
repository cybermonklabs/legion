package cipherfake_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/cipherwire"
	internalciphertest "github.com/sjawhar/envoy/internal/cipher/ciphertest"
)

func serve(t *testing.T) (*cipherfake.Broker, server) {
	t.Helper()
	broker := cipherfake.New()
	served := httptest.NewServer(broker)
	t.Cleanup(served.Close)
	return broker, server{url: served.URL, bearer: "any-account-token"}
}

func read(t *testing.T, at server, form url.Values) cipherfake.Token {
	t.Helper()
	encoded, err := json.Marshal(at.introspect(t, form).body)
	if err != nil {
		t.Fatal(err)
	}
	var token cipherfake.Token
	if err := json.Unmarshal(encoded, &token); err != nil {
		t.Fatal(err)
	}
	return token
}

func TestAMintedTokenIsAnsweredAsItWasMinted(t *testing.T) {
	t.Parallel()
	broker, at := serve(t)
	person := read(t, at, url.Values{"token": {broker.MintToken(cipherfake.Token{Person: "ada@example.com", ProjectScope: cipheroauth.ProjectScopePerson})}})
	if !person.Active || person.Person != "ada@example.com" || person.ProjectScope != "person" || person.ClientID != "dispatch-token-exchange" ||
		person.ValidFor == nil || *person.ValidFor != 6 {
		t.Errorf("a person's token is answered %+v, want it live for them and good for 6 seconds", person)
	}
	if want := `{"approve_only":false,"binding_generation":0,"on_behalf_of":"person:ada@example.com","projects":[],"read_only":false,"scope":"person"}`; string(person.Authority) != want {
		t.Errorf("its authority is %s, want %s", person.Authority, want)
	}
	soon := time.Now().Add(3 * time.Second).Unix()
	session := read(t, at, url.Values{"token": {broker.MintToken(cipherfake.Token{
		Session: "acme-agent", Person: "ada@example.com", ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"ACME"}, ExpiresAt: soon,
	})}})
	if session.Session != "acme-agent" || !slices.Equal(session.Projects, []string{"ACME"}) || session.ExpiresAt != soon ||
		session.ValidFor == nil || *session.ValidFor > 2 {
		t.Errorf("a session's token that ends in 3 seconds is answered %+v, want it good for at most 2", session)
	}
	ended := read(t, at, url.Values{"token": {broker.MintToken(cipherfake.Token{Person: "ada@example.com", ExpiresAt: time.Now().Unix()})}})
	if ended.Active {
		t.Errorf("a token whose expiry passed is answered %+v, want it not active", ended)
	}
}

// The conformance table holds the token that a daemon's trade answers to the broker's.
func TestADelegatedTokenIsAnsweredAsATradedOneIs(t *testing.T) {
	t.Parallel()
	b := openFake(t)(t).(*fakeHalf)
	at, daemon, key, session := b.delegation(t)
	traded := at.trade(t, internalciphertest.DelegationForm(session, daemon), at.proof(t, key)).member("access_token")
	want := read(t, at, url.Values{"token": {traded}})
	got := read(t, at, url.Values{"token": {b.MintDelegatedToken(daemon, cipherfake.Token{Session: session, Person: "agent@example.com"})}})
	want.ExpiresAt, got.ExpiresAt = 0, 0
	if !got.Active || !reflect.DeepEqual(got, want) {
		t.Errorf("a minted delegated token is answered %+v, want the traded one's %+v", got, want)
	}
	b.RevokeToken(daemon)
	defer func() {
		if recover() == nil {
			t.Error("a revoked daemon's token gave a delegated token")
		}
	}()
	b.MintDelegatedToken(daemon, cipherfake.Token{Session: session, Person: "agent@example.com"})
}

// The fixture is the broker's own answer, captured from its server.
func TestTheKeySetOutageIsTheBrokersAnswer(t *testing.T) {
	t.Parallel()
	captured := ciphertest.ReadUnreadableKeySet(t).JSONRoute
	want := cipherfake.Answer{
		Status: captured.Status, ContentType: captured.ContentType, RetryAfter: captured.RetryAfter, Body: string(captured.Body),
	}
	if got := cipherfake.KeySetOutage(captured.RetryAfter); got != want {
		t.Errorf("the outage is\n\t%+v\nwant\n\t%+v", got, want)
	}
}

func TestRevokingASignInEndsTheTokensOfItsKey(t *testing.T) {
	t.Parallel()
	b := openFake(t)(t).(*fakeHalf)
	b.box(t, owner)
	row := b.signIns[0]
	its := b.MintToken(cipherfake.Token{Person: owner, Thumbprint: row.Thumbprint})
	anothers := b.MintToken(cipherfake.Token{Person: owner, Thumbprint: thumbprint(t, newKey(t))})
	if got, want := revokeSignIn(t, b, row.SignInID, owner).String(), "200 {state:revoked tokens_ended:1}"; got != want {
		t.Errorf("the revocation answered %s, want %s", got, want)
	}
	if read(t, b.at, url.Values{"token": {its}}).Active || !read(t, b.at, url.Values{"token": {anothers}}).Active {
		t.Error("the revocation did not end the token of the sign-in's key alone")
	}
}

func TestAHeldPersonsTokenIsActiveAndHeldAndTheirTradesAreRefused(t *testing.T) {
	t.Parallel()
	b := openFake(t)(t).(*fakeHalf)
	token := url.Values{"token": {b.MintToken(cipherfake.Token{Person: "Exchange@Example.com", ProjectScope: cipheroauth.ProjectScopePerson})}}
	trade := func() string {
		subject := "subject"
		b.PutSubject(cipheroauth.SubjectTokenTypeKubernetes, subject, cipherfake.Token{Session: "worker", Person: "exchange@example.com"})
		return b.at.trade(t, ciphertest.PodExchangeForm(subject, ""), b.at.proof(t, newKey(t))).String()
	}
	delegate := func() string {
		at, actor, key, session := b.delegation(t)
		return at.trade(t, internalciphertest.DelegationForm(session, actor), at.proof(t, key)).String()
	}
	b.Hold("exchange@example.com", true)
	b.Hold("agent@example.com", true)
	if held := read(t, b.at, token); !held.Active || !held.Held {
		t.Errorf("a held person's token is answered %+v, want it active and held", held)
	}
	if got, want := trade(), "400 {error:membership_held error_description:string}"; got != want {
		t.Errorf("a held person's trade answered %s, want %s", got, want)
	}
	if got, want := delegate(), "400 DELEGATION_SUBJECT_HELD {error:invalid_grant error_description:string}"; got != want {
		t.Errorf("the trade for a held person's session answered %s, want %s", got, want)
	}
	b.Hold("exchange@example.com", false)
	if released := read(t, b.at, token); !released.Active || released.Held {
		t.Errorf("after the hold the token is answered %+v, want it active and not held", released)
	}
	if got := trade(); got[:3] != "200" {
		t.Errorf("after the hold the trade answered %s, want a token", got)
	}
}

func TestAPersonsProjectsChangeWhatANewTokenNamesAndWhatACurrentReadKeeps(t *testing.T) {
	t.Parallel()
	broker, at := serve(t)
	named := cipherfake.Token{Session: "acme-agent", Person: "ada@example.com", ProjectScope: cipheroauth.ProjectScopeNamed}
	broker.SetProjects("Ada@Example.com", "BETA", "ACME")
	before := broker.MintToken(named)
	broker.SetProjects("ada@example.com", "ACME", "GAMMA")
	if got := read(t, at, url.Values{"token": {before}}); !slices.Equal(got.Projects, []string{"ACME", "BETA"}) || got.IssuedProjects != nil {
		t.Errorf("a token issued before the change names %v, want the list it was issued with", got.Projects)
	}
	current := read(t, at, url.Values{"token": {before}, "envoy_projects": {"current"}})
	if !slices.Equal(current.Projects, []string{"ACME"}) || !slices.Equal(current.IssuedProjects, []string{"ACME", "BETA"}) || current.ProjectsCheckedAt == 0 {
		t.Errorf("a read of the current projects is answered %+v, want ACME alone of the issued ACME and BETA", current)
	}
	if got := read(t, at, url.Values{"token": {broker.MintToken(named)}}); !slices.Equal(got.Projects, []string{"ACME", "GAMMA"}) {
		t.Errorf("a token issued after the change names %v, want ACME and GAMMA", got.Projects)
	}
}

func TestABrokerThatStoppedAnsweringHangsUntilReleased(t *testing.T) {
	t.Parallel()
	broker, at := serve(t)
	release := broker.StopAnswering(cipherfake.Hang)
	defer release()
	leaves, leave := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer leave()
	if _, err := at.approver().Approve(leaves, unknownRecord, cipherwire.DecideRequest{Approver: owner}, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a call to a broker that hangs ended with %v, want its own deadline", err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := at.approver().PendingCount(t.Context(), owner, "")
		answered <- err
	}()
	select {
	case err := <-answered:
		t.Fatalf("a call ended with %v before the broker was released", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	if err := <-answered; err != nil {
		t.Fatalf("the call that hung ended with %v, want its answer once the broker was released", err)
	}
	if got := count(t, &fakeHalf{at: at}, owner, "").String(); got != "200 {pending:0}" {
		t.Errorf("a call after the release answered %s", got)
	}
}

func TestABrokerThatStoppedAnsweringDropsConnectionsUntilReleased(t *testing.T) {
	t.Parallel()
	broker, at := serve(t)
	release := broker.StopAnswering(cipherfake.Drop)
	_, err := at.approver().PendingCount(t.Context(), owner, "")
	var refused *ciphercontrol.RefusedError
	if err == nil || errors.As(err, &refused) {
		t.Fatalf("a call to a broker that drops connections ended with %v, want no answer", err)
	}
	release()
	if _, err := at.approver().PendingCount(t.Context(), owner, ""); err != nil {
		t.Fatalf("a call after the release ended with %v", err)
	}
}

func TestTheDeviceGrantAndTheDispatchSignInAreOfferedAsTheTestSays(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		prepare func(*cipherfake.Broker)
		want    ciphercontrol.Capabilities
	}{
		"a new broker":                  {func(*cipherfake.Broker) {}, ciphercontrol.Capabilities{DeviceGrant: true}},
		"the sign-in on":                {func(b *cipherfake.Broker) { b.ServeDispatchSignIn(true) }, ciphercontrol.Capabilities{DeviceGrant: true, DispatchSignIn: true}},
		"the grant off, the sign-in on": {func(b *cipherfake.Broker) { b.ServeDispatchSignIn(true); b.ServeDeviceGrant(false) }, ciphercontrol.Capabilities{}},
	} {
		t.Run(name, func(t *testing.T) {
			broker, at := serve(t)
			row.prepare(broker)
			got, err := at.approver().Capabilities(t.Context())
			if err != nil || got != row.want {
				t.Errorf("the client reads %+v, %v; want %+v", got, err, row.want)
			}
		})
	}
}

func TestDecisionsAreReadBackRefusedOnesIncluded(t *testing.T) {
	t.Parallel()
	b := openFake(t)(t).(*fakeHalf)
	login, box := b.login(t, "ada@example.com", "person"), b.box(t, "ada@example.com")
	secret := b.secret(t, false)
	approve(t, b, login.recordID, decision("ada@example.com", login.code, "person"), false)
	deny(t, b, box.recordID, decision("eve@example.com", box.code), true)
	approve(t, b, secret, cipherwire.DecideRequest{Approver: owner}, true)
	approve(t, b, unknownRecord, decision("ada@example.com", login.code), true)
	sent := b.Decisions()
	if len(sent) != 3 {
		t.Fatalf("the broker was sent %+v, want the three for records it holds", sent)
	}
	if one := sent[0]; one.Action != "approve" || one.RecordID != login.recordID || one.BrowserHeader != "" ||
		one.Request.Approver != "ada@example.com" || one.Request.Scopes == nil || !slices.Equal(*one.Request.Scopes, []string{"person"}) {
		t.Errorf("the first decision is %+v, want ada's approval of person away from the browser", one)
	}
	if one := sent[1]; one.Action != "deny" || one.RecordID != box.recordID || one.BrowserHeader != "true" || one.Request.Approver != "eve@example.com" {
		t.Errorf("the second decision is %+v, want eve's refused denial at the browser", one)
	}
	if one := sent[2]; one.RecordID != secret {
		t.Errorf("the third decision is %+v, want the secret request's", one)
	}
}

func TestLossesAreReadBackWhereTheBrokerTookThem(t *testing.T) {
	t.Parallel()
	b := openFake(t)(t).(*fakeHalf)
	recorded := time.Date(2026, 9, 27, 8, 30, 0, 0, time.UTC)
	inProject := cipherwire.AccessLoss{ID: "loss-1", Person: "ada@example.com", Project: "ACME", RecordedAt: recorded}
	limited := cipherwire.AccessLoss{ID: "loss-2", Person: "ada@example.com", Limited: true, RecordedAt: recorded}
	everybodys := cipherwire.AccessLoss{ID: "loss-3", Project: "ACME", RecordedAt: recorded}
	tell(t, b, inProject, limited)
	tell(t, b, manyLosses(cipherwire.MaxAccessLosses+1)...)
	tell(t, b, everybodys)
	tell(t, b, inProject)
	if told, want := b.Losses(), []cipherwire.AccessLoss{inProject, limited, everybodys, inProject}; !slices.Equal(told, want) {
		t.Errorf("the broker was told\n\t%+v\nwant\n\t%+v", told, want)
	}
}

func TestARequestThatWaitsOnAnyoneIsInItsOperatorsInboxAndAnyoneDismissesIt(t *testing.T) {
	t.Parallel()
	broker, at := serve(t)
	broker.SetPending(cipherfake.PendingRow{Approver: cipherfake.Anyone, Operator: owner, PendingEntry: cipherwire.PendingEntry{
		RecordID: unknownRecord, Kind: "agent_secret", State: "expired", RequestedAt: time.Now(),
	}})
	b := &fakeHalf{at: at}
	if got := inbox(t, b, "eve@example.com").ids("pending", "record_id"); len(got) != 0 {
		t.Errorf("another person's Inbox holds %v, want nothing", got)
	}
	if got := inbox(t, b, owner).ids("pending", "record_id"); !slices.Equal(got, []string{unknownRecord}) {
		t.Errorf("the operator's Inbox holds %v, want the request", got)
	}
	if got := dismiss(t, b, unknownRecord, "eve@example.com"); got.status != http.StatusOK {
		t.Errorf("another person's dismissal answered %s, want it taken", got)
	}
}

// The broker hides a request from a person only once it has read it.
func TestAPageReadsOnPastTheRequestsThatItHides(t *testing.T) {
	t.Parallel()
	const eve = "eve@example.com"
	made := time.Now().Add(-time.Hour)
	for name, row := range map[string]struct {
		operators []string // of the requests, newest first
		limit     int
		ids       []string
		sizes     []any
	}{
		"a page with one hidden is short":              {[]string{owner, eve, owner}, 2, []string{"request-0", "request-2"}, []any{1.0, 1.0}},
		"a page with each one hidden is passed":        {[]string{eve, eve, owner, owner}, 1, []string{"request-2", "request-3"}, []any{1.0, 1.0}},
		"a page with each one left hidden is the last": {[]string{owner, eve, eve}, 1, []string{"request-0"}, []any{1.0, 0.0}},
	} {
		t.Run(name, func(t *testing.T) {
			broker, at := serve(t)
			var rows []cipherfake.PendingRow
			for i, operator := range row.operators {
				rows = append(rows, cipherfake.PendingRow{Approver: cipherfake.Anyone, Operator: operator, PendingEntry: cipherwire.PendingEntry{
					RecordID: fmt.Sprintf("request-%d", i), Kind: "agent_secret", State: "pending", RequestedAt: made.Add(-time.Duration(i) * time.Minute),
				}})
			}
			broker.SetPending(rows...)
			ids, sizes := readPages(t, &fakeHalf{at: at}, owner, ciphercontrol.PendingPage{Limit: row.limit})
			if !slices.Equal(ids, row.ids) || !slices.Equal(sizes, row.sizes) {
				t.Errorf("the pages hold %v of %v, want %v of %v", sizes, ids, row.sizes, row.ids)
			}
		})
	}
}

func TestARefusalCarriesAnAnswerID(t *testing.T) {
	t.Parallel()
	_, at := serve(t)
	_, err := at.approver().PendingCount(t.Context(), "", "")
	var refused *ciphercontrol.RefusedError
	if !errors.As(err, &refused) || refused.Refusal.AnswerID == "" {
		t.Errorf("a refusal is %+v, want one with an answer_id", err)
	}
}

func TestResetDropsWhatWasPutInAndKeepsTokens(t *testing.T) {
	t.Parallel()
	b := openFake(t)(t).(*fakeHalf)
	login := b.login(t, owner)
	b.grant(t)
	b.serviceLogin(t)
	b.box(t, owner)
	live, revoked := b.MintToken(cipherfake.Token{Person: owner}), b.MintToken(cipherfake.Token{Person: owner})
	b.RevokeToken(revoked)
	b.Hold(owner, true)
	b.ServeDeviceGrant(false)
	deny(t, b, login.recordID, decision("eve@example.com", login.code), false)
	tell(t, b, loss(owner, "ACME"))

	b.Reset()

	for name, got := range map[string]string{
		"200 {pending:[]}":     inbox(t, b, owner).String(),
		"200 {grants:[]}":      grants(t, b, owner).String(),
		"200 {credentials:[]}": machineLogins(t, b, owner).String(),
		"200 {signins:[]}":     signIns(t, b, owner).String(),
		"404 NO_SUCH_CODE":     lookUp(t, b, login.code, false).String(),
	} {
		if got != name {
			t.Errorf("after a reset a list answered %s, want %s", got, name)
		}
	}
	if sent := b.Decisions(); len(sent) != 0 {
		t.Errorf("after a reset the decisions are %+v, want none", sent)
	}
	if told := b.Losses(); len(told) != 0 {
		t.Errorf("after a reset the losses are %+v, want none", told)
	}
	if capabilities, err := b.at.approver().Capabilities(t.Context()); err != nil || !capabilities.DeviceGrant || capabilities.DispatchSignIn {
		t.Errorf("after a reset the client reads %+v, %v; want the device grant alone", capabilities, err)
	}
	if token := read(t, b.at, url.Values{"token": {live}}); !token.Active || token.Held {
		t.Errorf("after a reset a live token is answered %+v, want it active and not held", token)
	}
	if token := read(t, b.at, url.Values{"token": {revoked}}); token.Active {
		t.Errorf("after a reset a revoked token is answered %+v, want it not active", token)
	}
}

func TestExchangeWithDecidesATrade(t *testing.T) {
	t.Parallel()
	broker, at := serve(t)
	key := newKey(t)
	broker.ExchangeWith(func(trade cipherfake.Trade) (cipherfake.Token, *cipherfake.OAuthError) {
		if trade.Form.Get("subject_token") != "known" {
			return cipherfake.Token{}, &cipherfake.OAuthError{Error: "invalid_grant", Description: "unknown"}
		}
		return cipherfake.Token{Session: trade.Thumbprint}, nil
	})
	if got, want := at.trade(t, ciphertest.PodExchangeForm("other", ""), at.proof(t, key)).String(), "400 {error:invalid_grant error_description:string}"; got != want {
		t.Errorf("a trade that the test refuses answered %s, want %s", got, want)
	}
	traded := at.trade(t, ciphertest.PodExchangeForm("known", ""), at.proof(t, key)).member("access_token")
	if token := read(t, at, url.Values{"token": {traded}}); token.Session != thumbprint(t, key) || token.Thumbprint != thumbprint(t, key) {
		t.Errorf("a trade that the test takes gave %+v, want its token bound to the proof's key", token)
	}
}

func TestASessionTokenIsBoundToTheKeyOfItsProof(t *testing.T) {
	t.Parallel()
	broker, at := serve(t)
	key := newKey(t)
	asked := sessionTokenAsked(t, key)
	asks := func(asked cipherwire.SessionTokenRequest) string {
		t.Helper()
		_, err := at.approver().SessionToken(t.Context(), asked)
		var refused *ciphercontrol.RefusedError
		if !errors.As(err, &refused) {
			return fmt.Sprint(err)
		}
		return refused.Refusal.Code
	}
	answer, err := at.approver().SessionToken(t.Context(), asked)
	if err != nil {
		t.Fatal(err)
	}
	given, err := answer.Read()
	if err != nil || given.TokenType != "DPoP" || given.Path != "native" || given.ExpiresIn <= 0 || len(given.Authority) == 0 {
		t.Fatalf("the fake gave %s, %v, want a token of the native path with its rights", answer.Body, err)
	}
	token := read(t, at, url.Values{"token": {given.AccessToken}})
	if !token.Active || token.Session != asked.Session || token.Person != asked.Person || token.Thumbprint != thumbprint(t, key) || !slices.Equal(token.Projects, asked.Projects) {
		t.Errorf("the token is answered %+v, want it live for its session, its person, its projects and the proof's key", token)
	}
	if got := asks(asked); got != "SESSION_PROOF_INVALID" {
		t.Errorf("the same proof again answered %s, want SESSION_PROOF_INVALID", got)
	}

	ended := sessionTokenAsked(t, key)
	if err := at.approver().TellLosses(t.Context(), cipherwire.AccessLosses{Losses: []cipherwire.AccessLoss{{ID: "one", AgentToken: ended.AgentToken}}}); err != nil {
		t.Fatal(err)
	}
	if got := asks(ended); got != "AGENT_TOKEN_ENDED" {
		t.Errorf("an agent token whose end was told answered %s, want AGENT_TOKEN_ENDED", got)
	}
	broker.Hold(asked.Person, true)
	if got := asks(sessionTokenAsked(t, key)); got != "MEMBERSHIP_HELD" {
		t.Errorf("a held person's agent token answered %s, want MEMBERSHIP_HELD", got)
	}
}
