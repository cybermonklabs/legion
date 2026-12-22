package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestCIVerificationRefusesAnIncompleteOrInvalidHeadQuery(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "ci-verification-query-reader"
	rig.broker.Says(token, readOnlyToken(caller.jkt))
	type change struct {
		name  string
		apply func(url.Values)
	}
	var changes []change
	for _, key := range []string{"issue", "owner", "repo", "number", "sha"} {
		changes = append(changes,
			change{key + " absent", func(query url.Values) { query.Del(key) }},
			change{key + " empty", func(query url.Values) { query.Set(key, "") }})
	}
	for _, row := range []struct{ key, value string }{
		{"issue", "not-an-issue"},
		{"owner", "bad/owner"},
		{"repo", ".."},
		{"number", "0"},
		{"number", "-1"},
		{"number", "1.5"},
		{"number", "9223372036854775808"},
		{"sha", "abc123"},
		{"sha", "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"},
		{"sha", strings.Repeat("a", 63)},
		{"sha", strings.Repeat("A", 64)},
		{"subject", "arbitrary-kv-subject"},
		{"key", "verify.arbitrary"},
	} {
		changes = append(changes, change{row.key + "=" + row.value, func(query url.Values) { query.Set(row.key, row.value) }})
	}
	for _, version := range []string{"v1", "v2"} {
		for _, change := range changes {
			query := ciVerificationQueryValues("READ-1", ciVerificationHead())
			change.apply(query)
			path := "/api/" + version + "/ci-verification?" + query.Encode()
			response := rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
			if response.Code != http.StatusBadRequest {
				t.Errorf("%s with %s: status=%d body=%s, want 400", version, change.name, response.Code, response.Body.String())
			}
		}
	}
}
