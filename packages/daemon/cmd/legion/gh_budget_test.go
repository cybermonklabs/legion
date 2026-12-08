package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

// ghBudgetWithinOneHour runs attempt, which makes a session's budgeted calls in a rig of its own
// and returns the check of what they did, and runs that check only for an attempt that began and
// ended in one UTC hour. The budget renews when a UTC hour begins (ghBudget.reserve), so calls on
// both sides of that moment rightly share no allowance, and an attempt across it runs once more.
// An attempt takes far less than an hour, so the second cannot cross another hour's start.
func ghBudgetWithinOneHour(t *testing.T, attempt func() (check func())) {
	t.Helper()
	for range 2 {
		hour := time.Now().UTC().Truncate(time.Hour)
		check := attempt()
		end := time.Now().UTC().Truncate(time.Hour)
		if end.Equal(hour) {
			check()
			return
		}
		t.Logf("an attempt began in the UTC hour of %s and ended in that of %s, so its calls shared no one budget", hour.Format("15:04Z"), end.Format("15:04Z"))
	}
	t.Fatal("both attempts crossed the start of a UTC hour, so no attempt's calls shared one hourly budget")
}

func TestTheBudgetTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind                                          string
		wantSent, wantCharged, wantRevalidated, wantRefused int
	}{
		{"below budget reserves a charged answer", "charged", 1, 1, 0, 0},
		{"304 returns its reservation", "304", 2, 1, 1, 0},
		{"no answer returns its reservation", "no-answer", 2, 1, 0, 0},
		{"spent budget refuses before upstream", "spent", 1, 1, 0, 1},
		{"spent budget still sends rate_limit", "rate", 2, 1, 0, 0},
		{"spent budget still sends GraphQL", "graphql", 2, 1, 0, 0},
		{"spent budget still sends another host", "other", 2, 1, 0, 0},
		{"sessions count separately", "sessions", 2, 2, 0, 0},
		{"no session is not budgeted", "no-session", 2, 2, 0, 0},
		{"unset budget accepts a counted request", "unset", 1, 1, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			twice := row.wantSent > 1 || row.kind == "spent"
			ghBudgetWithinOneHour(t, func() func() {
				env, proxy := ghRelayRig(t)
				env["LEGION_GH_SESSION_REST_BUDGET"] = "1"
				request := ghRelayRequest{Method: "GET", Host: "api.github.com", URI: "/repos/acme/widgets/issues/1"}
				proxy.relayReplies(request.Host, request.Method, request.URI, ghRelayReply{Body: `{}`})
				if row.kind == "unset" {
					delete(env, "LEGION_GH_SESSION_REST_BUDGET")
				}
				if row.kind == "no-session" {
					delete(env, "DISPATCH_HOST")
					delete(env, "DISPATCH_SESSION_ID")
				}
				if row.kind == "304" {
					request.Headers = http.Header{"If-None-Match": {`"callers-etag"`}}
					proxy.relayReplies(request.Host, request.Method, request.URI, ghRelayReply{Status: 304}, ghRelayReply{Body: `{}`})
				}
				if row.kind == "no-answer" {
					proxy.relayReplies(request.Host, request.Method, request.URI, ghRelayReply{Close: true}, ghRelayReply{Body: `{}`})
				}
				ghRelaySetRequests(t, env, request)
				first := ghRelayRun(t, env, "api", "repos/acme/widgets/issues/1")
				if row.kind != "no-answer" && first.code != 0 {
					t.Fatalf("first call exited %d: %s", first.code, first.stderr)
				}
				lines := first.lines(t)
				var second ghShimRun
				if twice {
					request.Headers = nil
					switch row.kind {
					case "rate":
						request.URI = "/rate_limit"
					case "graphql":
						request.Method, request.URI = "POST", "/graphql"
					case "other":
						request.Host = "results-receiver.actions.githubusercontent.com"
					case "sessions":
						env["DISPATCH_SESSION_ID"] = "another-session"
					}
					if row.kind == "rate" || row.kind == "graphql" || row.kind == "other" {
						proxy.relayReplies(request.Host, request.Method, request.URI, ghRelayReply{Body: `{}`})
					}
					ghRelaySetRequests(t, env, request)
					second = ghRelayRun(t, env, "api", "repos/acme/widgets/issues/1")
					lines = append(lines, second.lines(t)...)
				}
				return func() {
					if twice {
						wantCode := 0
						if row.kind == "spent" {
							wantCode = 1
						}
						if second.code != wantCode {
							t.Errorf("missing intended budget behavior: second exit %d, want %d: %s", second.code, wantCode, second.stderr)
						}
						if row.kind == "spent" {
							for _, text := range []string{"budget of 1", "1 calls since", "it renews at", "LEGION_GH_SESSION_REST_BUDGET"} {
								if !strings.Contains(second.stderr, text) {
									t.Errorf("refusal stderr omits %q: %q", text, second.stderr)
								}
							}
						}
					}
					if sent := len(proxy.relayTake()); sent != row.wantSent {
						t.Errorf("upstream received %d requests, want %d", sent, row.wantSent)
					}
					ghRelayWantTotals(t, lines, row.wantCharged, row.wantRevalidated, row.wantRefused)
					for _, line := range lines {
						if row.kind == "no-session" {
							if _, exists := line["session"]; exists {
								t.Errorf("sessionless call has session %v", line["session"])
							}
						} else if line["session"] == nil {
							t.Error("line omitted the caller's session")
						}
					}
				}
			})
		})
	}
	for _, invalid := range []string{"0", "-1", "x"} {
		t.Run("invalid budget "+invalid, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			env["LEGION_GH_SESSION_REST_BUDGET"] = invalid
			proxy.relayReplies("api.github.com", "GET", "/rate_limit", ghRelayReply{Body: `{}`})
			run := ghRelayRun(t, env, "api", "rate_limit")
			if run.code != 2 || !strings.Contains(run.stderr, "LEGION_GH_SESSION_REST_BUDGET") {
				t.Errorf("missing intended invalid-budget refusal: exit %d, stderr %q", run.code, run.stderr)
			}
			if got := len(proxy.relayTake()); got != 0 {
				t.Errorf("invalid budget let %d requests reach upstream", got)
			}
		})
	}
}

