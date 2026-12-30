package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// goingReadsRig is a server with its agent listener, for the two reads outside Dispatch the
// server makes for a run: a GitHub read and a web read.
type goingReadsRig struct {
	mux    http.Handler
	db     *store.Store
	served *server
	agent  *AgentListener
	client agentwire.Client
}

func newGoingReadsRig(t *testing.T, settle ...func(*AgentListener)) goingReadsRig {
	t.Helper()
	return newGoingReadsRigOn(t, testServerOptions{}, settle...)
}

func newGoingReadsRigOn(t *testing.T, options testServerOptions, settle ...func(*AgentListener)) goingReadsRig {
	t.Helper()
	mux, db, _, served := newRegisteredTestServer(t, options)
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	for _, set := range settle {
		set(listener)
	}
	return goingReadsRig{mux: mux, db: db, served: served, agent: listener,
		client: agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}}
}

// working creates a run of login with words and claims it, so its caller holds the lease a call
// needs. The run is stopped when the test that claimed it ends, so a later claim of the same rig
// reaches the run it made and not this one, and the person's three working runs stay free.
func (r goingReadsRig) working(t *testing.T, login, words string) (string, string) {
	t.Helper()
	created := dispatchRequest(t, r.mux, http.MethodPost, commandBarRuns, map[string]string{"words": words}, login)
	if created.Code != http.StatusCreated {
		t.Fatalf("create a run of %q: %d %s", words, created.Code, created.Body)
	}
	run := decodeBody[struct{ ID string }](t, created).ID
	claim, err := r.client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "bar-reads"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim the run of %q = %+v, %v", words, claim.Run, err)
	}
	t.Cleanup(func() {
		stopped := dispatchRequest(t, r.mux, http.MethodPut, commandBarRuns+"/"+run+"/state",
			map[string]string{"state": "stopped"}, login)
		if stopped.Code != http.StatusOK {
			t.Errorf("stop the run of %q: %d %s", words, stopped.Code, stopped.Body)
		}
	})
	return run, claim.Run.LeaseToken
}

// saveToolStep saves the result of one tool call of run as the worker saves it, so the server
// reads it as evidence of what the run was told.
func (r goingReadsRig) saveToolStep(t *testing.T, run, token string, step int, tool, result string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"call": map[string]string{"tool": tool}, "result": result})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.Step(t.Context(), agentwire.StepRequest{Run: run, LeaseToken: token, Step: step,
		Kind: agentwire.StepTool, Body: body, Note: "read " + tool}); err != nil {
		t.Fatalf("save the step of %s: %v", tool, err)
	}
}

func (r goingReadsRig) webRead(t *testing.T, run, token string, call int, address string) (agentwire.CallAnswer, error) {
	t.Helper()
	return r.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: call,
		Kind: agentwire.KindWeb, URL: address})
}

