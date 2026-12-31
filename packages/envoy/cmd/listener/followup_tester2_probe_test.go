package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

// Scratch probe of the INFRA-3469 follow-up tester, round 2. Not for merge.

func followupTester2Routes(t *testing.T) http.Handler {
	t.Helper()
	d, now := stalledSessionsRig(t)
	now.mu.Lock()
	now.at = time.Unix(1700000000, 123000000)
	now.mu.Unlock()
	register(t, d, "ses_old", session.SessionEntry{MachineID: "old-id", Host: "old-host", Dir: "/fixture/old", Title: "Old"})
	now.advance(90 * time.Second)
	register(t, d, "ses_beta", session.SessionEntry{MachineID: "beta-id", Host: "beta-host", Dir: "/fixture/beta", Title: "Beta (@Scout subagent)"})
	register(t, d, "ses_alpha", session.SessionEntry{MachineID: "alpha-id", Host: "alpha-host", Dir: "/fixture/a+b", Title: "Alpha"})
	register(t, d, "ses_untitled", session.SessionEntry{MachineID: "alpha-id", Host: "alpha-host", Dir: "/fixture/u"})
	return v1Routes(t, d)
}

func followupTester2IDs(t *testing.T, raw []byte) []string {
	t.Helper()
	var rows []struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
		t.Fatalf("want a JSON array, got %.300q (%v)", raw, err)
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

func TestFollowupTester2SessionsRouteMachineAndRefusals(t *testing.T) {
	server := httptest.NewServer(followupTester2Routes(t))
	t.Cleanup(server.Close)
	get := func(t *testing.T, raw string) (int, http.Header, []byte) {
		t.Helper()
		response, err := server.Client().Get(server.URL + "/v1/sessions?" + raw)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, response.Header, body
	}
	for _, test := range []struct{ name, raw, key string }{
		{"empty_machine", "machine=", "machine"},
		{"bare_machine", "machine", "machine"},
		{"empty_machine_after_dir", "dir=fixture&machine=", "machine"},
		{"empty_machine_with_limit", "limit=2&machine=", "machine"},
		{"empty_machine_escaped_key", "m%61chine=", "machine"},
		{"limit_1001", "limit=1001", "limit"},
		{"params_10001", "limit=1" + strings.Repeat("&x=1", 10000), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, _, raw := get(t, test.raw)
			if status != http.StatusBadRequest {
				t.Fatalf("GET /v1/sessions?%.60s: status %d body %.300s, want 400", test.raw, status, raw)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(raw, &body); err != nil || len(body["error"]) <= 2 {
				t.Fatalf("want a JSON error, got %.300s (%v)", raw, err)
			}
			if test.key == "" {
				if _, exists := body["expected"]; exists {
					t.Fatalf("a refusal with no key carries expected: %s", raw)
				}
				return
			}
			var expected []string
			if err := json.Unmarshal(body["expected"], &expected); err != nil || !slices.Equal(expected, []string{test.key}) {
				t.Fatalf("expected %q (%v) in %s, want [%s]", expected, err, raw, test.key)
			}
		})
	}
	for _, test := range []struct {
		name, raw string
		ids       []string
	}{
		{"no_machine", "", []string{"ses_alpha", "ses_beta", "ses_untitled"}},
		{"machine_host", "machine=alpha-host", []string{"ses_alpha", "ses_untitled"}},
		{"machine_id", "machine=beta-id", []string{"ses_beta"}},
		{"machine_unknown", "machine=nobody", []string{}},
		{"params_10000", "machine=alpha-id" + strings.Repeat("&x=1", 9999), []string{"ses_alpha", "ses_untitled"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, _, raw := get(t, test.raw)
			if status != http.StatusOK {
				t.Fatalf("GET /v1/sessions?%.60s: status %d body %.300s, want 200", test.raw, status, raw)
			}
			if ids := followupTester2IDs(t, raw); !slices.Equal(ids, test.ids) {
				t.Fatalf("GET /v1/sessions?%.60s lists %q, want %q", test.raw, ids, test.ids)
			}
		})
	}
}

func TestFollowupTester2NoQueryPanicsTheSessionsRoute(t *testing.T) {
	routes := followupTester2Routes(t)
	keys := []string{"limit", "machine", "subagents", "untitled", "exclude_ids", "ids", "include", "dir", "title", "page_token", "lim%69t", "m%61chine", "", "%ZZ", "x"}
	values := []string{"", "%ZZ", "%", "%3B", "a;b", ";", "1", "0", "-1", "1000", "1001", "99999999999999999999", "true", "false", "TRUE", "alpha-host", "ses_alpha,ses_beta", "unresponsive", "%00", "+", "a%2Cb"}
	var queries []string
	for _, k := range keys {
		for _, v := range values {
			queries = append(queries, k+"="+v, k, k+"="+v+"&"+k+"="+v, "dir=x;"+k+"="+v, k+"="+v+";title=y")
		}
	}
	rng := rand.New(rand.NewPCG(2026, 1231))
	alphabet := []string{"limit", "machine", "subagents", "untitled", "exclude_ids", "ids", "=", "&", ";", "%", "ZZ", "3B", "1", "true", "false", ",", "a", "+", "%25", "\x00", "\xff"}
	for range 3000 {
		var b strings.Builder
		for n := rng.IntN(12); n >= 0; n-- {
			b.WriteString(alphabet[rng.IntN(len(alphabet))])
		}
		queries = append(queries, b.String())
	}
	queries = append(queries, strings.Repeat("&", 9999), strings.Repeat("&", 10000), strings.Repeat(";", 20000),
		"ids="+strings.Repeat("a,", 300), "exclude_ids="+strings.Repeat("a,", 300), "untitled=maybe", "subagents=maybe")
	known := []string{"limit", "machine", "subagents", "untitled", "exclude_ids", "ids"}
	statuses := map[int]int{}
	keyed := map[string]int{}
	for _, raw := range queries {
		status, body := func() (int, []byte) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("followup2-panic GET /v1/sessions?%.120q panicked: %v", raw, p)
				}
			}()
			request := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
			request.URL.RawQuery = raw
			recorder := httptest.NewRecorder()
			routes.ServeHTTP(recorder, request)
			return recorder.Code, recorder.Body.Bytes()
		}()
		statuses[status]++
		switch status {
		case http.StatusOK:
			followupTester2IDs(t, body)
		case http.StatusBadRequest:
			var answer map[string]json.RawMessage
			if err := json.Unmarshal(body, &answer); err != nil || len(answer["error"]) <= 2 {
				t.Errorf("GET /v1/sessions?%.120q: 400 body %.300s is no JSON error (%v)", raw, body, err)
				continue
			}
			expectedRaw, has := answer["expected"]
			if !has {
				keyed[""]++
				continue
			}
			var expected []string
			if err := json.Unmarshal(expectedRaw, &expected); err != nil || len(expected) != 1 || !slices.Contains(known, expected[0]) {
				t.Errorf("GET /v1/sessions?%.120q: 400 expected %s, want one known key", raw, expectedRaw)
				continue
			}
			keyed[expected[0]]++
		default:
			t.Errorf("GET /v1/sessions?%.120q: status %d body %.300s, want 200 or 400", raw, status, body)
		}
	}
	t.Logf("followup2-sweep %d queries, statuses %v, refusals by key %v", len(queries), statuses, keyed)
	if statuses[http.StatusOK] == 0 || statuses[http.StatusBadRequest] == 0 || keyed[""] == 0 {
		t.Errorf("followup2-sweep reached no answer of some kind: statuses %v, keys %v", statuses, keyed)
	}
}