func TestParallelCallsOfOneSessionSendNoMoreThanTheBudget(t *testing.T) {
	t.Parallel()
	ghBudgetWithinOneHour(t, func() func() {
		env, proxy := ghRelayRig(t)
		env["LEGION_GH_SESSION_REST_BUDGET"] = "5"
		proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayReply{Body: `{}`})
		// Start every command before waiting for any. No clock or sleep creates the overlap.
		var waits []func() ghShimRun
		for range 20 {
			_, wait := ghShim(t, t.TempDir(), "", env, "", "api", "repos/acme/widgets/commits/main")
			waits = append(waits, wait)
		}
		var runs []ghShimRun
		for _, wait := range waits {
			runs = append(runs, wait())
		}
		return func() {
			var accepted, refused int
			for _, run := range runs {
				switch run.code {
				case 0:
					accepted++
				case 1:
					if !strings.Contains(run.stderr, "budget") {
						t.Errorf("non-budget failure: %s", run.stderr)
					}
					refused++
				default:
					t.Errorf("fixture or command failed: exit %d, stderr %q", run.code, run.stderr)
				}
			}
			if accepted != 5 || refused != 15 {
				t.Errorf("missing intended concurrent budget: accepted=%d refused=%d, want 5 and 15", accepted, refused)
			}
			if sent := len(proxy.relayTake()); sent != 5 {
				t.Errorf("parallel session sent %d requests, want exactly 5", sent)
			}
			path := filepath.Join(env["XDG_STATE_HOME"], "legion-gh", "budget", env["DISPATCH_SESSION_ID"]+".json")
			if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
				t.Errorf("missing intended shared budget file %s: %v", path, err)
			}
		}
	})
}

func TestTheBudgetRefusalNamesTheBudgetTheCountAndTheHoursEnd(t *testing.T) {
	t.Parallel()
	ghBudgetWithinOneHour(t, func() func() {
		env, proxy := ghRelayRig(t)
		env["LEGION_GH_SESSION_REST_BUDGET"] = "1"
		uri := "/repos/acme/widgets/issues/1"
		proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: `{}`})
		request := ghRelayRequest{Method: "GET", Host: "api.github.com", URI: uri}
		ghRelaySetRequests(t, env, request, request)
		run := ghRelayRun(t, env, "api", "--include", "repos/acme/widgets/issues/1")
		return func() {
			if run.code != 1 {
				t.Errorf("budget refusal exit=%d, want 1", run.code)
			}
			for _, text := range []string{"429 Too Many Requests", "X-Ratelimit-Remaining: 0", "X-Ratelimit-Resource: legion-session", "X-Ratelimit-Reset:"} {
				if !strings.Contains(run.stdout, text) {
					t.Errorf("refusal response omits %q: %q", text, run.stdout)
				}
			}
			if strings.Contains(strings.ToLower(run.stdout), "retry-after:") {
				t.Error("budget refusal supplied Retry-After")
			}
			if strings.Count(run.stderr, "legion gh: this session's budget") < 1 || !strings.Contains(run.stderr, "1 calls since") || !strings.Contains(run.stderr, ":00Z; it renews at") {
				t.Errorf("refusal omits budget, count, UTC hour or renewal: %q", run.stderr)
			}
		}
	})
}

