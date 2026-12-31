package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testpool"
)

func TestTheConfiguredSourceJudgesBothLoginStoresAndCountsAChangedList(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := testpool.NewPool(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := accesswire.NewKeys(&private.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := accesswire.NewSigner(private)
	if err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	paths := newSessionPaths(pool, address.Query().Get("search_path"), config.NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Offered}}, false, natscallout.NewMetrics(registry))
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{"person@example.com": projectaccess.MemberFull})
	client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	paths.withDispatch(config.Config{NATS: config.NATSCallout{AccessKeys: &keys}}, client)
	source := people.Store{Pool: pool, Schema: paths.store.Schema, Cuts: ends.Store{Pool: pool, Schema: paths.store.Schema}}
	apply := func(number int64, state accesswire.ProjectState) {
		t.Helper()
		body, err := accesswire.Encode(accesswire.List{Projects: []accesswire.Project{{Key: "P", State: state}}})
		if err != nil {
			t.Fatal(err)
		}
		pending, err := source.BeginRead(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		answer, err := signer.Answer(pending.Question, number, body, accesswire.MaxWait)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := source.Apply(t.Context(), pending, answer, keys); err != nil {
			t.Fatal(err)
		}
	}
	apply(10, accesswire.Public)
	right := sessionpath.RightOf(t.Context(), oauthwire.Introspection{Person: "person@example.com", ProjectScope: rights.ScopePerson, Projects: []string{"P"}}, paths.member)
	if right.Subject.Member != rights.MemberFull {
		t.Fatalf("configured membership = %q, want full", right.Subject.Member)
	}
	login := sessionpath.Login{Session: "ses_configured_source", Holder: "person:person@example.com", Told: sessionpath.Told{Path: sessionpath.Native}, Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}, Judge: right.Check}
	before, refused, err := paths.atTheHub(t.Context(), login)
	if err != nil || refused != nil || before.Access == nil {
		t.Fatalf("configured path admission = %+v, %+v, %v, want the applied list", before, refused, err)
	}
	list := sessionlist.List{Access: rights.ScopePerson, Projects: []string{"P"}, Identity: login.Holder, Member: right.Subject.Member, Judged: before.Access.Hash}
	apply(11, accesswire.Private)
	id, _, err := paths.holdList(t.Context(), login.Session, list, time.Minute)
	var changed *people.Changed
	if id != "" || !errors.As(err, &changed) || !errors.Is(right.Check(&changed.State), rights.ErrRenew) {
		t.Fatalf("configured Hold = %q, %v, want the changed list and lost authority", id, err)
	}
	for _, sample := range []string{
		`broker_nats_callout_reads_total{read="path",result="ok"} 1`,
		`broker_nats_callout_reads_total{read="project_list",result="changed"} 1`,
		`broker_nats_callout_reads_total{read="project_list",result="no_answer"} 0`,
	} {
		if text := string(registry.Text("broker_nats_callout_reads_total")); !strings.Contains(text, sample+"\n") {
			t.Fatalf("configured read count lacks %s:\n%s", sample, text)
		}
	}
	login.Session = "ses_configured_lost"
	if _, refused, err := paths.atTheHub(t.Context(), login); err != nil || refused == nil || !errors.Is(refused.Cause, rights.ErrRenew) {
		t.Fatalf("configured lost path = %+v, %v, want lost authority", refused, err)
	}
	var stored int
	if err := pool.QueryRow(t.Context(), `select count(*) from `+paths.store.Schema+`.session_lists`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("configured lost authority stored %d lists: %v", stored, err)
	}
}

const (
	namesNobody        = "UNNAMED"
	namesEverybody     = "NAMED"
	privateToEverybody = "PRIVATE"

	letIn             = "in"
	letInUntilContact = "in until ten minutes after the last contact"
)

type lastAnswerStand struct {
	store    *store.Store
	schema   string
	source   dispatchSource
	key      *ecdsa.PrivateKey
	sessions atomic.Int64
}

type hubProcess struct {
	*lastAnswerStand
	paths  sessionPaths
	gate   *hold.Gate
	client *projectaccess.Client
}

func newLastAnswerStand(t *testing.T) *lastAnswerStand {
	t.Helper()
	dsn := storetest.URL(t)
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	s := &lastAnswerStand{store: st, schema: address.Query().Get("search_path"), key: proofKey(t)}
	s.source = newDispatchSource(t, st.Pool, s.schema)
	return s
}