func TestFollowupTester2LegacySessionBytes(t *testing.T) {
	routes := followupTester2Routes(t)
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	ids := make([]string, 201)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_%d", i)
	}
	for _, test := range []struct{ name, raw string }{
		{"default", ""},
		{"include", "include=unresponsive"},
		{"include_other", "include=other,unresponsive"},
		{"select", "ids=ses_beta,ses_alpha&dir=%2Ffixture%2Fa%2Bb&title=Al"},
		{"ids_empty", "ids="},
		{"ids_one", "ids=ses_alpha"},
		{"ids_unresponsive", "ids=ses_old,ses_alpha&include=unresponsive"},
		{"dir", "dir=fixture"},
		{"title", "title=Beta"},
		{"title_bad_escape", "title=%ZZ&dir=fixture"},
		{"semicolon_dir", "dir=a;b&title=Al"},
		{"unknown_keys", "page_token=abc&cursor=x&foo=bar"},
		{"ids_twice", "ids=ses_alpha&ids=ses_beta"},
		{"ids_201", "ids=" + strings.Join(ids, ",")},
		{"dir_twice", "dir=fixture&dir=zzz"},
	} {
		response, err := server.Client().Get(server.URL + "/v1/sessions?" + test.raw)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("followup2-body %s status=%d ctype=%q total=%q link=%q body=%x", test.name, response.StatusCode,
			response.Header.Get("Content-Type"), response.Header.Values("Envoy-Total"), response.Header.Values("Link"), raw)
	}
}
