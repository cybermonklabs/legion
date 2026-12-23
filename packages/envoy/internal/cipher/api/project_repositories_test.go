// project_repositories_test.go drives GET /v1/project-repositories, the broker's relay to an edge
// listener of Dispatch's answer to "which repositories do a project's issues resolve to", against
// a stand-in of Dispatch's access routes (projectaccesstest) and the real broker otherwise: the
// edge listeners are the ones config.ParseNATSServices reads from a BROKER_NATS_SERVICES value, as
// cmd/cipherd hands them on.
package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// edgeAccount is the edge listener of PRIV, and otherEdgeAccount the edge listener of OTHER.
	edgeAccount      = "system:serviceaccount:example-ns:example-edge-listener"
	otherEdgeAccount = "system:serviceaccount:example-ns:example-other-edge-listener"
	// edgeServices is the BROKER_NATS_SERVICES these tests' broker reads: the two edge listeners,
	// and the Envoy listener, whose grant reaches every project.
	edgeServices = "edge-listener/edge-a/PRIV=" + edgeAccount + " edge-listener/edge-b/OTHER=" + otherEdgeAccount +
		" listener/host-a/*=" + listenerAccount
	repositoriesPath = "/v1/project-repositories"
)

// repositoriesDispatch is the stand-in of Dispatch every test here starts from: PRIV's issues
// resolve to acme/pub and acme/two, OTHER's to acme/other. Each also has the membership answer's
// own list, which the repository answer must not carry, so a broker that relayed it would answer
// acme/member.
func repositoriesDispatch(t *testing.T) *projectaccesstest.Server {
	t.Helper()
	return projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV":  {Visibility: "private", Repositories: []string{"acme/member"}, Resolved: []string{"acme/pub", "acme/two"}},
		"OTHER": {Visibility: "private", Repositories: []string{"acme/member"}, Resolved: []string{"acme/other"}},
	}, nil)
}

// edgeListeners is the edge listeners of services, a BROKER_NATS_SERVICES value, read as the
// broker's start reads them (config.ParseNATSServices, config.NATSCallout.EdgeListeners).
func edgeListeners(t *testing.T, services string) []api.EdgeListener {
	t.Helper()
	parsed, err := config.ParseNATSServices(services, boot.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	return config.NATSCallout{Services: parsed}.EdgeListeners()
}

// newRepositoriesServer is a broker reading Dispatch's answers from dispatch, nil for a broker
// with no BROKER_PROJECT_REPOSITORIES_URL, whose edge listeners are edgeServices' and which lists the
// Envoy listener in BROKER_API_ACCOUNTS too, as a deployment does.
func newRepositoriesServer(t *testing.T, dispatch *projectaccesstest.Server) *testServer {
	t.Helper()
	return newRepositoriesServerOn(t, dispatch, nil)
}

func newRepositoriesServerOn(t *testing.T, dispatch *projectaccesstest.Server, clk clock.Timeouts) *testServer {
	t.Helper()
	edges := edgeListeners(t, edgeServices)
	return newTestServerWith(t, func(d *api.Deps) {
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
		d.EdgeListeners = edges
		if dispatch != nil {
			if clk == nil {
				d.ProjectRepositories = projectrepos.New(dispatch.URL, dispatch.Account, nil)
			} else {
				d.ProjectRepositories = projectrepos.NewOn(clk, dispatch.URL, dispatch.Account, nil)
			}
		}
	})
}

// askRepositories is GET /v1/project-repositories?project=<project> with bearer, safe to call
// from a goroutine: it fails nothing and answers what went wrong.
func askRepositories(base, bearer, project string) (int, []byte, error) {
	return askRepositoriesQuery(base, bearer, "project="+url.QueryEscape(project))
}

// askRepositoriesQueryOn is GET /v1/project-repositories?<query> with bearer sent on ctx, safe to
// call from a goroutine: it fails nothing and answers what went wrong.
func askRepositoriesQueryOn(ctx context.Context, base, bearer, query string) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+repositoriesPath+"?"+query, nil)
	if err != nil {
		return 0, nil, err
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

// askRepositoriesOn is GET /v1/project-repositories?project=<project> with bearer sent on ctx,
// safe to call from a goroutine: it fails nothing and answers what went wrong.
func askRepositoriesOn(ctx context.Context, base, bearer, project string) (int, []byte, error) {
	return askRepositoriesQueryOn(ctx, base, bearer, "project="+url.QueryEscape(project))
}

// askRepositoriesQuery is askRepositories with the query written as given.
func askRepositoriesQuery(base, bearer, query string) (int, []byte, error) {
	return askRepositoriesQueryOn(context.Background(), base, bearer, query)
}

// repositories asks for project's repositories as account, presenting that account's own
// projected ServiceAccount token.
func (ts *testServer) repositories(t *testing.T, account, project string) (int, []byte) {
	t.Helper()
	status, body, err := askRepositories(ts.URL, ts.accountToken(t, account, "", time.Hour), project)
	if err != nil {
		t.Fatal(err)
	}
	return status, body
}

// requireRepositories fails unless the answer is 200 with project's list want, in the wire's own
// fields, an empty list written as [].
func requireRepositories(t *testing.T, status int, body []byte, project string, want []string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s; want 200 with %s's repositories %q", status, body, project, want)
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("the answer %s is no JSON object: %v", body, err)
	}
	var got []string
	if err := json.Unmarshal(answer["repositories"], &got); err != nil || got == nil {
		t.Fatalf("the answer %s carries no list of repositories", body)
	}
	if string(answer["project"]) != `"`+project+`"` || !reflect.DeepEqual(got, want) || len(answer) != 2 {
		t.Fatalf("the answer %s, want exactly project %s and repositories %q", body, project, want)
	}
}