func (s *lastAnswerStand) process(t *testing.T, dispatch string, account projectaccesstest.StaticAccount, now func() time.Time) *hubProcess {
	t.Helper()
	client := projectaccess.New(dispatch, account, &http.Client{})
	client.UseClock(now)
	quiet := slog.New(slog.DiscardHandler)
	client.Keep(s.store, quiet, nil)
	return s.composed(client, &s.source.keys, hold.New(hold.Config{Access: client, Log: quiet}))
}

func (s *lastAnswerStand) composed(client *projectaccess.Client, keys *accesswire.Keys, gate *hold.Gate) *hubProcess {
	cfg := config.Config{NATS: config.NATSCallout{AccessKeys: keys}}
	cfg.SignIn.Domain = "example.com"
	p := &hubProcess{lastAnswerStand: s, gate: gate, client: client, paths: newSessionPaths(s.store.Pool, s.schema,
		config.NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}}, false, nil)}
	p.paths.withDispatch(cfg, client)
	return p
}

func (p *hubProcess) signIn(t *testing.T, who, project string) (outcome string, took time.Duration) {
	t.Helper()
	const token, nonce, budget = "a-token", "a-nonce", 1500 * time.Millisecond
	thumbprint, err := proof.Thumbprint(&p.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := cipherclient.ConnectionProof(p.key, token, nonce)
	if err != nil {
		t.Fatal(err)
	}
	answer := oauthwire.Introspection{Active: true, Session: fmt.Sprintf("ses_last_answer_%d", p.sessions.Add(1)), Person: who, ClientID: oauthwire.ExchangeClientID,
		ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, Thumbprint: thumbprint,
		ExpiresAt: time.Now().Add(15 * time.Minute).Unix(), ValidFor: new(int64(8)),
		Path: oauthwire.SessionPath{Path: "native", Programs: []string{"legacy", "native"}}}
	member, each := p.paths.memberKinds()
	for range 20 {
		var unread error
		asked := member
		if member != nil {
			asked = func(ctx context.Context, person string) (rights.Member, error) {
				kind, err := member(ctx, person)
				if err != nil && ctx.Err() != nil {
					unread = errors.Join(unread, err)
				}
				return kind, err
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), budget)
		began := time.Now()
		decision, err := natscallout.Decide(ctx, natscallout.Deps{
			Introspect: func(ctx context.Context, _ string) (oauthwire.Introspection, error) {
				return oauth.HoldAnswer(answer, p.gate.Decide(ctx, who))
			},
			Paths: func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
				admission, refused, err := p.paths.atTheHub(ctx, login)
				unread = errors.Join(unread, err)
				return admission, refused, err
			},
			Lists: func(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
				id, differs, err := p.paths.holdList(ctx, session, list, lasts)
				unread = errors.Join(unread, err)
				return id, differs, err
			},
			NativeGrant: natsgrant.Session, Member: asked, EachMember: each,
		}, nil, natscallout.Request{Received: began, Nonce: nonce, Token: token, Sig: base64.RawURLEncoding.EncodeToString([]byte(signed))})
		took = time.Since(began)
		cancel()
		var refused *natscallout.Refusal
		switch {
		case unread != nil:
			t.Logf("the database did not answer the sign-in of %s in time: %v", who, unread)
			continue
		case errors.As(err, &refused):
			return refused.Label, took
		case err != nil:
			t.Fatal(err)
		case time.Until(decision.Expires) <= time.Minute:
			return letInUntilContact, took
		}
		return letIn, took
	}
	t.Fatalf("the database answered no sign-in of %s in time", who)
	return "", 0
}

func (p *hubProcess) listenerServes(t *testing.T, who, project string) {
	t.Helper()
	tokens := oauthstore.New(p.store.Pool)
	if _, err := tokens.Secret(t.Context()); err != nil {
		t.Fatal(err)
	}
	provider, err := oauth.New(oauth.Config{DeviceLifetime: time.Minute, AccessLifetime: time.Minute, RefreshLifetime: time.Minute, ProofSkew: time.Minute, Paths: p.paths.inTokens()}, tokens)
	if err != nil {
		t.Fatal(err)
	}
	session := fmt.Sprintf("ses_listener_%d", p.sessions.Add(1))
	token, err := provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{ID: uuid.NewString(), Session: session, Subject: who, Principal: who, ExpiresAt: time.Now().Add(15 * time.Minute),
		Claims: oauthwire.Claims{Session: session, Person: who, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}}, "a-key")
	if err != nil {
		t.Fatal(err)
	}
	answer, err := provider.IntrospectServedPathAs(t.Context(), token, identity.Account{Kind: kubernetes.Kind, Address: cutReader})
	if err != nil || !answer.Active || answer.StoredPath != string(sessionpath.Legacy) || answer.PathProblem != "" {
		t.Fatalf("the listener is told %+v, %v, want a live token of a session on legacy", answer, err)
	}
}

