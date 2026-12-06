package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

type privacyCapturedAnswer struct {
	Status int             `json:"status"`
	Code   string          `json:"code"`
	Body   json.RawMessage `json:"body"`
}

var privacyFixtureTimestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)`)

// normalizePrivacyFixture gives each distinct instant of one answer a fixed RFC 3339 value,
// 2026-01-01 plus its chronological rank in microseconds. It ranks parsed instants, not strings:
// the same instant in two wire formats stays one value, and a trimmed fraction cannot sort out of
// time order. This runs on captured bytes only, never on the server's clock or stored rows.
func normalizePrivacyFixture(t *testing.T, body []byte) []byte {
	t.Helper()
	parsed := map[string]time.Time{}
	instants := []time.Time{}
	for _, value := range privacyFixtureTimestamp.FindAllString(string(body), -1) {
		instant, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			t.Fatalf("captured timestamp %q: %v", value, err)
		}
		parsed[value] = instant
		instants = append(instants, instant)
	}
	slices.SortFunc(instants, time.Time.Compare)
	instants = slices.CompactFunc(instants, time.Time.Equal)
	return privacyFixtureTimestamp.ReplaceAllFunc(body, func(value []byte) []byte {
		rank, _ := slices.BinarySearchFunc(instants, parsed[string(value)], time.Time.Compare)
		return []byte(time.Date(2026, 1, 1, 0, 0, 0, rank*1000, time.UTC).Format("2006-01-02T15:04:05.000000000Z"))
	})
}

func TestPrivacyFixtureTimestampsPreserveInstantsAndOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, input, want string }{
		{
			"sameInstantInDifferentFormats",
			`{"request":"2026-12-06T13:20:15.1234Z","error":"2026-12-06T13:20:15.123400000Z"}`,
			`{"request":"2026-01-01T00:00:00.000000000Z","error":"2026-01-01T00:00:00.000000000Z"}`,
		},
		{
			"fractionPrefixStillOrdersByTime",
			`{"earlier":"2026-12-06T13:20:15.1Z","later":"2026-12-06T13:20:15.11Z"}`,
			`{"earlier":"2026-01-01T00:00:00.000000000Z","later":"2026-01-01T00:00:00.000001000Z"}`,
		},
		{
			"equivalentOffsets",
			`{"utc":"2026-12-06T13:20:15Z","offset":"2026-12-06T14:20:15+01:00"}`,
			`{"utc":"2026-01-01T00:00:00.000000000Z","offset":"2026-01-01T00:00:00.000000000Z"}`,
		},
		{"noTimestamp", `{"repository":"example/joined","count":0}`, `{"repository":"example/joined","count":0}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := string(normalizePrivacyFixture(t, []byte(row.input))); got != row.want {
				t.Fatalf("normalized capture = %s; want %s", got, row.want)
			}
		})
	}
}

func requirePrivacyFixture(t *testing.T, directory, name string, status int, body []byte) {
	t.Helper()
	var code struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &code); err != nil {
		t.Fatalf("capture %s: %v: %s", name, err, body)
	}
	answer, err := json.MarshalIndent(privacyCapturedAnswer{Status: status, Code: code.Code, Body: normalizePrivacyFixture(t, body)}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	answer = append(answer, '\n')
	path := filepath.Join("..", "..", "..", "..", "contracts", "fixtures", directory, name+".json")
	if *updateFixtures {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, answer, 0644); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(expected, answer) {
		t.Fatalf("real route changed fixture %s\nwant %s\ngot %s", path, expected, answer)
	}
}

type withoutPrivacyRoutesMux struct{ *http.ServeMux }

func (m withoutPrivacyRoutesMux) Handle(pattern string, handler http.Handler) {
	if !strings.Contains(pattern, "/privacy") {
		m.ServeMux.Handle(pattern, handler)
	}
}
func (m withoutPrivacyRoutesMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(handler))
}