// requireRefused fails unless the answer is status with code, naming no repository.
func requireRefused(t *testing.T, status int, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	var refusal struct{ Code, Error string }
	if err := json.Unmarshal(body, &refusal); err != nil {
		t.Fatalf("status %d, body %s: no refusal object: %v", status, body, err)
	}
	if status != wantStatus || refusal.Code != wantCode {
		t.Fatalf("status %d code %q (body %s), want %d %s", status, refusal.Code, body, wantStatus, wantCode)
	}
	if strings.Contains(string(body), "acme/") || strings.Contains(string(body), `"repositories"`) {
		t.Fatalf("the refusal %s names a repository", body)
	}
}

// TestTheBrokerRelaysAFreshRepositoryAnswer: the edge listener whose entry lists PRIV is answered
// PRIV's list as Dispatch answers it, read from Dispatch on every call: a list Dispatch changed
// between two calls is the second call's answer, one call each, and a project none of whose
// issues resolves to a repository is [].
func TestTheBrokerRelaysAFreshRepositoryAnswer(t *testing.T) {
	t.Parallel()
	dispatch := repositoriesDispatch(t)
	ts := newRepositoriesServer(t, dispatch)
	status, body := ts.repositories(t, edgeAccount, "PRIV")
	requireRepositories(t, status, body, "PRIV", []string{"acme/pub", "acme/two"})
	dispatch.SetRepositories("PRIV", []string{"acme/pub"})
	status, body = ts.repositories(t, edgeAccount, "PRIV")
	requireRepositories(t, status, body, "PRIV", []string{"acme/pub"})
	dispatch.SetRepositories("PRIV", nil)
	status, body = ts.repositories(t, edgeAccount, "PRIV")
	requireRepositories(t, status, body, "PRIV", []string{})
	if calls := dispatch.Calls(); calls != 3 {
		t.Fatalf("three relays asked Dispatch %d times, want 3: no answer is kept", calls)
	}
}

