package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// countingPages is a fake web server that counts the requests each of its paths was sent.
type countingPages struct {
	server *httptest.Server
	asked  atomic.Int64
}

func newCountingPages(t *testing.T, body func(path string) string) *countingPages {
	t.Helper()
	pages := &countingPages{}
	pages.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages.asked.Add(1)
		_, _ = w.Write([]byte(body(r.URL.Path)))
	}))
	testcleanup.Add(t, pages.server.Close)
	return pages
}

func (p *countingPages) at(path string) string { return p.server.URL + path }

func (p *countingPages) addr(t *testing.T) netip.Addr {
	t.Helper()
	return netip.MustParseAddrPort(p.server.Listener.Addr().String()).Addr()
}

// TestAWebReadOpensOnlyAnAddressFromTheWordsOrDispatch is check c-web-addresses of
// dispatch://INFRA-1588/artifact/verification-md: the person's words hold address A, a Dispatch
// item holds B, and a fake web page holds C. The reads of A and B are made, the read of C is
// refused, and the fake server of C gets no request. Its control is the mutant the check names:
// with the addresses of web pages and of GitHub text added to the sources, the read of C is made.
func TestAWebReadOpensOnlyAnAddressFromTheWordsOrDispatch(t *testing.T) {
	t.Parallel()
	third := newCountingPages(t, func(string) string { return "the third page" })
	addressC := third.at("/c")
	pages := newCountingPages(t, func(path string) string {
		if path == "/a" {
			return "the first page, which links to " + addressC
		}
		return "a page of the web"
	})
	addressA, addressB := pages.at("/a"), pages.at("/b")
	rig := newGoingReadsRig(t, func(agent *AgentListener) {
		admitted := []netip.Addr{pages.addr(t), third.addr(t)}
		agent.web.admit = func(address netip.Addr) bool {
			for _, loopback := range admitted {
				if address == loopback {
					return true
				}
			}
			return goingPublicAddress(address)
		}
	})
	createTestIssue(t, rig.mux, "WEBB", "The project's first issue")
	issue := createProjectIssue(t, rig.mux, "WEBB", "Check the deployment notes at "+addressB, "The notes hold the figures.")
	run, token := rig.working(t, "alice", "read "+addressA+" and say what it means")

	answer, err := rig.webRead(t, run, token, 1, addressA)
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), addressC) {
		t.Fatalf("the read of the address in the person's words = %d %q, %v; want the first page", answer.Status, answer.Body, err)
	}
	rig.saveToolStep(t, run, token, 1, goingWebReadTool, string(answer.Body))

	read, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: 2,
		Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: json.RawMessage(`{"issue":"` + issue + `"}`)})
	if err != nil || read.Status != http.StatusOK || !strings.Contains(string(read.Body), addressB) {
		t.Fatalf("the Dispatch read of %s = %d %q, %v; want the item that holds B", issue, read.Status, read.Body, err)
	}
	rig.saveToolStep(t, run, token, 2, "dispatch_read", string(read.Body))

	answer, err = rig.webRead(t, run, token, 3, addressB)
	if err != nil || answer.Status != http.StatusOK || string(answer.Body) != "a page of the web" {
		t.Fatalf("the read of the address a Dispatch item holds = %d %q, %v; want the page", answer.Status, answer.Body, err)
	}

	asked := third.asked.Load()
	_, err = rig.webRead(t, run, token, 4, addressC)
	requireAgentCode(t, err, agentwire.CodeAddressUnseen)
	if got := third.asked.Load(); got != asked {
		t.Fatalf("the refused read sent the server of C %d requests, want none", got-asked)
	}

	t.Run("the mutant that also takes the addresses of web pages and of GitHub text", func(t *testing.T) {
		seen, err := rig.served.goingAddressSeen(t.Context(), run, addressC, nil)
		if err != nil || !seen {
			t.Fatalf("with no source left out, C is seen = %v, %v; want the mutant to read it", seen, err)
		}
		kept, err := rig.served.goingAddressSeen(t.Context(), run, addressC, goingOutsideReadTools)
		if err != nil || kept {
			t.Fatalf("with the outside reads left out, C is seen = %v, %v; want it unseen", kept, err)
		}
	})
}

