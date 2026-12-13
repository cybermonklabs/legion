package api

import (
	"net/http"
	"net/url"
	"testing"
)

func TestCIVerificationRequiresCompleteHeadQuery(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "ci-verification-query-reader"
	rig.broker.Says(token, readOnlyToken(caller.jkt))
	for _, version := range []string{"v1", "v2"} {
		for _, key := range []string{"issue", "owner", "repo", "number", "sha"} {
			for _, empty := range []bool{false, true} {
				query := url.Values{
					"issue": {"READ-1"}, "owner": {"acme"}, "repo": {"widgets"},
					"number": {"17"}, "sha": {"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				}
				if empty {
					query.Set(key, "")
				} else {
					query.Del(key)
				}
				path := "/api/" + version + "/ci-verification?" + query.Encode()
				response := rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
				if response.Code != http.StatusBadRequest {
					t.Errorf("%s with %s absent/empty=%v: status=%d body=%s, want 400", version, key, empty, response.Code, response.Body.String())
				}
			}
		}
	}
}

func TestCIVerificationRejectsInvalidHeadQueries(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "ci-verification-invalid-query-reader"
	rig.broker.Says(token, readOnlyToken(caller.jkt))
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct {
			key, value string
		}{
			{"issue", "not-an-issue"},
			{"owner", "bad/owner"},
			{"repo", ".."},
			{"number", "0"},
			{"number", "-1"},
			{"number", "1.5"},
			{"number", "9223372036854775808"},
			{"sha", "abc123"},
			{"sha", "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"},
			{"subject", "arbitrary-kv-subject"},
			{"key", "verify.arbitrary"},
		} {
			query := url.Values{
				"issue": {"READ-1"}, "owner": {"acme"}, "repo": {"widgets"},
				"number": {"17"}, "sha": {"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			}
			query.Set(row.key, row.value)
			path := "/api/" + version + "/ci-verification?" + query.Encode()
			response := rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
			if response.Code != http.StatusBadRequest {
				t.Errorf("%s with %s=%q: status=%d body=%s, want 400", version, row.key, row.value, response.Code, response.Body.String())
			}
		}
	}
}
