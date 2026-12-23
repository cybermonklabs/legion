package main

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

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

// Exercise the actual pre-push command in the standalone controller's legacy environment.
func ghRelayPrePushRun(t *testing.T, dir string, env map[string]string, line string) ghShimRun {
	t.Helper()
	env = maps.Clone(env)
	env["LEGION_ROLE"] = "controller"
	env["LEGION_TEST_SHIM_PRE_PUSH"] = "1"
	_, wait := ghShim(t, dir, "", env, line, "origin", "https://github.com/acme/widgets.git")
	return wait()
}

func TestARelayThatReachedNoAnswerSendsTheGuardToCurl(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	env["GH_STANDIN_RELAY_EOF_GUARD"] = "1"
	env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
	env[leakguard.VisibilityReadVar] = "acme/widgets"
	run := ghRelayRun(t, env, leakguard.VisibilityReadArgs("acme/widgets")...)
	if run.code != 0 || run.stdout != "private\n" {
		t.Errorf("missing intended EOF fallback: exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
	}
	requests := proxy.relayTake()
	if len(requests) != 1 || !strings.HasPrefix(requests[0].auth, "Bearer ") {
		t.Errorf("curl fallback sent %+v, want one authenticated direct curl read", requests)
	}
}

// The shared check's fork-parent lookup, which `legion gh` answers with no guard
// (answerParentLookup), goes through the relay as the guard's own reads do: its one request
// reaches GitHub and gh's bytes reach the caller.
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