// TestTheRepositoryAnswerIsOnlyForTheEdgeOfThatProject: a project is answered only to an edge
// listener whose entry lists it. The edge listener of OTHER asking for PRIV, the Envoy listener
// (whose own grant reaches every project), Dispatch's caller, an account no list names and a call
// with no token are refused, and none of them reaches Dispatch; the edge listener of OTHER is
// answered OTHER's list, so the refusal is the project's and not the caller's.
func TestTheRepositoryAnswerIsOnlyForTheEdgeOfThatProject(t *testing.T) {
	t.Parallel()
	dispatch := repositoriesDispatch(t)
	ts := newRepositoriesServer(t, dispatch)
	for _, row := range []struct {
		name, account, project string
		status                 int
		code                   string
	}{
		{"the edge listener of OTHER asking for PRIV", otherEdgeAccount, "PRIV", http.StatusForbidden, "PROJECT_NOT_LISTED"},
		{"the edge listener of PRIV asking for a project it does not list", edgeAccount, "NOPE", http.StatusForbidden, "PROJECT_NOT_LISTED"},
		{"the Envoy listener", listenerAccount, "PRIV", http.StatusForbidden, "NOT_AN_EDGE_LISTENER"},
		{"Dispatch's caller", dispatchAccount, "PRIV", http.StatusForbidden, "NOT_AN_EDGE_LISTENER"},
		{"an account no list names", unlistedAccount, "PRIV", http.StatusForbidden, "NOT_AN_EDGE_LISTENER"},
		{"an edge listener naming no project", edgeAccount, "", http.StatusBadRequest, "PROJECT_REQUIRED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, body := ts.repositories(t, row.account, row.project)
			requireRefused(t, status, body, row.status, row.code)
		})
	}
	t.Run("no token", func(t *testing.T) {
		status, body, err := askRepositories(ts.URL, "", "PRIV")
		if err != nil {
			t.Fatal(err)
		}
		requireRefused(t, status, body, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
	})
	t.Run("two projects", func(t *testing.T) {
		status, body, err := askRepositoriesQuery(ts.URL, ts.accountToken(t, edgeAccount, "", time.Hour), "project=PRIV&project=OTHER")
		if err != nil {
			t.Fatal(err)
		}
		requireRefused(t, status, body, http.StatusBadRequest, "PROJECT_REQUIRED")
	})
	if calls := dispatch.Calls(); calls != 0 {
		t.Fatalf("the refused calls asked Dispatch %d times, want none", calls)
	}
	status, body := ts.repositories(t, otherEdgeAccount, "OTHER")
	requireRepositories(t, status, body, "OTHER", []string{"acme/other"})
	status, body = ts.repositories(t, edgeAccount, "PRIV")
	requireRepositories(t, status, body, "PRIV", []string{"acme/pub", "acme/two"})
}