// TestAWebReadStaysPublicWithinOneMegabyteAndTenSeconds holds a web read to R12's bounds: a
// public address only, judged on the address each connection reaches, after the name's DNS answer
// and on every redirect; at most 1 MB; and at most 10 s.
func TestAWebReadStaysPublicWithinOneMegabyteAndTenSeconds(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/large":
			chunk := []byte(strings.Repeat("m", 64<<10))
			for range 48 {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		case "/slow":
			_, _ = w.Write([]byte(strings.Repeat("s", 1024)))
			w.(http.Flusher).Flush()
			select {
			case <-time.After(15 * time.Second):
			case <-r.Context().Done():
			}
		case "/silent":
			select {
			case <-time.After(15 * time.Second):
			case <-r.Context().Done():
			}
		case "/away":
			http.Redirect(w, r, "http://10.0.0.1/", http.StatusFound)
		default:
			_, _ = w.Write([]byte("a page of the web"))
		}
	}))
	testcleanup.Add(t, web.Close)
	loopback := netip.MustParseAddrPort(web.Listener.Addr().String()).Addr()
	rig := newGoingReadsRig(t, func(agent *AgentListener) {
		agent.web.admit = func(address netip.Addr) bool { return address == loopback || goingPublicAddress(address) }
	})
	named := func(t *testing.T, host string) string {
		t.Helper()
		parsed, err := url.Parse(web.URL)
		if err != nil {
			t.Fatal(err)
		}
		return "http://" + host + ":" + parsed.Port() + "/"
	}
	words := "read " + web.URL + "/large, " + web.URL + "/slow, " + web.URL + "/silent, " +
		web.URL + "/away and " + named(t, "localhost")

	t.Run("a page of 3 MB answers 1 MB marked cut", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		answer, err := rig.webRead(t, run, token, 1, web.URL+"/large")
		if err != nil || answer.Status != http.StatusOK || len(answer.Body) != agentwire.CallBodyLimit || !answer.Cut {
			t.Fatalf("a read of 3 MB answered %d with %d bytes, cut %v, %v; want 1 MB marked cut",
				answer.Status, len(answer.Body), answer.Cut, err)
		}
	})

	t.Run("a page that takes 15 s ends at 10 s", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		started := time.Now()
		answer, err := rig.webRead(t, run, token, 1, web.URL+"/slow")
		took := time.Since(started)
		if err != nil || answer.Status != http.StatusOK || len(answer.Body) != 1024 || !answer.Cut ||
			took < goingWebReadTime || took > goingWebReadTime+5*time.Second {
			t.Fatalf("a read of 15 s answered %d with %d bytes, cut %v, after %s, %v; want what it read by 10 s, marked cut",
				answer.Status, len(answer.Body), answer.Cut, took, err)
		}
	})

	t.Run("an address that sends nothing is refused at 10 s", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		started := time.Now()
		_, err := rig.webRead(t, run, token, 1, web.URL+"/silent")
		requireAgentCode(t, err, agentwire.CodeWebFailed)
		if took := time.Since(started); took < goingWebReadTime || took > goingWebReadTime+5*time.Second {
			t.Fatalf("the read of an address that sends nothing was refused after %s, want at 10 s", took)
		}
	})

	t.Run("a redirect to a private address is refused", func(t *testing.T) {
		run, token := rig.working(t, "alice", words)
		_, err := rig.webRead(t, run, token, 1, web.URL+"/away")
		requireAgentCode(t, err, agentwire.CodeAddressRefused)
	})

	t.Run("a name that resolves to loopback is refused by the production check", func(t *testing.T) {
		reader := goingWebReader{admit: goingPublicAddress, limit: goingWebReadTime}
		_, err := reader.read(t.Context(), named(t, "localhost"))
		requireAgentCode(t, err, agentwire.CodeAddressRefused)
	})

	t.Run("the public-address check", func(t *testing.T) {
		for address, public := range map[string]bool{
			"127.0.0.1":              false,
			"::1":                    false,
			"10.0.0.1":               false,
			"172.16.0.1":             false,
			"192.168.1.1":            false,
			"169.254.169.254":        false,
			"fe80::1":                false,
			"fd00:ec2::254":          false,
			"100.64.0.1":             false,
			"0.0.0.0":                false,
			"::ffff:10.0.0.1":        false,
			"::ffff:169.254.169.254": false,
			"64:ff9b::a00:1":         false,
			"2002:0a00:0001::":       false,
			"224.0.0.1":              false,
			"8.8.8.8":                true,
			"2606:4700:4700::1111":   true,
		} {
			if got := goingPublicAddress(netip.MustParseAddr(address)); got != public {
				t.Errorf("goingPublicAddress(%s) = %v, want %v", address, got, public)
			}
		}
	})
}

// TestAGitHubReadIsOneGetUnderARepositoryDispatchMapsToAProject holds the one GitHub tool to
// R12: one GET under /repos/{owner}/{repo}, of a repository that is the default repository of a
// project the run's person can read, with the query the read carries beside its path. A path
// outside a repository, a path that leaves one and a path carrying its own query are refused
// before anything is read.
func TestAGitHubReadIsOneGetUnderARepositoryDispatchMapsToAProject(t *testing.T) {
	t.Parallel()
	var asked struct {
		sync.Mutex
		reads []string
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","issues":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		read := r.Method + " " + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			read += "?" + r.URL.RawQuery
		}
		asked.Lock()
		asked.reads = append(asked.reads, read)
		asked.Unlock()
		fmt.Fprintf(w, `{"read":%q}`, r.URL.EscapedPath())
	})
	rig := newGoingReadsRigOn(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.reads", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP}),
	})
	reads := func() []string {
		asked.Lock()
		defer asked.Unlock()
		return slices.Clone(asked.reads)
	}
	made := dispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "WIDGET", "name": "Widgets"}, "alice")
	if made.Code != http.StatusCreated {
		t.Fatalf("create the project of the mapped repository: %d %s", made.Code, made.Body)
	}
	seedExec(t, rig.db, "the project names the repository",
		`update projects set default_repo = $1 where key = 'WIDGET'`, refs.ExternalRepo("acme", "widgets"))
	made = dispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "SEALED", "name": "Sealed"}, "bob")
	if made.Code != http.StatusCreated {
		t.Fatalf("create the project bob alone can read: %d %s", made.Code, made.Body)
	}
	seedExec(t, rig.db, "bob's project alone names the sealed repository",
		`update projects set default_repo = $1, visibility = 'private' where key = 'SEALED'`,
		refs.ExternalRepo("acme", "sealed"))

	run, token := rig.working(t, "alice", "read the comments of acme/widgets issue 7")
	call := 0
	read := func(t *testing.T, path, query string) (agentwire.CallAnswer, error) {
		t.Helper()
		call++
		return rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: call,
			Kind: agentwire.KindGitHub, Path: path, Query: query})
	}

	answer, err := read(t, "/repos/acme/widgets/issues/7/comments", "per_page=2")
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("a read under the mapped repository = %+v, %v; want 200", answer, err)
	}
	if got := reads(); len(got) != 1 || got[0] != "GET /repos/acme/widgets/issues/7/comments?per_page=2" {
		t.Fatalf("the App was asked %v, want one GET of the path with its query", got)
	}

	_, err = read(t, "/repos/acme/unmapped/pulls/1", "")
	requireAgentCode(t, err, agentwire.CodeRepositoryUnmapped)
	_, err = read(t, "/repos/acme/sealed/pulls/1", "")
	requireAgentCode(t, err, agentwire.CodeRepositoryUnmapped)
	for path, code := range map[string]string{
		"/user":                                 agentwire.CodeCallRefused,
		"/orgs/acme/repos":                      agentwire.CodeCallRefused,
		"/repositories/1":                       agentwire.CodeCallRefused,
		"repos/acme/widgets/pulls/1":            agentwire.CodeCallRefused,
		"/repos/acme":                           agentwire.CodeCallRefused,
		"/repos/acme/widgets/../sealed/pulls/1": agentwire.CodeBadRequest,
		"/repos/acme/widgets/./pulls/1":         agentwire.CodeBadRequest,
		"https://api.github.com/repos/acme/widgets/pulls/1": agentwire.CodeBadRequest,
		"/repos/acme/widgets/pulls?state=open":              agentwire.CodeBadRequest,
	} {
		_, err := read(t, path, "")
		requireAgentCode(t, err, code)
	}
	_, err = read(t, "/repos/acme/widgets/pulls", "%zz")
	requireAgentCode(t, err, agentwire.CodeBadRequest)
	if got := reads(); len(got) != 1 {
		t.Errorf("the App was asked %v, want the one read of the mapped repository alone", got)
	}
}

