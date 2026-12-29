package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/metrics"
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