func TestTheGuardReadsTheVisibilityOverGraphQLPastTheBudget(t *testing.T) {
	t.Parallel()
	ghBudgetWithinOneHour(t, func() func() {
		env, proxy := ghRelayRig(t)
		env["LEGION_GH_SESSION_REST_BUDGET"] = "1"
		proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayReply{Body: `{}`})
		first := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
		if first.code != 0 {
			t.Fatalf("first call failed: %s", first.stderr)
		}
		_ = proxy.relayTake()
		env[leakguard.VisibilityReadVar] = "acme/widgets"
		second := ghRelayRun(t, env, leakguard.VisibilityReadArgs("acme/widgets")...)
		return func() {
			if second.code != 0 || second.stdout != "private\n" {
				t.Errorf("guard did not read GraphQL past REST budget: exit %d, stdout %q, stderr %q", second.code, second.stdout, second.stderr)
			}
			requests := proxy.relayTake()
			if len(requests) != 1 || requests[0].path != "/graphql" {
				t.Errorf("spent session sent %+v, want only GraphQL", requests)
			}
		}
	})
}

func TestRealGhIsRefusedPastTheSessionBudget(t *testing.T) {
	t.Parallel()
	candidates, _ := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no real gh installed; stand-in budget table still runs")
	}
	ghBudgetWithinOneHour(t, func() func() {
		env, proxy := ghRelayRig(t)
		env["LEGION_GH_PATH"], env["LEGION_GH_SESSION_REST_BUDGET"] = candidates[0], "3"
		proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayReply{Body: `{}`})
		var runs []ghShimRun
		for range 4 {
			runs = append(runs, ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main"))
		}
		return func() {
			for i, run := range runs {
				want := 0
				if i == 3 {
					want = 1
				}
				if run.code != want {
					t.Errorf("real gh call %d = exit %d, want %d: %s", i+1, run.code, want, run.stderr)
				}
			}
			if sent := len(proxy.relayTake()); sent != 3 {
				t.Errorf("real gh sent %d requests, want three before refusal", sent)
			}
		}
	})
}

// The shared check's fork-parent lookup, which `legion gh` answers with no guard
// (answerParentLookup), goes through the relay and the session's REST budget as the guard's own
// reads do. Within the budget its one request reaches GitHub and gh's bytes reach the caller.
// Past it the relay answers that request with 429, nothing reaches GitHub, and `legion gh` exits
// with gh's status, which the check reads as a failed lookup.
func TestTheParentLookupGoesThroughTheRelayAndTheBudget(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	env["GH_HOST"], env["LEGION_GH_SESSION_REST_BUDGET"] = "github.com", "1"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", Host: "api.github.com", URI: "/repos/acme/widgets"})
	lookup := leakguard.ParentLookupArgs("acme/widgets")
	first := ghRelayRun(t, env, lookup...)
	if first.code != 0 || first.stdout != ghRelayBody {
		t.Errorf("the lookup within the budget = exit %d, stdout %q, stderr %q; want exit 0 and gh's %q", first.code, first.stdout, first.stderr, ghRelayBody)
	}
	if sent := proxy.relayTake(); len(sent) != 1 || sent[0].uri != "/repos/acme/widgets" {
		t.Errorf("the lookup within the budget sent %+v upstream, want its one GET of /repos/acme/widgets", sent)
	}
	second := ghRelayRun(t, env, lookup...)
	if second.code == 0 || !strings.Contains(second.stderr, "(HTTP 429)") {
		t.Errorf("the lookup past the budget = exit %d, stderr %q; want gh's exit other than 0 on the relay's 429", second.code, second.stderr)
	}
	if sent := proxy.relayTake(); len(sent) != 0 {
		t.Errorf("the lookup past the budget sent %+v upstream, want nothing", sent)
	}
	ghRelayRequireSocket(t, env)
}
