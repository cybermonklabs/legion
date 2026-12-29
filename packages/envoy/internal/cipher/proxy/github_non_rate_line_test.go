package proxy

import (
	"net/http"
	"testing"
)

// TestTheCallLineNamesTheKindOfARefusalOfNoRate: a call GitHub refuses for something other than a
// rate limit, a 401 or a 403 of one of its non-rate messages (a missing permission, SAML
// enforcement, an IP allow list, a suspended installation), names that refusal's kind as
// non_rate_refusal on its call line, beside its upstream_status and its credential, and names no
// class and no inspection_gap, whatever its headers say. A 403 whose top-level message is a
// non-rate one and whose errors array names a limit is a rate refusal of that class, as on main
// (POLL 64d65476; the named revert: githubrate-rule-non-rate-before-limit-words). So a census of
// GitHub's refusals by credential reads it from the airlock's line as it reads
// github_quota_non_rate_refusal from the broker's and Dispatch's, and no reader of the rate classes
// counts it. A rate refusal and an answer that refused nothing name no non_rate_refusal, and the
// command reads every body as GitHub sent it. The named revert:
// proxy-call-line-names-no-non-rate-refusal.
func TestTheCallLineNamesTheKindOfARefusalOfNoRate(t *testing.T) {
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Used": {"5000"}}
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		body   string
		kind   string
		class  string
	}{
		{"a suspended installation's 403 with Retry-After", http.StatusForbidden, http.Header{"Retry-After": {"60"}},
			`{"message":"This installation has been suspended"}`, "suspended_installation", ""},
		{"a permission's 403 with no request remaining", http.StatusForbidden, spent, `{"message":"Resource not accessible by integration"}`, "permission", ""},
		{"a fine-grained token's permission 403", http.StatusForbidden, http.Header{}, `{"message":"Resource not accessible by personal access token"}`, "permission", ""},
		{"a permission's 403 whose errors name the secondary limit", http.StatusForbidden, http.Header{},
			`{"message":"Resource not accessible by integration","errors":[{"message":"You have exceeded a secondary rate limit"}]}`, "", "secondary"},
		{"a SAML enforcement 403", http.StatusForbidden, http.Header{},
			`{"message":"Resource protected by organization SAML enforcement. You must grant your Personal Access Token access to this organization."}`, "saml_enforcement", ""},
		{"an IP allow list 403", http.StatusForbidden, http.Header{},
			"{\"message\":\"Although you appear to have the correct authorization credentials, the `acme` organization has an IP allow list enabled, and your IP address is not permitted to access this resource.\"}",
			"ip_allow_list", ""},
		{"a 401", http.StatusUnauthorized, http.Header{}, `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest"}`, "unauthorized", ""},
		{"a 403 naming the secondary limit", http.StatusForbidden, http.Header{}, `{"message":"You have exceeded a secondary rate limit."}`, "", "secondary"},
		{"a 404", http.StatusNotFound, http.Header{}, `{"message":"Not Found"}`, "", ""},
		{"a 200", http.StatusOK, http.Header{}, `{"id":1}`, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, callLineRules(), Options{GitHubAPIHost: boundHost})
			r.answerWith(conditionalAnswer(row.status, row.header, row.body))
			answer, body := r.do(r.client(workerPlaceholder), http.MethodGet, "https://"+boundHost+"/repos/acme/a", "", "Authorization", "Bearer "+workerPlaceholder)
			if answer.StatusCode != row.status || body != row.body {
				t.Fatalf("the call answered %d %q; want GitHub's %d %q as sent", answer.StatusCode, body, row.status, row.body)
			}
			line := r.logs.callsAtLeast(t, 1)[0]
			if got := line.fields["upstream_status"]; got != int64(row.status) {
				t.Errorf("the call line's upstream_status = %#v; want %d (line %v)", got, row.status, line.fields)
			}
			if got, named := line.fields["non_rate_refusal"]; row.kind == "" && named || row.kind != "" && got != row.kind {
				t.Errorf("the call line's non_rate_refusal = %#v (named %t); want %q (line %v)", got, named, row.kind, line.fields)
			}
			if got, named := line.fields["class"]; row.class == "" && named || row.class != "" && got != row.class {
				t.Errorf("the call line's class = %#v (named %t); want %q (line %v)", got, named, row.class, line.fields)
			}
			if got, named := line.fields["inspection_gap"]; named {
				t.Errorf("the call line names inspection_gap %#v; want none (line %v)", got, line.fields)
			}
		})
	}
}