// TestAnUnreadableDispatchAnswerIsUnknown: when the broker cannot get a whole answer from
// Dispatch it answers 503 REPOSITORIES_UNKNOWN and never a list, an old one or an empty one:
// Dispatch's 503, a Dispatch that stalls past projectrepos.Timeout (the broker gives it 2 s,
// driven on a fake clock), a body it cannot read, a project Dispatch does not hold, a Dispatch
// refusing the broker's own token and a broker that reads no Dispatch at all.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds each answer to a wall-clock caller budget (`holdCallersTimeout`, `projectrepos.Timeout + time.Second`), which the load of the package's parallel tests could push past.
func TestAnUnreadableDispatchAnswerIsUnknown(t *testing.T) {
	type repoAnswer struct {
		status int
		body   []byte
		err    error
		done   time.Time
	}
	for _, row := range []struct {
		name  string
		setup func(*projectaccesstest.Server)
		stall bool
		none  bool
	}{
		{name: "Dispatch's 503", setup: func(d *projectaccesstest.Server) { d.SetDown(true) }},
		{name: "a 3 s stall", stall: true, setup: func(d *projectaccesstest.Server) { d.SetStall(time.Hour) }},
		{name: "an unreadable body", setup: func(d *projectaccesstest.Server) {
			d.SetAnswer(http.StatusOK, `{"project":"PRIV","repositories":["acme/pub"`)
		}},
		{name: "a project Dispatch does not hold", setup: func(d *projectaccesstest.Server) {
			d.SetAnswer(http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND","error":"no such project"}`)
		}},
		{name: "Dispatch refusing the broker's token", setup: func(d *projectaccesstest.Server) {
			d.SetAnswer(http.StatusForbidden, `{"code":"FORBIDDEN","error":"not an access account"}`)
		}},
		{name: "a broker that reads no Dispatch", none: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dispatch := repositoriesDispatch(t)
			reader := dispatch
			if row.none {
				reader = nil
			}
			var (
				clk *armedClock
				ts  *testServer
			)
			if row.stall {
				clk = newArmedClock(time.Now())
				ts = newRepositoriesServerOn(t, reader, clk)
			} else {
				ts = newRepositoriesServer(t, reader)
			}
			status, body := ts.repositories(t, edgeAccount, "PRIV")
			if !row.none {
				requireRepositories(t, status, body, "PRIV", []string{"acme/pub", "acme/two"})
				row.setup(dispatch)
			}
			if clk != nil {
				if armed := clk.Armed(); len(armed) != 0 {
					t.Fatalf("after the first read, %d timer(s) stayed armed on the clock (%v), want 0", len(armed), armed)
				}
			}
			callsBefore := dispatch.Calls()

			start := time.Now()
			deadline := start.Add(projectrepos.Timeout + time.Second)
			bearer := ts.accountToken(t, edgeAccount, "", time.Hour)
			reqCtx, giveUp := context.WithCancel(testwait.Context(t))
			defer giveUp()
			budget := newCallersTimeout(t, row.name, start, deadline, giveUp)

			var fakeStart time.Time
			if row.stall {
				clk.resetArm()
				fakeStart = clk.Now()
			} else {
				budget.armWallOnly()
			}

			answered := make(chan repoAnswer, 1)
			go func() {
				st, b, err := askRepositoriesOn(reqCtx, ts.URL, bearer, "PRIV")
				done := time.Now()
				answered <- repoAnswer{status: st, body: b, err: err, done: done}
			}()

			if row.stall {
				var early *repoAnswer
				testwait.Until(t, row.name+" to reach Dispatch or answer", func() (struct{}, bool) {
					select {
					case res := <-answered:
						early = &res
						return struct{}{}, true
					default:
					}
					return struct{}{}, dispatch.Calls() > callsBefore
				})
				if early != nil {
					t.Fatalf("%s answered before reaching Dispatch: status=%d body=%s err=%v", row.name, early.status, early.body, early.err)
				}

				wantDeadline := fakeStart.Add(projectrepos.Timeout)
				armed := clk.Armed()
				if len(armed) != 1 || !armed[0].Equal(wantDeadline) {
					t.Fatalf("%s armed %v on the reader clock while stalled at Dispatch, want one timer at %s (timeout=%s from %s)",
						row.name, armed, wantDeadline.Format(time.RFC3339Nano), projectrepos.Timeout, fakeStart.Format(time.RFC3339Nano))
				}
				select {
				case res := <-answered:
					t.Fatalf("%s answered before projectrepos.Timeout passed: status=%d body=%s err=%v", row.name, res.status, res.body, res.err)
				default:
				}

				armAt, armOK := clk.armWall()
				if !armOK {
					t.Fatalf("%s armedClock recorded no WithTimeout wall instant", row.name)
				}
				budget.passBound(clk.Fake, projectrepos.Timeout, armAt)
			}

			res := testwait.Receive(t, row.name+" to answer", answered)
			if res.err != nil {
				t.Fatalf("%s: %v", row.name, res.err)
			}
			requireRefused(t, res.status, res.body, http.StatusServiceUnavailable, "REPOSITORIES_UNKNOWN")
			budget.ended(res.done)
			wantCalls := callsBefore + 1
			if row.none {
				wantCalls = callsBefore
			}
			if got := dispatch.Calls(); got != wantCalls {
				t.Fatalf("%s made %d call(s) to Dispatch after %d, want %d", row.name, got, callsBefore, wantCalls)
			}
			if clk != nil {
				if armed := clk.Armed(); len(armed) != 0 {
					t.Fatalf("%s left %d timer(s) armed on the reader clock after answering (%v), want 0", row.name, len(armed), armed)
				}
			}
		})
	}
}

type repoRoundTripper func(*http.Request) (*http.Response, error)