//ci:reads packages/contracts/fixtures/dispatch-privacy/*
//ci:reads packages/contracts/fixtures/dispatch-privacy-confirm/*
//ci:reads packages/contracts/fixtures/dispatch-privacy-scheduler/*
//ci:reads packages/contracts/fixtures/dispatch-privacy-ci-exchange/*
//ci:reads packages/contracts/fixtures/dispatch-privacy-relay/*
func TestThePrivacyAnswerIsTheFixture(t *testing.T) {
	t.Parallel()
	r := newPrivacyRouteRig(t, func(c *privacyRigConfig) { c.daemon = true })
	r.defaultRepository("example/privacy-fixture")
	capture := func(directory, name, method, path, who string, body any, status int) {
		t.Helper()
		answer := r.expect(method, path, who, body, status, "")
		requirePrivacyFixture(t, directory, name, status, answer)
	}
	privacyPath := "/api/v2/projects/" + r.key + "/privacy"
	capture("dispatch-privacy", "public", "GET", privacyPath, "alice", nil, 200)
	since := r.close()
	capture("dispatch-privacy", "closing", "GET", privacyPath, "alice", nil, 200)
	confirmPath := privacyPath + "/confirmations/"
	capture("dispatch-privacy-confirm", "accepted", "PUT", confirmPath+"daemon", "daemon", map[string]any{"closing_since": since}, 200)
	capture("dispatch-privacy-confirm", "stale", "PUT", confirmPath+"daemon", "daemon", map[string]any{"closing_since": since.Add(-time.Second)}, 409)
	capture("dispatch-privacy-confirm", "refused", "PUT", confirmPath+"daemon", "session-watch", map[string]any{"closing_since": since}, 403)
	capture("dispatch-privacy-scheduler", "scheduler-accepted", "PUT", confirmPath+"scheduler", "scheduler", map[string]any{"closing_since": since, "resources": 0}, 200)
	capture("dispatch-privacy-scheduler", "scheduler-no-count", "PUT", confirmPath+"scheduler", "scheduler", map[string]any{"closing_since": since}, 400)
	capture("dispatch-privacy-ci-exchange", "accepted", "PUT", confirmPath+"ci-exchange", "ci-exchange", r.proof("ci-exchange", since), 200)
	capture("dispatch-privacy-ci-exchange", "repositories-changed", "PUT", confirmPath+"ci-exchange", "ci-exchange", map[string]any{"closing_since": since, "repositories": []string{}}, 409)
	pending := r.join("example/pending-fixture")
	ready := r.join("example/ready-fixture")
	r.ready(ready)
	if pending.State != "pending" {
		t.Fatal("pending fixture unexpectedly ready")
	}
	if _, err := r.database.Pool.Exec(t.Context(), `insert into project_repository_admissions(project_key,repository,repository_id,admitted_via) values($1,'example/reused-fixture',810201,'join'),($1,'example/reused-fixture',810202,'join')`, r.key); err != nil {
		t.Fatal(err)
	}
	capture("dispatch-privacy", "closing-with-joins", "GET", privacyPath, "alice", nil, 200)
	r.confirmExcept(since)
	r.ageFloor()
	r.completeCode("")
	capture("dispatch-privacy", "private", "GET", privacyPath, "alice", nil, 200)
	capture("dispatch-privacy", "hidden", "GET", privacyPath, "bob", nil, 404)
	capture("dispatch-privacy", "missing", "GET", "/api/v2/projects/MISSING/privacy", "alice", nil, 404)
	r.public()
	returned := r.privacy("alice")
	returnPath := privacyPath + "/return-confirmations/"
	capture("dispatch-privacy-confirm", "return-accepted", "PUT", returnPath+"daemon", "daemon", map[string]any{"public_since": returned.PublicSince}, 200)
	capture("dispatch-privacy-confirm", "return-stale", "PUT", returnPath+"daemon", "daemon", map[string]any{"public_since": returned.PublicSince.Add(-time.Second)}, 409)
	r.expect("PUT", returnPath+"store-fence", "store-fence", map[string]any{"public_since": returned.PublicSince}, 200, "")
	capture("dispatch-privacy", "returned", "GET", privacyPath, "alice", nil, 200)
	legacyMux := withoutPrivacyRoutesMux{http.NewServeMux()}
	legacy := register(legacyMux, t.Context(), r.server.deps)
	t.Cleanup(func() { waitBackgroundOf(t, legacy) })
	legacyMux.ServeMux.HandleFunc("/", WriteNoRoute)
	legacyHTTP := httptest.NewServer(legacyMux)
	defer legacyHTTP.Close()
	response, err := http.Get(legacyHTTP.URL + privacyPath)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 404 {
		t.Fatalf("router without privacy rows = %d", response.StatusCode)
	}
	requirePrivacyFixture(t, "dispatch-privacy", "no-route", response.StatusCode, body)
	r.server.deps.Store.Pool.Close()
	capture("dispatch-privacy", "unavailable", "GET", privacyPath, "alice", nil, 503)
	captureRelayPrivacyFixtures(t)
}

func captureRelayPrivacyFixtures(t *testing.T) {
	t.Helper()
	r := repositoryJoinRig(t)
	r.defaultRepository("example/relay-fixture")
	since := r.close()
	path := "/api/v2/projects/" + r.key + "/privacy/confirmations/lane-writes-h"
	capture := func(name, method, path, who string, body any, status int) {
		t.Helper()
		answer := r.expect(method, path, who, body, status, "")
		requirePrivacyFixture(t, "dispatch-privacy-relay", name, status, answer)
	}
	proof := r.proof("lane-writes-h", since)
	capture("closing-confirmation-200", "PUT", path, "lane-writes-h", proof, 200)
	capture("privacy-closing", "GET", "/api/v2/projects/"+r.key+"/privacy", "lane-writes-h", nil, 200)
	capture("closing-confirmation-400-no-count", "PUT", path, "lane-writes-h", map[string]any{"closing_since": since, "repositories": []string{"example/relay-fixture"}}, 400)
	capture("closing-confirmation-400-no-repositories", "PUT", path, "lane-writes-h", map[string]any{"closing_since": since, "resources": 0}, 400)
	capture("closing-confirmation-403", "PUT", path, "session-watch", proof, 403)
	capture("closing-confirmation-404", "PUT", "/api/v2/projects/MISSING/privacy/confirmations/lane-writes-h", "lane-writes-h", proof, 404)
	stale := r.proof("lane-writes-h", since.Add(-time.Second))
	capture("closing-confirmation-409-stale", "PUT", path, "lane-writes-h", stale, 409)
	capture("closing-confirmation-409-repositories", "PUT", path, "lane-writes-h", map[string]any{"closing_since": since, "repositories": []string{}, "resources": 0}, 409)
	r.database.Pool.Close()
	capture("closing-confirmation-503", "PUT", path, "lane-writes-h", proof, 503)
}