// TestAnInProcessReadOfTheAgentIsJudgedAsTheRunsPerson: the reads the server makes for a run go
// through the route table as the person whose grant the run holds (R12), so a run of a person who
// may not read a record is refused it and a run of a person who may is answered, and the request
// line of each names that person. The control is the person's own request at the same route: the
// agent's read must answer what the person's own read answers, whichever way it goes, and the test
// fails where a fixture hides nothing.
func TestAnInProcessReadOfTheAgentIsJudgedAsTheRunsPerson(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	rig := newGoingReadsRigOn(t, testServerOptions{logger: logger})
	made := dispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "VAULT", "name": "VAULT"}, "bob")
	if made.Code != http.StatusCreated {
		t.Fatalf("create the project bob owns: %d %s", made.Code, made.Body)
	}
	made = dispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "VAULT", "title": "Vault audit"}, "bob")
	if made.Code != http.StatusCreated {
		t.Fatalf("create the issue of the project bob owns: %d %s", made.Code, made.Body)
	}
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, made).Key
	seedExec(t, rig.db, "the vault is private", `update projects set visibility = 'private' where key = 'VAULT'`)

	ownRead := func(t *testing.T, login string) int {
		t.Helper()
		return dispatchRequest(t, rig.mux, http.MethodGet, "/api/v2/issues/"+issue, nil, login).Code
	}
	hidden, shown := ownRead(t, "alice"), ownRead(t, "bob")
	if hidden == http.StatusOK {
		t.Fatalf("alice's own read of %s answered 200, so this fixture hides nothing and the test could not fail", issue)
	}
	if shown != http.StatusOK {
		t.Fatalf("bob's own read of %s answered %d, want 200", issue, shown)
	}

	inProcess, err := url.Parse(rig.served.deps.Origins.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	agentRead := func(t *testing.T, login string) int {
		t.Helper()
		run, token := rig.working(t, login, "what does "+issue+" say?")
		answer, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: 1,
			Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: json.RawMessage(`{"issue":"` + issue + `"}`)})
		if err != nil {
			t.Fatalf("the agent's read of %s for %s: %v", issue, login, err)
		}
		lines := accessLines(t, logged)
		for at := len(lines) - 1; at >= 0; at-- {
			line := lines[at]
			if accesslogtest.Field(line, "host") != inProcess.Host || accesslogtest.Field(line, "route") != "/api/v2/issues/{key}" {
				continue
			}
			if kind, caller := accesslogtest.Field(line, "caller_kind"), accesslogtest.Field(line, "caller"); kind != accesslog.KindUser || caller != login {
				t.Errorf("the request line of the agent's read in a run of %s names caller_kind=%s caller=%s, want %s and %s: %s",
					login, kind, caller, accesslog.KindUser, login, line)
			}
			return answer.Status
		}
		t.Fatalf("the agent's read of %s in a run of %s wrote no request line of its own", issue, login)
		return 0
	}
	if got := agentRead(t, "alice"); got != hidden {
		t.Errorf("the agent's read of %s in a run of alice answered %d, and alice's own read answers %d", issue, got, hidden)
	}
	if got := agentRead(t, "bob"); got != shown {
		t.Errorf("the agent's read of %s in a run of bob answered %d, and bob's own read answers %d", issue, got, shown)
	}
}