func (f repoRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// TestTheRepositoryReaderBoundsItsReadOnTheDefaultClock: projectrepos.New (the constructor
// cmd/cipherd uses) arms projectrepos.Timeout on the real clock through http.DefaultClient, so
// every outbound read to Dispatch carries a context deadline within projectrepos.Timeout.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it replaces http.DefaultTransport, which the reader's default client reads.
func TestTheRepositoryReaderBoundsItsReadOnTheDefaultClock(t *testing.T) {
	dispatch := repositoriesDispatch(t)
	parsed, err := url.Parse(dispatch.URL)
	if err != nil {
		t.Fatalf("parse dispatch URL %q: %v", dispatch.URL, err)
	}
	dispatchHost := parsed.Host

	var (
		mu          sync.Mutex
		calls       int
		hasDeadline bool
		left        time.Duration
	)
	base := http.DefaultTransport
	http.DefaultTransport = repoRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == dispatchHost {
			mu.Lock()
			calls++
			var deadline time.Time
			deadline, hasDeadline = req.Context().Deadline()
			if hasDeadline {
				left = time.Until(deadline)
			}
			mu.Unlock()
		}
		return base.RoundTrip(req)
	})
	t.Cleanup(func() {
		http.DefaultTransport = base
	})

	ts := newRepositoriesServer(t, dispatch)
	status, body := ts.repositories(t, edgeAccount, "PRIV")
	requireRepositories(t, status, body, "PRIV", []string{"acme/pub", "acme/two"})

	mu.Lock()
	gotCalls, gotHasDeadline, gotLeft := calls, hasDeadline, left
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("saw %d outbound request(s) to Dispatch (%s), want 1", gotCalls, dispatchHost)
	}
	if !gotHasDeadline {
		t.Fatalf("outbound request to Dispatch carried no context deadline, want one within %s", projectrepos.Timeout)
	}
	if gotLeft <= 0 || gotLeft > projectrepos.Timeout {
		t.Fatalf("outbound request to Dispatch had deadline in %s, want (0, %s]", gotLeft, projectrepos.Timeout)
	}
}

// heldReader is Dispatch's repository answer as the route reads it (api.ProjectRepositoriesReader),
// holding every call about held until let is called, and answering every other project at once.
// Each call that reaches it is sent on reached before it waits, so a test decides by what reached
// Dispatch and never by a clock.
type heldReader struct {
	held    string
	reached chan string
	release chan struct{}
	once    sync.Once
}

func newHeldReader(held string) *heldReader {
	return &heldReader{held: held, reached: make(chan string, 64), release: make(chan struct{})}
}

// let answers every held call and every later one; it may be called more than once.
func (h *heldReader) let() { h.once.Do(func() { close(h.release) }) }