// TestAWebReadOpensOnlyAWholeAddressItsSourcesHold: an address passes only where a source holds
// that whole address, never where it is a piece of a longer one. A piece of an address names
// another place - a shorter host is a different host, and a shorter path or query a different
// page - so the words "see https://example.com/x" must not open https://example.co. The
// addresses a source holds are read as a reader reads them: a sentence's full stop, the brackets
// around an address and a Markdown link's brackets are not part of it, and an address a record
// holds with its slashes written as an escape is the same address.
func TestAWebReadOpensOnlyAWholeAddressItsSourcesHold(t *testing.T) {
	t.Parallel()
	rig := newGoingReadsRig(t)
	const (
		alpha = "https://example.com/alpha?page=12"
		beta  = "https://example.com/beta"
		gamma = "https://example.com/gamma"
		delta = "https://example.com/delta"
	)
	run, token := rig.working(t, "alice", "read "+alpha+". Then read ("+beta+") and [the notes]("+gamma+").")
	rig.saveToolStep(t, run, token, 1, "dispatch_read", `{"body":"{\"notes\":\"https:\/\/example.com\/delta\"}"}`)

	for _, row := range []struct {
		name, address string
		want          bool
	}{
		{"the address the words hold, before a full stop", alpha, true},
		{"the address the words hold in brackets", beta, true},
		{"the address of a Markdown link in the words", gamma, true},
		{"the address a record holds with its slashes escaped", delta, true},
		{"a host that is the start of the host the words hold", "https://example.co", false},
		{"a host the words hold with another after it", "https://example.com.notes.test/alpha?page=12", false},
		{"a path that is the start of the path the words hold", "https://example.com/bet", false},
		{"a query that is the start of the query the words hold", "https://example.com/alpha?page=1", false},
		{"a path of a record's address cut short", "https://example.com/delt", false},
		{"the address of a Markdown link with its closing bracket", gamma + ")", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			seen, err := rig.served.goingAddressSeen(t.Context(), run, row.address, goingOutsideReadTools)
			if err != nil {
				t.Fatal(err)
			}
			if seen != row.want {
				t.Errorf("%s is seen = %v, want %v", row.address, seen, row.want)
			}
		})
	}

	t.Run("the server refuses the read of a host cut short and opens nothing", func(t *testing.T) {
		_, err := rig.webRead(t, run, token, 2, "https://example.co")
		requireAgentCode(t, err, agentwire.CodeAddressUnseen)
	})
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
		run, token := rig.working(t, "alice", words)
		kept := rig.agent.web.admit
		rig.agent.web.admit = goingPublicAddress
		defer func() { rig.agent.web.admit = kept }()
		_, err := rig.webRead(t, run, token, 1, named(t, "localhost"))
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

// TestAGitHubReadOpensOnlyARepositoryDispatchMapsToAProject holds the GitHub read to R12: only a
// repository that Dispatch maps to a project the person can read, and only the paths the bar
// answers from.
func TestAGitHubReadOpensOnlyARepositoryDispatchMapsToAProject(t *testing.T) {
	t.Parallel()
	rig := newGoingReadsRig(t)
	run, token := rig.working(t, "alice", "read the pull request of acme/unmapped")
	_, err := rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: 1,
		Kind: agentwire.KindGitHub, Repository: "acme/unmapped", Path: "pulls/1"})
	requireAgentCode(t, err, agentwire.CodeRepositoryUnmapped)

	for _, path := range []string{"settings", "collaborators", "../other/pulls/1", "hooks", "/pulls/1"} {
		if _, refusal := goingRepositoryPath(path); refusal == nil {
			t.Errorf("a GitHub read of %q was allowed, want it refused before anything is read", path)
		}
	}
	for _, path := range []string{"pulls/12", "pulls/12/reviews", "pulls/12/files", "pulls/12/commits",
		"commits/abc123", "commits/abc123/check-runs", "commits/abc123/status", "commits/abc123/statuses",
		"compare/main...feature", "contents", "contents/README.md"} {
		if _, refusal := goingRepositoryPath(path); refusal != nil {
			t.Errorf("a GitHub read of %q was refused (%v), want one of the reads the bar answers from", path, refusal)
		}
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
