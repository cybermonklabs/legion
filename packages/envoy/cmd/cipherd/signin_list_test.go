package main

import (
	"context"
	"crypto/ed25519"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinclient/signinclienttest"
	"github.com/sjawhar/envoy/signinends"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

const signInSource = "example-signin"

// signInRig is one copy of the login whose hub and whose sign-in service note what it asks them, in its
// order: "hub <label>" for each row of a look that reaches the hub, and the requests of signinendstest.
type signInRig struct {
	*looksRig
	service *signinendstest.Service
	cut     *connectionCut
	deps    natscallout.Deps
	// looks has each look wait at the hub until the channel that it sends here is closed. It is nil for looks that go on.
	looks chan chan struct{}

	mu    sync.Mutex
	away  bool
	asked []string
}

func (r *signInRig) note(what ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, what...)
}

func (r *signInRig) notes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

func (r *signInRig) hubIsAway(away bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.away = away
}

func (r *signInRig) askHub(ctx context.Context, rows []closer.Row, _ ...closer.Inquiry) (closer.Report, error) {
	if r.looks != nil {
		release := make(chan struct{})
		select {
		case r.looks <- release:
			<-release
		case <-ctx.Done():
			return closer.Report{}, ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	report := closer.Report{States: make([]closer.State, len(rows))}
	if r.away {
		report.Unheld = []string{"n1", "n2"}
	}
	for i, row := range rows {
		report.States[i] = closer.Waiting
		if !r.away {
			r.asked = append(r.asked, "hub "+row.Label)
		}
	}
	return report, nil
}

type notedSignInClient struct {
	*signinendstest.Service
	rig *signInRig
}

func (c notedSignInClient) Changes(ctx context.Context, after, highest signinends.Position) (signinends.Changes, error) {
	c.rig.note("changes from " + after.EntryID)
	return c.Service.Changes(ctx, after, highest)
}

func newSignInRig(t *testing.T, service *signinendstest.Service) *signInRig {
	t.Helper()
	r := &signInRig{looksRig: newLooksRig(t), service: service}
	r.sets = []cutSet{{servers: []string{"n1", "n2"}, ask: r.askHub}}
	login := &loginDatabase{ready: make(chan struct{})}
	login.label.Store(&r.label)
	close(login.ready)
	list, err := signinlist.Open(signinlist.Settings{
		Client: notedSignInClient{service, r}, Source: signInSource, Database: &logindb.Database{Pool: r.ends.Pool, Schema: r.ends.Schema}, Registry: r.registry,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(list.Close)
	r.cut = &connectionCut{looks: r.cutLooks, login: login, waits: newLookWaits()}
	r.cut.follow(list, &r.deps)
	return r
}

func (r *signInRig) run(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { r.cut.run(ctx) })
	t.Cleanup(func() {
		stop()
		running.Wait()
	})
}

func (r *signInRig) await(t *testing.T, what string) {
	t.Helper()
	testwait.WithinPolling(t, soon, 10*time.Millisecond, what, func() bool { return slices.Contains(r.notes(), what) })
}

func (r *signInRig) requireBefore(t *testing.T, first, second string) {
	t.Helper()
	notes := r.notes()
	if at := slices.Index(notes, first); at < 0 || at > slices.Index(notes, second) {
		t.Errorf("the copy asked %q, want %q before %q", notes, first, second)
	}
}

func TestTheNextRequestWaitsUntilTheCutOfTheLastEndsHasBegun(t *testing.T) {
	t.Parallel()
	service := signinendstest.New("h1")
	r := newSignInRig(t, service)
	r.run(t)
	service.End("token", "token-1")
	r.await(t, "changes from h1-1")
	r.requireBefore(t, "hub label-of-token-token-1", "changes from h1-1")

	r.hubIsAway(true)
	service.End("credential", "credential-2")
	testwait.WithinPolling(t, soon, 10*time.Millisecond, "the second end to be stored", func() bool {
		var stored int
		return r.ends.Pool.QueryRow(t.Context(), `select count(*) from nats_cuts`).Scan(&stored) == nil && stored == 2
	})
	if testwait.Holds(lookEvery+time.Second, 10*time.Millisecond, func() bool { return slices.Contains(r.notes(), "changes from h1-2") }) {
		t.Error("the copy confirmed an end whose connections it could not begin to close")
	}
	r.hubIsAway(false)
	r.await(t, "changes from h1-2")
	r.requireBefore(t, "hub label-of-credential-credential-2", "changes from h1-2")
	if standing, err := r.deps.SignInList(t.Context(), []signinlist.Record{{Kind: "credential", ID: "credential-2"}}); err != nil || !standing.Ended {
		t.Errorf("a sign-in by the ended credential finds %+v (%v), want its end", standing, err)
	}
}

func TestACopyConfirmsTheEndsOfAnotherOneOnlyAfterALookOfItsOwn(t *testing.T) {
	t.Parallel()
	service := signinendstest.New("h1")
	service.End("token", "token-1")
	r := newSignInRig(t, service)
	store := signinlist.Store{Pool: r.ends.Pool, Schema: r.ends.Schema, Source: signInSource}
	start, _, err := store.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (signinends.Reader{Client: service}).Read(t.Context(), start, store.Apply); err != nil {
		t.Fatal(err)
	}
	r.run(t)
	r.await(t, "changes from h1-1")
	r.requireBefore(t, "hub label-of-token-token-1", "changes from h1-1")
}

func TestALookThatBeganBeforeACallerAsksIsNotItsOwn(t *testing.T) {
	t.Parallel()
	r := newSignInRig(t, signinendstest.New("h1"))
	r.cut.list, r.looks = nil, make(chan chan struct{})
	if _, err := r.ends.Pool.Exec(t.Context(), `insert into nats_cuts (kind, record, cause) values ('token', 'token-1', 'revoked')`); err != nil {
		t.Fatal(err)
	}
	r.run(t)
	first := testwait.Receive(t, "the first look", r.looks)
	returned := make(chan error, 1)
	go func() { returned <- r.cut.waits.wait(t.Context()) }()
	testwait.Eventually(t, "the caller to wait", func() bool {
		r.cut.waits.mu.Lock()
		defer r.cut.waits.mu.Unlock()
		return len(r.cut.waits.waiting) > 0
	})
	close(first)
	second := testwait.Receive(t, "the second look", r.looks)
	if len(returned) > 0 {
		t.Error("a look that began before the caller asked has confirmed its end")
	}
	close(second)
	if err := testwait.Receive(t, "the caller to go on", returned); err != nil {
		t.Error(err)
	}
}

func TestTheSignInClientNeedsAnAddressThatItCanTrust(t *testing.T) {
	t.Parallel()
	if client, err := openSignInClient(config.SignInList{}); client != nil || err != nil {
		t.Errorf("without an address the client is %v (%v), want none", client, err)
	}
	key := make(ed25519.PublicKey, ed25519.PublicKeySize)
	list := config.SignInList{URL: "https://signin.example.com/ends", Source: "example-signin", Keys: map[string]ed25519.PublicKey{"k1": key}}
	if client, err := openSignInClient(list); client != nil || err == nil || !strings.Contains(err.Error(), config.NATSSignInListKeysVariable) {
		t.Errorf("with a key of zeros the client is %v (%v), want a refusal that names the setting", client, err)
	}
	key[0] = 1
	if client, err := openSignInClient(list); client == nil || err != nil {
		t.Errorf("with an address the client is %v (%v), want one", client, err)
	}
	for what, address := range map[string]string{
		"at a name that can lead elsewhere": "http://localhost:8080/ends",
		"with no encryption":                "http://signin.example.com",
		"with no host":                      "https:///ends",
		"with another scheme":               "nats://signin.example.com",
		"with a password":                   "https://a:secret@signin.example.com",
		"with a fragment":                   "https://signin.example.com/ends#first",
	} {
		list.URL = address
		client, err := openSignInClient(list)
		if client != nil || err == nil || !strings.Contains(err.Error(), config.NATSSignInListURLVariable) || strings.Contains(err.Error(), address) {
			t.Errorf("%s the client is %v (%v), want a refusal that names the setting and not its value", what, client, err)
		}
	}
}

// The service writes a kind only once each program that asks names it. So a kind that is named here and matches no
// connection ends nothing. TestAnEndAtTheSignInServiceIsCutWithinTenSeconds has a session for each of these.
func TestEachRequestNamesTheKindsWhoseConnectionsTheLoginFinds(t *testing.T) {
	t.Parallel()
	authority := signinclienttest.New(t)
	asked := make(chan []string, 2)
	address := signinclienttest.Serve(t, func(question signinclienttest.Question) string {
		asked <- question.Kinds
		return ""
	})
	client, err := openSignInClient(config.SignInList{URL: address, Source: signinclienttest.Source, Keys: map[string]ed25519.PublicKey{signinclienttest.KeyID: authority.Public}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = client.Changes(t.Context(), signinends.Position{History: "h1"}, signinends.Position{History: "h1"})
	_, _ = client.Snapshot(t.Context(), signinends.Cursor{}, signinends.Position{})
	close(asked)
	requests := 0
	for kinds := range asked {
		requests++
		if want := []string{"token", "credential", "signin", "person", "service"}; !slices.Equal(kinds, want) {
			t.Errorf("a request names the kinds %q, want %q", kinds, want)
		}
	}
	if requests != 2 {
		t.Errorf("the service got %d requests, want 2", requests)
	}
}