func TestTheBrokerRefusesToApplyAListWithoutAskingForEachPersonsKind(t *testing.T) {
	t.Parallel()
	full := func(context.Context, string) (rights.Member, error) { return rights.MemberFull, nil }
	applied := &people.Access{}
	for name, row := range map[string]struct {
		access *people.Access
		member sessionpath.MemberOf
		hub    *natscallout.Deps
		starts bool
	}{
		"at-the-hub-and-each-person-is-asked-for":  {applied, full, &natscallout.Deps{Member: full, EachMember: true}, true},
		"at-the-hub-and-nobody-is-asked-for":       {applied, full, &natscallout.Deps{Member: full}, false},
		"at-the-hub-and-its-sign-in-has-no-one":    {applied, full, &natscallout.Deps{EachMember: true}, false},
		"at-the-hub-and-there-is-no-one-to-ask":    {applied, nil, &natscallout.Deps{EachMember: true}, false},
		"at-the-hub-without-a-list":                {nil, full, &natscallout.Deps{Member: full}, true},
		"without-a-hub-and-there-is-one-to-ask":    {applied, full, nil, true},
		"without-a-hub-and-there-is-no-one-to-ask": {applied, nil, nil, false},
		"without-a-hub-and-without-a-list":         {nil, nil, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := sessionPaths{store: sessionpath.Store{Access: row.access}, member: row.member}.checkJudges(row.hub)
			if starts := err == nil; starts != row.starts {
				t.Fatalf("the check at the start answers %v, want a start: %t", err, row.starts)
			}
		})
	}
}

func TestOnlyTheAppliedListMakesTheBrokerAskForThePersonsKind(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ dispatch, list bool }{
		"with Dispatch and its list": {true, true},
		"with Dispatch and no list":  {true, false},
		"without Dispatch":           {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newLastAnswerStand(t)
			s.source.applyList(t, 10, accesswire.List{Projects: []accesswire.Project{{Key: namesNobody, State: accesswire.Public}}})
			dispatch := projectaccesstest.NewServer(t, nil, nil)
			var client *projectaccess.Client
			if row.dispatch {
				client = projectaccess.New(dispatch.URL, dispatch.Account, &http.Client{})
			}
			var keys *accesswire.Keys
			if row.list {
				keys = &s.source.keys
			}
			p := s.composed(client, keys, nil)

			outcome := "not asked"
			for try := 0; try == 0 || try < 20 && outcome == "path_try_again"; try++ {
				outcome, _ = p.signIn(t, fmt.Sprintf("signs-in-%d@example.com", try), namesNobody)
			}
			if outcome != letIn {
				t.Fatalf("the sign-in ends as %s, want %s", outcome, letIn)
			}
			atTheHub := dispatch.Calls()
			if asked := atTheHub > 0; asked != row.list {
				t.Errorf("the sign-in at the hub asked Dispatch for the person's kind: %t, want %t", asked, row.list)
			}
			p.listenerServes(t, "listened-for@example.com", namesNobody)
			if asked := dispatch.Calls() > atTheHub; asked != row.list {
				t.Errorf("the check for a listener asked Dispatch for the person's kind: %t, want %t", asked, row.list)
			}

			member, _ := p.paths.memberKinds()
			if !row.dispatch {
				if member != nil {
					t.Error("a deployment without Dispatch's address asks somebody for a person's kind")
				}
				return
			}
			if member == nil {
				t.Fatal("a deployment with Dispatch's address cannot ask for a person's kind")
			}
			if kind, err := member(t.Context(), "asked-for@example.com"); err != nil || kind != rights.MemberFull {
				t.Errorf("the person's kind is %q, %v, want %q", kind, err, rights.MemberFull)
			}
		})
	}
}

