package proxy

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

// TestAnOwnerAnswerIsDroppedOnceItsTokensDigestIsAnHourOld: acme/a's owner, read under one token
// at noon and under a second at 12:30, is used again for the first token until 12:59 and not at
// 13:01, and for the second at 13:01; at 13:31 neither token's digest is held, and the answer
// itself is gone from the cache, so a pod of many tokens holds no digest past its hour. The
// named revert: proxy-owner-cache-forever.
// If this test fails because it is brittle, delete it.
func TestAnOwnerAnswerIsDroppedOnceItsTokensDigestIsAnHourOld(t *testing.T) {
	t.Parallel()
	noon := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	under := func(token string) []githubInstallation {
		return []githubInstallation{{token: token, slot: "github:acme", account: "acme", installation: 7001}}
	}
	var cache githubOwnerCache
	cache.keep(101, "acme/a", "first-token", noon)
	cache.keep(101, "acme/a", "second-token", noon.Add(30*time.Minute))
	for _, row := range []struct {
		what  string
		token string
		at    time.Time
		held  bool
	}{
		{"the first token at 12:59", "first-token", noon.Add(59 * time.Minute), true},
		{"the first token at 13:01", "first-token", noon.Add(61 * time.Minute), false},
		{"the second token at 13:01", "second-token", noon.Add(61 * time.Minute), true},
		{"the second token at 13:31", "second-token", noon.Add(91 * time.Minute), false},
	} {
		if got, held := cache.known(101, under(row.token), row.at); held != row.held || (held && got != "acme/a") {
			t.Errorf("known(101) for %s = %q, %v; want held %v", row.what, got, held, row.held)
		}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if owner, held := cache.owners[101]; held {
		t.Errorf("the cache holds %+v for repository 101 at 13:31; want it gone once no reader of it is within its hour", owner)
	}
}

// TestAnOwnerLookupsLineNamesTheRulesWholeReadingAndItsArrival: the line of an owner lookup, GET
// /repositories/{id}, names what the shared refusal rule reads in GitHub's answer, as a carried
// call's line does: non_rate_refusal for a refusal of no rate (unauthorized for a 401, permission
// for a 403 of a missing permission, whatever its headers say of the rate) and no class, class for
// a rate limit's refusal and no non_rate_refusal, neither for a 404, and no inspection_gap for a
// body read whole. Here acme's lookup of beta's pull request is answered by the row and beta's is
// answered, so the enqueue goes on. The named revert: proxy-owner-lookup-copies-the-class-alone.
func TestAnOwnerLookupsLineNamesTheRulesWholeReadingAndItsArrival(t *testing.T) {
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	spent := map[string]string{"X-RateLimit-Resource": "core", "X-RateLimit-Remaining": "0", "X-RateLimit-Used": "5000"}
	for _, row := range []struct {
		name    string
		status  int
		header  map[string]string
		body    string
		nonRate string
		class   string
	}{
		{"a 401 of a token GitHub no longer takes", http.StatusUnauthorized, map[string]string{}, `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest"}`, "unauthorized", ""},
		{"a permission's 403 with no request remaining", http.StatusForbidden, spent, `{"message":"Resource not accessible by integration"}`, "permission", ""},
		{"a secondary rate limit's 403", http.StatusForbidden, map[string]string{"X-RateLimit-Resource": "core", "X-RateLimit-Remaining": "4000", "X-RateLimit-Used": "1000"}, secondary, "", "secondary"},
		{"a 404 of a repository the token does not see", http.StatusNotFound, map[string]string{}, `{"message":"Not Found"}`, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
			var answered atomic.Bool
			rr.answerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
				if strings.HasPrefix(seen.Path, "/repositories/") && answered.CompareAndSwap(false, true) {
					for name, value := range row.header {
						w.Header().Set(name, value)
					}
					w.WriteHeader(row.status)
					_, _ = io.WriteString(w, row.body)
					return true
				}
				return rr.stand.Answer(w, request, seen)
			})
			enqueue := enqueueByID(proxyrulestest.GitHubNodeID("PR", 1900000202, 4))
			answer, body := rr.do(rr.client(rr.password), http.MethodPost, "https://"+boundHost+"/graphql", enqueue, "Authorization", "token "+rr.holder(routedApp, "acme"))
			if answer.StatusCode != http.StatusOK {
				t.Fatalf("the enqueue answered %d %q; want 200, beta's lookup answered", answer.StatusCode, body)
			}
			line := rr.logs.ownerLookupsAtLeast(t, 2)[0].fields
			if got := line["upstream_status"]; got != int64(row.status) {
				t.Fatalf("the first owner lookup's line names upstream_status %#v; want the row's %d (line %v)", got, row.status, line)
			}
			for name, want := range map[string]string{"non_rate_refusal": row.nonRate, "class": row.class} {
				got, named := line[name]
				if want == "" && named || want != "" && got != want {
					t.Errorf("the owner lookup's line names %s %#v (named %t); want %q, as the rule reads GitHub's %d (line %v)", name, got, named, want, row.status, line)
				}
			}
			if got, named := line["inspection_gap"]; named {
				t.Errorf("the owner lookup's line names inspection_gap %#v; want none, its body read whole (line %v)", got, line)
			}
		})
	}
}
