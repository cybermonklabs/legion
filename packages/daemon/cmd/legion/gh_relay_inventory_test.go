package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func TestEveryGitHubRequestOfALegionGhCallTakesItsStatedRoute(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind, method, host, uri                                 string
		charged, revalidated, graphql, other, guardREST, guardGraphQL int
	}{
		{"01 caller REST GET", "caller", "GET", "api.github.com", "/repos/acme/widgets/commits/main", 1, 1, 0, 0, 0, 0},
		{"02 caller REST write", "caller", "POST", "api.github.com", "/repos/acme/widgets/issues", 2, 0, 0, 0, 0, 0},
		{"03 caller GraphQL", "caller", "POST", "api.github.com", "/graphql", 0, 0, 2, 0, 0, 0},
		{"04 redirect target host", "caller", "GET", "results-receiver.actions.githubusercontent.com", "/fixture/result", 0, 0, 0, 2, 0, 0},
		{"05 exact rate limit read", "rate", "GET", "api.github.com", "/rate_limit", 0, 0, 0, 0, 0, 0},
		{"06 guard REST under runGh", "guard", "GET", "api.github.com", "/repos/acme/widgets", 1, 0, 0, 0, 1, 0},
		{"07 guard GraphQL after REST limit", "guard-graphql", "GET", "api.github.com", "/repos/acme/widgets", 1, 0, 1, 0, 1, 1},
		{"08 guard curl after unanswered gh", "guard-curl", "GET", "api.github.com", "/repos/acme/widgets", 1, 0, 0, 0, 1, 0},
		{"09 public push parent curl", "public-parent", "GET", "api.github.com", "/repos/acme/widgets", 2, 0, 0, 0, 1, 0},
		{"10 credential fork curl", "credential", "GET", "api.github.com", "/repos/outside-author/sample-project", 1, 0, 0, 0, 0, 0},
		{"11 shared check read", "shared", "GET", "api.github.com", "/repos/acme/widgets", 1, 0, 0, 0, 0, 0},
		{"12 pre-push guard", "pre-push", "GET", "api.github.com", "/repos/acme/widgets", 1, 0, 0, 0, 1, 0},
		{"13 older guard invokes PATH gh", "old-guard", "GET", "api.github.com", "/repos/acme/widgets", 1, 0, 0, 0, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			proxy.relayReplies(row.host, row.method, row.uri, ghRelayOK())
			args := []string{"api", "repos/acme/widgets/commits/main"}
			ghRelaySetRequests(t, env)
			switch row.kind {
			case "caller":
				request := ghRelayRequest{Method: row.method, Host: row.host, URI: row.uri}
				ghRelaySetRequests(t, env, request, request)
				if row.method == "POST" && row.uri != "/graphql" {
					args = []string{"api", "--method", "POST", "repos/acme/widgets/issues", "-f", "title=fixture"}
				}
			case "rate":
				args = []string{"api", "rate_limit"}
			case "guard", "guard-graphql", "guard-curl":
				env[leakguard.RulesFileVar] = leakguardtest.WriteRules(t, t.TempDir())
				args = []string{"pr", "comment", "1", "-R", "acme/widgets", "--body", "fixture comment"}
				if row.kind == "guard-graphql" {
					proxy.relayReplies("api.github.com", "GET", row.uri, ghRelayReply{Status: 403, Headers: http.Header{
						"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {fmt.Sprint(time.Now().Add(time.Hour).Unix())}, "X-Ratelimit-Resource": {"core"},
					}, Body: `{"message":"API rate limit exceeded for installation ID 1."}`})
				}
				if row.kind == "guard-curl" {
					env["GH_STANDIN_RELAY_EOF_GUARD"] = "1"
					env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
				}
			case "shared":
				env[leakguard.VisibilityReadVar] = "acme/widgets"
				args = leakguard.VisibilityReadArgs("acme/widgets")
			case "old-guard":
				env[leakguard.VisibilityReadVar] = "acme/widgets"
				args = leakguard.VisibilityReadWithHeadersArgs("acme/widgets")
			case "credential":
				proxy.relayReplies("api.github.com", "GET", row.uri, ghRelayReply{Body: ghRelayForkBody})
				env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
			case "pre-push", "public-parent":
				env[leakguard.RulesFileVar] = leakguardtest.WriteRules(t, t.TempDir())
				if row.kind == "public-parent" {
					reply := ghRelayOK()
					reply.Body = `{"visibility":"public","full_name":"acme/widgets","fork":false}`
					proxy.relayReplies("api.github.com", "GET", row.uri, reply)
				}
				env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
			}
			var run ghShimRun
			switch row.kind {
			case "credential":
				_, wait := ghShim(t, t.TempDir(), "", env, forkRequest("outside-author/sample-project.git"), "auth", "git-credential", "get")
				run = wait()
			case "pre-push", "public-parent":
				dir, _, line := aPushFixture(t, "a fixture commit")
				env["PATH"] = gitWithNoAdvertisedTips(t) + ":" + ghWrapperDir(t) + ":" + os.Getenv("PATH")
				run = ghRelayPrePushRun(t, dir, env, line)
			default:
				run = ghRelayRun(t, env, args...)
			}
			if run.code != 0 {
				t.Fatalf("missing intended route behavior: exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
			}
			requests := proxy.relayTake()
			wantRequests := row.charged + row.revalidated + row.graphql + row.other
			if row.kind == "rate" {
				wantRequests = 1
			}
			if len(requests) != wantRequests {
				t.Errorf("upstream received %d requests, want %d: %+v", len(requests), wantRequests, requests)
			}
			for _, request := range requests {
				if request.auth != "token ghs_acme_write" && request.auth != "Bearer ghs_acme_write" {
					t.Errorf("request has the wrong fixture identity")
				}
			}
			if row.revalidated > 0 && len(requests) == 2 && requests[1].headers.Get("If-None-Match") != ghRelayETag {
				t.Errorf("missing intended cache behavior: repeated GET has If-None-Match=%q, want %q", requests[1].headers.Get("If-None-Match"), ghRelayETag)
			}
			if row.kind != "credential" && row.kind != "guard-curl" {
				ghRelayRequireSocket(t, env)
			}
			lines := run.lines(t)
			if len(lines) == 0 {
				t.Fatalf("missing intended counts behavior: no legion_gh_calls line: %q", run.log.String())
			}
			ghRelayWantTotals(t, lines, row.charged, row.revalidated)
			if row.guardREST > 0 && ghRelaySum(lines, "guard_rest") != row.guardREST {
				t.Errorf("guard_rest=%d, want %d", ghRelaySum(lines, "guard_rest"), row.guardREST)
			}
			if row.guardGraphQL > 0 && ghRelaySum(lines, "guard_graphql") != row.guardGraphQL {
				t.Errorf("guard_graphql=%d, want %d", ghRelaySum(lines, "guard_graphql"), row.guardGraphQL)
			}
		})
	}
}