func (h *heldReader) Repositories(ctx context.Context, project string) ([]string, error) {
	h.reached <- project
	if project == h.held {
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []string{"acme/" + strings.ToLower(project)}, nil
}

// TestTheSeventeenthRepositoryCallInFlightIsBusy: an edge listener has at most 16 calls in flight
// to Dispatch; its 17th is 503 REPOSITORIES_BUSY at once and never reaches Dispatch, while another
// edge listener is answered; once the 16 are answered, the next call is answered too.
func TestTheSeventeenthRepositoryCallInFlightIsBusy(t *testing.T) {
	t.Parallel()
	edges := edgeListeners(t, edgeServices)
	dispatch := newHeldReader("PRIV")
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.EdgeListeners = edges
		d.ProjectRepositories = dispatch
	})
	t.Cleanup(dispatch.let)
	bearer := ts.accountToken(t, edgeAccount, "", time.Hour)
	type result struct {
		status int
		body   []byte
		err    error
	}
	ctx := testwait.Context(t)
	ask := func(results chan<- result) {
		status, body, err := askRepositoriesOn(ctx, ts.URL, bearer, "PRIV")
		results <- result{status, body, err}
	}
	held := make(chan result, 16)
	for range 16 {
		go ask(held)
	}
	for range 16 {
		if project := testwait.Receive(t, "a held repository call to reach Dispatch", dispatch.reached); project != "PRIV" {
			t.Fatalf("Dispatch was asked about %s, want PRIV", project)
		}
	}
	seventeenth := make(chan result, 1)
	go ask(seventeenth)
	select {
	case project := <-dispatch.reached:
		t.Fatalf("the 17th call reached Dispatch (about %s), want it refused before", project)
	case answer := <-seventeenth:
		if answer.err != nil {
			t.Fatal(answer.err)
		}
		requireRefused(t, answer.status, answer.body, http.StatusServiceUnavailable, "REPOSITORIES_BUSY")
	case <-ctx.Done():
		t.Fatalf("the 17th call did not answer while the first 16 were held: %v", ctx.Err())
	}
	status, body, err := askRepositoriesOn(ctx, ts.URL, ts.accountToken(t, otherEdgeAccount, "", time.Hour), "OTHER")
	if err != nil {
		t.Fatal(err)
	}
	requireRepositories(t, status, body, "OTHER", []string{"acme/other"})
	if project := testwait.Receive(t, "the other listener's call to reach Dispatch", dispatch.reached); project != "OTHER" {
		t.Fatalf("Dispatch was asked about %s, want OTHER", project)
	}
	dispatch.let()
	for range 16 {
		answer := testwait.Receive(t, "a held repository call to finish", held)
		if answer.err != nil {
			t.Fatal(answer.err)
		}
		requireRepositories(t, answer.status, answer.body, "PRIV", []string{"acme/priv"})
	}
	status, body, err = askRepositoriesOn(ctx, ts.URL, bearer, "PRIV")
	if err != nil {
		t.Fatal(err)
	}
	requireRepositories(t, status, body, "PRIV", []string{"acme/priv"})
}

// TestAGoogleEdgeListenerIsAnsweredItsProjectsRepositories: an edge listener on a machine holding a
// Google identity token is looked up by the account its email claim names, as a listed caller of
// that kind is, and held to its entry's projects the same way.
func TestAGoogleEdgeListenerIsAnsweredItsProjectsRepositories(t *testing.T) {
	t.Parallel()
	ts, _, token := googleEdgeServer(t, "edge-listener/edge-g/PRIV=google:"+edgeGoogleAccount)
	for _, row := range []struct {
		account, project string
		status           int
		code             string
	}{
		{edgeGoogleAccount, "PRIV", http.StatusOK, ""},
		{edgeGoogleAccount, "OTHER", http.StatusForbidden, "PROJECT_NOT_LISTED"},
		{strangerGoogleAccount, "PRIV", http.StatusForbidden, "NOT_AN_EDGE_LISTENER"},
	} {
		t.Run(fmt.Sprintf("%s asking for %s", row.account, row.project), func(t *testing.T) {
			status, body, err := askRepositories(ts.URL, token(row.account), row.project)
			if err != nil {
				t.Fatal(err)
			}
			if row.status == http.StatusOK {
				requireRepositories(t, status, body, row.project, []string{"acme/pub", "acme/two"})
				return
			}
			requireRefused(t, status, body, row.status, row.code)
		})
	}
}