func TestTheHubJudgesByDispatchsLastAnswerWhileDispatchIsAway(t *testing.T) {
	t.Parallel()
	const (
		listLimits, listHolds, neverAsked = "limited-by-the-list@example.com", "held-by-the-list@example.com", "never-asked@example.com"

		lost, contactLost, held, tryAgain = "access_lost", "access_contact_lost", "membership_held", "path_try_again"
	)
	type outcomes struct{ unnamed, named, private string }
	type standing struct{ inContact, afterIt outcomes }
	colleague := standing{outcomes{letIn, letIn, letInUntilContact}, outcomes{letIn, letIn, contactLost}}
	limited := standing{outcomes{lost, letInUntilContact, letInUntilContact}, outcomes{lost, contactLost, contactLost}}
	each := func(outcome string) standing {
		return standing{outcomes{outcome, outcome, outcome}, outcomes{outcome, outcome, outcome}}
	}
	rows := []struct {
		who, kind string
		want      standing
	}{
		{"full@example.com", projectaccess.MemberFull, colleague},
		{"without-a-row@example.com", projectaccess.MemberNone, colleague},
		{"restricted@example.com", projectaccess.MemberRestricted, limited},
		{"without-a-row@elsewhere.example", projectaccess.MemberNone, limited},
		{listLimits, projectaccess.MemberFull, limited},
		{listHolds, projectaccess.MemberFull, each(held)},
		{"of-an-unknown-kind@example.com", "guest-of-honour", each(tryAgain)},
		{neverAsked, projectaccess.MemberNone, each(tryAgain)},
	}

	s := newLastAnswerStand(t)
	kinds, everybody := map[string]string{}, []string{}
	for _, row := range rows {
		kinds[row.who], everybody = row.kind, append(everybody, row.who)
	}
	s.source.applyList(t, 10, accesswire.List{Projects: []accesswire.Project{
		{Key: namesNobody, State: accesswire.Public},
		{Key: namesEverybody, State: accesswire.Public, Named: everybody},
		{Key: privateToEverybody, State: accesswire.Private, Named: everybody},
	}, Limited: []string{listLimits}, OnHold: []string{listHolds}})
	contactIsOld := func(t *testing.T, age time.Duration) {
		t.Helper()
		if _, err := s.store.Pool.Exec(t.Context(), `update `+s.schema+`.dispatch_access_state set contact_at = clock_timestamp() - $1::interval`, age); err != nil {
			t.Fatal(err)
		}
	}

	answers := projectaccesstest.NewServer(t, nil, kinds)
	first := s.process(t, answers.URL, answers.Account, time.Now)
	for _, row := range rows {
		if row.who != neverAsked {
			first.gate.Decide(t.Context(), row.who)
		}
	}
	if err := first.client.AwaitKept(t.Context()); err != nil {
		t.Fatal(err)
	}
	slow := projectaccesstest.NewServer(t, nil, kinds)
	slow.SetStall(300 * time.Millisecond)
	refusing := httptest.NewServer(http.NotFoundHandler())
	refusing.Close()
	outages := map[string]string{"refuses connections": refusing.URL, "never answers": projectaccesstest.NewSilent(t), "answers late": slow.URL}

	judge := func(when string, contact time.Duration, now func() time.Time, skipped string, want func(standing) outcomes) {
		t.Run(when, func(t *testing.T) {
			for how, dispatch := range outages {
				if how == skipped {
					continue
				}
				p := s.process(t, dispatch, slow.Account, now)
				for _, row := range rows {
					if how == "answers late" && row.who == neverAsked {
						continue
					}
					want := want(row.want)
					for project, want := range map[string]string{namesNobody: want.unnamed, namesEverybody: want.named, privateToEverybody: want.private} {
						t.Run(how+"/"+row.who+"/"+project, func(t *testing.T) {
							t.Parallel()
							contactIsOld(t, contact)
							got, took := p.signIn(t, row.who, project)
							if got != want {
								t.Errorf("%s, last answered %q, signs in for %s: %s, want %s", row.who, row.kind, project, got, want)
							}
							t.Logf("the sign-in of %s for %s took %s", row.who, project, took.Round(time.Millisecond))
						})
					}
				}
			}
		})
	}
	judge("nine minutes after the last contact", 9*time.Minute, time.Now, "", func(s standing) outcomes { return s.inContact })
	judge("ten minutes after the last contact", 10*time.Minute, time.Now, "", func(s standing) outcomes { return s.afterIt })
	judge("an hour after the last answers", 9*time.Minute, func() time.Time { return time.Now().Add(projectaccess.KeptAnswerTTL) }, "answers late",
		func(standing) outcomes { return each(tryAgain).afterIt })
}