func ghRelaySum(lines []map[string]any, key string) int {
	var sum int
	for _, line := range lines {
		sum += max(0, number(line, key))
	}
	return sum
}

func ghRelayWantTotals(t *testing.T, lines []map[string]any, charged, revalidated int) {
	t.Helper()
	for _, line := range lines {
		for _, key := range []string{"charged", "revalidated", "refused", "cache_errors"} {
			if number(line, key) < 0 {
				t.Errorf("missing intended counts behavior: counted line has no %q: %v", key, line)
			}
		}
	}
	for key, want := range map[string]int{"charged": charged, "revalidated": revalidated, "refused": 0} {
		if got := ghRelaySum(lines, key); got != want {
			t.Errorf("%s=%d, want %d", key, got, want)
		}
	}
}

func ghRelayPrePushRun(t *testing.T, dir string, env map[string]string, line string) ghShimRun {
	t.Helper()
	env["LEGION_TEST_SHIM_PRE_PUSH"] = "1"
	_, wait := ghShim(t, dir, "", env, line, "origin", "https://github.com/acme/widgets.git")
	return wait()
}

func TestTheParentLookupGoesThroughTheRelay(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	env["GH_HOST"] = "github.com"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", Host: "api.github.com", URI: "/repos/acme/widgets"})
	run := ghRelayRun(t, env, leakguard.ParentLookupArgs("acme/widgets")...)
	if run.code != 0 || run.stdout != ghRelayBody {
		t.Errorf("the lookup = exit %d, stdout %q, stderr %q; want exit 0 and gh's %q", run.code, run.stdout, run.stderr, ghRelayBody)
	}
	if sent := proxy.relayTake(); len(sent) != 1 || sent[0].uri != "/repos/acme/widgets" {
		t.Errorf("the lookup sent %+v upstream, want its one GET of /repos/acme/widgets", sent)
	}
	ghRelayRequireSocket(t, env)
}