// TestAnEdgeListenerIsTakenOnlyFromTheIssuersItsEntryNames: on a broker that trusts two named
// clusters, an edge listener whose entry names both issuers is answered for its token of the
// second cluster as for its token of the first; the same edge listener under an entry naming the
// first issuer alone, as an entry naming none is read at load, is refused its token of the second
// 403 NOT_AN_EDGE_LISTENER, as an account no edge-listener entry names is, the refusal saying its
// entry does not name that issuer. No refusal reaches Dispatch.
// If this test fails because it is brittle, delete it.
func TestAnEdgeListenerIsTakenOnlyFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	const unnamedIssuer = "this account's edge-listener entry of BROKER_NATS_SERVICES does not name the issuer that signed its token"
	for _, c := range []struct {
		name     string
		entry    string
		takesTwo bool
	}{
		{"an entry naming both issuers", "edge-listener/edge-a/PRIV=" + edgeAccount + "=first,second", true},
		{"an entry naming none, so the first issuer alone", "edge-listener/edge-a/PRIV=" + edgeAccount, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			second := oidctest.New(t)
			secondKey := second.PublishKey(t, "second-key")
			dispatch := repositoriesDispatch(t)
			ts := newTestServerWith(t, func(d *api.Deps) {
				withNamedIssuers(t, second, []string{"first", "second"})(d)
				d.EdgeListeners = namedEdgeListeners(t, c.entry, d.Enroll.Issuers)
				d.ProjectRepositories = projectrepos.New(dispatch.URL, dispatch.Account, nil)
			})
			ask := func(t *testing.T, bearer string) (int, []byte) {
				t.Helper()
				status, body, err := askRepositories(ts.URL, bearer, "PRIV")
				if err != nil {
					t.Fatal(err)
				}
				return status, body
			}
			t.Run("its token of the first issuer", func(t *testing.T) {
				status, body := ask(t, ts.accountToken(t, edgeAccount, "", time.Hour))
				requireRepositories(t, status, body, "PRIV", []string{"acme/pub", "acme/two"})
			})
			t.Run("its token of the second issuer", func(t *testing.T) {
				calls := dispatch.Calls()
				status, body := ask(t, issuedToken(t, second, secondKey, edgeAccount, ""))
				if c.takesTwo {
					requireRepositories(t, status, body, "PRIV", []string{"acme/pub", "acme/two"})
					return
				}
				requireRefused(t, status, body, http.StatusForbidden, "NOT_AN_EDGE_LISTENER")
				if refusal := decode[wireError](t, body); refusal.Error != unnamedIssuer {
					t.Fatalf("the refusal says %q, want %q", refusal.Error, unnamedIssuer)
				}
				if dispatch.Calls() != calls {
					t.Fatal("the refused edge listener's call reached Dispatch")
				}
			})
			t.Run("an account no edge-listener entry names, with a token of the second issuer", func(t *testing.T) {
				status, body := ask(t, issuedToken(t, second, secondKey, otherEdgeAccount, ""))
				requireRefused(t, status, body, http.StatusForbidden, "NOT_AN_EDGE_LISTENER")
			})
		})
	}
}

// edgeGoogleAccount is the Google service account the Google edge listener's entry names.
const edgeGoogleAccount = "example-edge@example-project.iam.gserviceaccount.com"

// googleEdgeServer is a broker whose edge listeners are those of services, a BROKER_NATS_SERVICES
// value, which takes Google identity tokens for machineAudience from a stand-in Google issuer and
// reads Dispatch's answers from repositoriesDispatch's stand-in; googleToken mints that issuer's
// live identity token, with a verified email, for an account.
func googleEdgeServer(t *testing.T, services string) (ts *testServer, dispatch *projectaccesstest.Server, googleToken func(account string) string) {
	t.Helper()
	google := oidctest.New(t)
	key := google.PublishKey(t, "google-key")
	ts, dispatch = googleEdgeServerOf(t, google, services)
	return ts, dispatch, func(account string) string { return googleIdentityToken(t, google, key, account) }
}

// googleEdgeServerOf is googleEdgeServer taking google's tokens, for a test that publishes, fails
// or signs with google's keys itself.
func googleEdgeServerOf(t *testing.T, google *oidctest.Issuer, services string) (*testServer, *projectaccesstest.Server) {
	t.Helper()
	keys, err := oidc.NewKeys(context.Background(), google.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	edges := edgeListeners(t, services)
	dispatch := repositoriesDispatch(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Callers = append(d.Callers, googleCaller(t, google.URL(), keys, machineAudience))
		d.EdgeListeners = edges
		d.ProjectRepositories = projectrepos.New(dispatch.URL, dispatch.Account, nil)
	})
	return ts, dispatch
}

// googleIdentityToken is google's live identity token for account at machineAudience, with a
// verified email, signed by key.
func googleIdentityToken(t *testing.T, google *oidctest.Issuer, key *oidctest.Key, account string) string {
	t.Helper()
	now := time.Now()
	claims := google.Claims(account, machineAudience)
	claims["email"], claims["email_verified"] = account, true
	claims["iat"], claims["nbf"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(-5*time.Second).Unix(), now.Add(time.Hour).Unix()
	return google.Mint(t, key, claims)
}