func TestAgentGhRoutesManagedRequestsThroughCipher(t *testing.T) {
	t.Parallel()
	const (
		repo          = "example-org/widgets"
		uri           = "/repos/example-org/widgets/commits/main"
		writeURI      = "/repos/example-org/widgets/issues"
		writeBody     = `{"title":"fixture"}`
		sessionMarker = "github-session-fixture-marker"
		proxiedReply  = `{"source":"cipher"}`
		directReply   = `{"source":"owner-token"}`
		explicitToken = "ghs_example_org_explicit"
	)
	for _, tc := range []struct {
		name             string
		status           int
		unreachable      bool
		write            bool
		explicitEnv      string
		explicitHeader   bool
		rotateAt         string
		legacyBeforeSend bool
		wantDirect       string
		want             string
	}{
		{name: "signed session", status: http.StatusOK, want: proxiedReply},
		{name: "owner token refresh between child start and send", status: http.StatusOK, rotateAt: "before-send", want: proxiedReply},
		{name: "owner token refresh before the child reads hosts.yml", status: http.StatusOK, rotateAt: "before-read", want: proxiedReply},
		{name: "policy refused", status: http.StatusForbidden},
		{name: "policy refused after the legacy route marker appeared", status: http.StatusForbidden, legacyBeforeSend: true},
		{name: "ambiguous upstream failure", status: http.StatusBadGateway},
		{name: "Cipher unavailable before a read", status: http.StatusBadGateway, unreachable: true},
		{name: "explicit GH_TOKEN", status: http.StatusOK, explicitEnv: "GH_TOKEN", wantDirect: "token ghs_example_org_explicit", want: directReply},
		{name: "explicit GITHUB_TOKEN", status: http.StatusOK, explicitEnv: "GITHUB_TOKEN", wantDirect: "token ghs_example_org_explicit", want: directReply},
		{name: "explicit Authorization header", status: http.StatusOK, explicitHeader: true, wantDirect: "token ghs_example_org_explicit", want: directReply},
		{name: "Cipher unavailable before a write", status: http.StatusBadGateway, unreachable: true, write: true},
		{name: "write whose response was lost", status: http.StatusBadGateway, write: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, upstream := ghRelayRig(t)
			method, path, body := http.MethodGet, uri, ""
			args := []string{"api", uri[1:]}
			if tc.explicitEnv != "" {
				env[tc.explicitEnv] = explicitToken
				env["GH_HOST"] = "github.com"
				path = "/repos/" + repo
				args = leakguard.ParentLookupArgs(repo)
			}
			if tc.write {
				method, path, body = http.MethodPost, writeURI, writeBody
				args = []string{"api", "--method", "POST", writeURI[1:], "-f", "title=fixture"}
			}
			upstream.relayReplies("api.github.com", method, path, ghRelayReply{Body: directReply})
			spec := ghRelayRequest{Method: method, Host: "api.github.com", URI: path, Body: body}
			if tc.explicitHeader {
				auth := "token " + explicitToken
				spec.Headers = http.Header{"Authorization": []string{auth}}
				args = append(args, "-H", "Authorization: "+auth)
			}
			if tc.rotateAt != "" {
				env["GH_STANDIN_RELAY_ROTATE_TOKEN"] = tc.rotateAt
			}
			ghRelaySetRequests(t, env, spec)
			dir, err := os.MkdirTemp("/tmp", "legion-cipher-test-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			env["LEGION_GH_CIPHER_DIR"] = dir
			env["LEGION_ROLE"] = "implementer"
			if tc.legacyBeforeSend {
				env["GH_STANDIN_RELAY_LEGACY_MARKER"] = dir + ".legacy"
				t.Cleanup(func() { _ = os.Remove(dir + ".legacy") })
			}
			if err := os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte("github.com:\n    user: x-access-token\n    oauth_token: "+sessionMarker+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			listener, err := net.Listen("unix", filepath.Join(dir, "github.sock"))
			if err != nil {
				t.Fatal(err)
			}
			requests := make(chan string, 4)
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				select {
				case requests <- req.Header.Get("Authorization"):
				default:
				}
				raw, err := io.ReadAll(req.Body)
				if err != nil || req.Method != method || req.RequestURI != path || req.Host != "api.github.com" || string(raw) != body {
					t.Error("Cipher did not receive the intended fixture request")
					http.Error(w, "wrong request to Cipher", http.StatusBadRequest)
					return
				}
				if tc.unreachable {
					w.Header().Set("X-Legion-Cipher-Unreachable", "1")
				}
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					fmt.Fprint(w, proxiedReply)
				}
			})}
			t.Cleanup(func() { _ = server.Close() })
			go func() { _ = server.Serve(listener) }()

			if tc.explicitEnv != "" {
				refused := ghRelayRun(t, env, "api", path[1:])
				direct := upstream.relayTake()
				if refused.code != 2 || !strings.Contains(refused.stderr, "unset "+tc.explicitEnv) || len(direct) != 0 || len(requests) != 0 {
					t.Fatalf("ordinary gh with %s = exit %d, %d direct and %d session requests, stderr %q",
						tc.explicitEnv, refused.code, len(direct), len(requests), refused.stderr)
				}
			}

			run := ghRelayRun(t, env, args...)
			if tc.rotateAt != "" {
				routed := ghconfig.Dir(env["LEGION_GH_OWNERS_DIR"], "example-org")
				token, err := ghconfig.DirToken(routed)
				if err != nil || token != "ghs_refreshed_owner" {
					t.Fatalf("the child did not refresh the target owner's bundle: %v", err)
				}
			}
			if _, err := os.Lstat(dir + ".legacy"); tc.legacyBeforeSend && err != nil {
				t.Fatalf("the stand-in wrote no legacy route marker before it sent: %v", err)
			}
			explicit := tc.explicitEnv != "" || tc.explicitHeader
			select {
			case auth := <-requests:
				if explicit {
					t.Error("an explicitly supplied credential used the Cipher role route")
				}
				if auth != "Bearer "+sessionMarker && auth != "token "+sessionMarker {
					t.Error("the Cipher relay received a credential other than its session marker")
				}
			default:
				if !explicit {
					t.Error("agent gh sent no request to its Cipher relay")
				}
			}
			if len(requests) != 0 {
				t.Error("agent gh repeated the request to Cipher")
			}
			direct := upstream.relayTake()
			if tc.wantDirect != "" {
				if len(direct) != 1 || direct[0].method != method || direct[0].uri != path || direct[0].body != body || direct[0].auth != tc.wantDirect {
					t.Errorf("direct GitHub requests = %d; want one request to the named repo with the authorized credential", len(direct))
				}
			} else if len(direct) != 0 {
				t.Errorf("direct GitHub requests = %d; want none after Cipher answered", len(direct))
			}
			if tc.want == "" {
				if run.code == 0 {
					t.Error("agent gh reported success after Cipher refused the request")
				}
			} else if run.code != 0 || run.stdout != tc.want {
				t.Errorf("agent gh = exit %d, stdout %q, stderr %q; want %s", run.code, run.stdout, run.stderr, tc.want)
			}
			if tc.unreachable && !strings.Contains(run.stderr, "Cipher") {
				t.Errorf("gh did not name Cipher in the outage error: %q", run.stderr)
			}
		})
	}
}

func TestAgentGhDoesNotBypassCipherWithAnUnreachableMarker(t *testing.T) {
	t.Parallel()
	const uri = "/repos/example-org/widgets/commits/main"
	env, upstream := ghRelayRig(t)
	upstream.relayReplies("api.github.com", http.MethodGet, uri, ghRelayOK())
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", Host: "api.github.com", URI: uri})
	run := ghRelayRun(t, env, "api", uri[1:])
	if direct := upstream.relayTake(); run.code != 0 || len(direct) != 1 || direct[0].uri != uri || direct[0].auth != "token ghs_example_org_write" {
		t.Fatalf("gh with Cipher routing off = exit %d, requests %d, stderr %q, want one request with the target owner's token", run.code, len(direct), run.stderr)
	}

	dir, err := os.MkdirTemp("/tmp", "legion-cipher-start-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	env["LEGION_GH_CIPHER_DIR"] = dir
	broker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	origin := "http://" + broker.Addr().String()
	if err := os.WriteFile(filepath.Join(dir, "cipher-unreachable"), []byte(origin), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := broker.Close(); err != nil {
		t.Fatal(err)
	}

	checkUnavailable := func(t *testing.T) {
		run := ghRelayRun(t, env, "api", uri[1:])
		if direct := upstream.relayTake(); run.code == 0 || len(direct) != 0 || !strings.Contains(run.stderr, "Cipher") {
			t.Fatalf("gh with an unreachable marker = exit %d, direct requests %d, stderr %q, want a Cipher error and no direct request", run.code, len(direct), run.stderr)
		}
	}
	legacy := dir + ".legacy"
	removeLegacy := func(t *testing.T) {
		t.Cleanup(func() {
			if err := os.Remove(legacy); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("first launch on the owner route", func(t *testing.T) {
		if err := os.WriteFile(legacy, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		removeLegacy(t)
		run := ghRelayRun(t, env, "api", uri[1:])
		direct := upstream.relayTake()
		if run.code != 0 || len(direct) != 1 || direct[0].uri != uri || direct[0].auth != "token ghs_example_org_write" {
			t.Fatalf("gh before the first Cipher session = exit %d, requests %d, stderr %q, want one request with the target owner's token", run.code, len(direct), run.stderr)
		}
	})
	t.Run("a legacy route marker that is not a regular file", func(t *testing.T) {
		if err := os.Mkdir(legacy, 0o700); err != nil {
			t.Fatal(err)
		}
		removeLegacy(t)
		checkUnavailable(t)
	})
	t.Run("a legacy route marker without the owner's provisioned credential", func(t *testing.T) {
		if err := os.WriteFile(legacy, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		removeLegacy(t)
		owner := ghconfig.Dir(env["LEGION_GH_OWNERS_DIR"], "example-org")
		moved := filepath.Join(t.TempDir(), "example-org")
		if err := os.Rename(owner, moved); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.Remove(owner)
			if err := os.Rename(moved, owner); err != nil {
				t.Error(err)
			}
		})
		if err := os.Symlink(moved, owner); err != nil {
			t.Fatal(err)
		}
		checkUnavailable(t)
	})
	t.Run("no session credential", checkUnavailable)

	const marker, proxied = "github-session-fixture-marker", `{"source":"cipher"}`
	if err := os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte("github.com:\n    user: x-access-token\n    oauth_token: "+marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("no session socket", checkUnavailable)
	relay, err := net.Listen("unix", filepath.Join(dir, "github.sock"))
	if err != nil {
		t.Fatal(err)
	}
	role := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.Host != "api.github.com" || req.URL.Path != uri || req.Header.Get("Authorization") != "Bearer "+marker {
			http.Error(w, "wrong role request", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, proxied)
	})}
	t.Cleanup(func() { _ = role.Close() })
	go func() { _ = role.Serve(relay) }()
	run = ghRelayRun(t, env, "api", uri[1:])
	if direct := upstream.relayTake(); run.code != 0 || run.stdout != proxied || len(direct) != 0 {
		t.Fatalf("gh after the signed role socket recovered = exit %d, stdout %q, direct requests %d, want only the Cipher answer", run.code, run.stdout, len(direct))
	}
}
