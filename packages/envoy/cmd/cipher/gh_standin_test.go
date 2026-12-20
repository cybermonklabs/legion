// packages/envoy/cmd/cipher/gh_standin_test.go
//
// ghStandIn, the broker the agent-secrets gh tests run against (gh_test.go and the files beside
// it): it grants each request at once and releases every name behind the airlock, with a
// placeholder of its own, and records each call and each ask.
package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// ghTestProxyHost is the airlock proxy the stand-in names in each release.
const ghTestProxyHost = "airlock.gh-test.example:3128"

// ghTestBoundHosts are the hosts each routed profile's airlock entry binds.
var ghTestBoundHosts = []string{"api.github.com", "github.com", "uploads.github.com"}

// ghStandIn is the broker of these tests. It grants each POST /v1/requests at once, with grant
// grant-<n> of request req-<n>, its lifetime the one the request signed, and its end that lifetime
// from now or the next of lifetimes where a test set one; it refuses a successor of a grant it does
// not hold live NOT_FOUND, as the broker does. Each grant's release holds every name behind the
// airlock, each with a placeholder of its own, and the proxy password is the placeholder of the
// first name in sorted order (requests.proxyPassword). It records each call and each ask.
type ghStandIn struct {
	srv *httptest.Server

	mu        sync.Mutex
	proxyURL  string
	caPEM     string
	asks      []ghAsk
	calls     []string
	grants    map[string]*ghGrant
	lifetimes []time.Duration
	askDelay  time.Duration
	// successorAnswer is how the stand-in answers every successor ask: "" grants it,
	// ghSuccessorNotLater refuses it as a broker whose policy caps the grant's lifetime does,
	// ghSuccessorError fails it (500), and ghSuccessorPending leaves it waiting for a person.
	successorAnswer string
	// noPassword and noHosts take the proxy password, or every name's bound hosts, out of each
	// release.
	noPassword, noHosts bool
	// dormant are the enrollments whose grants the broker no longer lists as theirs, as a
	// dormant enrollment's are: its grants stay unrevoked, and the airlock refuses each call
	// under them.
	dormant map[string]bool
}

// The stand-in's answers to a successor ask, beside granting it (ghStandIn.successorAnswer).
const (
	ghSuccessorNotLater = "SUCCESSOR_NOT_LATER"
	ghSuccessorError    = "a broker error"
	ghSuccessorPending  = "a successor waiting for a person"
)

// ghAsk is one POST /v1/requests as the stand-in read it.
type ghAsk struct {
	names, locations []string
	lifetime         *int
	replaces         *string
}

// ghGrant is one grant the stand-in made.
type ghGrant struct {
	request, password string
	names, locations  []string
	expires           time.Time
	revoked           bool
	// enrollment is the session the grant was made for, as the ask's proof named it.
	enrollment string
}

func newGhStandIn(t *testing.T) *ghStandIn {
	t.Helper()
	s := &ghStandIn{proxyURL: "http://" + ghTestProxyHost, caPEM: testAirlockCertificate, grants: map[string]*ghGrant{}, dormant: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/requests", s.ask)
	mux.HandleFunc("GET /v1/requests/{id}", s.status)
	mux.HandleFunc("POST /v1/grants/{id}/values", s.values)
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, fakeSettings) })
	mux.HandleFunc("GET /v1/enrollments/self", s.self)
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	s.srv.Start()
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the stand-in's address, which a call names as AGENT_SECRETS_URL.
func (s *ghStandIn) URL() string { return s.srv.URL }

// ghPlaceholderOf is the placeholder grant number n holds for name.
func ghPlaceholderOf(n int, name string) string {
	return cipheraddr.PlaceholderPrefix + "gh-test-grant-" + strconv.Itoa(n) + "-" + strings.ToLower(name)
}

func (s *ghStandIn) ask(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Request  string  `json:"request"`
		Replaces *string `json:"replaces"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	object, err := record.VerifyRequestObject(body.Request, s.srv.URL, time.Minute, time.Now())
	if err != nil || len(object.Details) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var names []string
	secrets := []map[string]string{}
	for _, detail := range object.Details {
		names = append(names, detail.Identifier)
		secrets = append(secrets, map[string]string{"name": detail.Identifier, "decision": "automatic"})
	}
	s.mu.Lock()
	delay := s.askDelay
	s.mu.Unlock()
	time.Sleep(delay)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks = append(s.asks, ghAsk{names: names, locations: object.Details[0].Locations, lifetime: object.LifetimeSeconds, replaces: body.Replaces})
	if body.Replaces != nil && s.successorAnswer != "" {
		w.Header().Set("Content-Type", "application/json")
		switch s.successorAnswer {
		case ghSuccessorNotLater:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"SUCCESSOR_NOT_LATER","error":"no successor would end later than the grant it replaces"}`))
		case ghSuccessorError:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"INTERNAL","error":"the stand-in failed"}`))
		default:
			writeJSON(w, map[string]any{
				"request_id": "req-pending-" + strconv.Itoa(len(s.asks)), "state": "pending", "secrets": secrets, "grant_id": nil,
				"record_id": nil, "approver": nil, "lifetime_seconds": object.LifetimeSeconds,
			})
		}
		return
	}
	if body.Replaces != nil {
		if replaced := s.grants[*body.Replaces]; replaced == nil || replaced.revoked || !replaced.expires.After(time.Now()) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no such grant"}`))
			return
		}
	}
	n := len(s.grants) + 1
	lifetime := 12 * time.Hour
	if object.LifetimeSeconds != nil {
		lifetime = time.Duration(*object.LifetimeSeconds) * time.Second
	}
	if len(s.lifetimes) > 0 {
		lifetime, s.lifetimes = s.lifetimes[0], s.lifetimes[1:]
	}
	sorted := slices.Sorted(slices.Values(names))
	id, request := "grant-"+strconv.Itoa(n), "req-"+strconv.Itoa(n)
	s.grants[id] = &ghGrant{request: request, password: ghPlaceholderOf(n, sorted[0]), names: sorted, locations: object.Details[0].Locations, expires: time.Now().Add(lifetime), enrollment: askingEnrollment(r)}
	writeJSON(w, map[string]any{
		"request_id": request, "state": "granted", "secrets": secrets, "grant_id": id,
		"record_id": nil, "approver": nil, "lifetime_seconds": object.LifetimeSeconds,
	})
}

// askingEnrollment is the enrollment the call's proof names (its eid claim), read without
// verifying the signature and without failing the test for a call that carries none: the stand-in
// verifies no proof, and this is how it tells one session from another.
func askingEnrollment(r *http.Request) string {
	parts := strings.Split(r.Header.Get("Proof"), ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		EnrollmentID string `json:"eid"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.EnrollmentID
}

// self answers GET /v1/enrollments/self with the caller's own live grants: every grant this
// enrollment holds that is neither revoked nor ended, and none at all while the enrollment is
// dormant, as a broker answers one whose enrollment has ended.
func (s *ghStandIn) self(w http.ResponseWriter, r *http.Request) {
	enrollment := askingEnrollment(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	grants := []map[string]any{}
	if !s.dormant[enrollment] {
		for id, grant := range s.grants {
			if grant.enrollment == enrollment && !grant.revoked && grant.expires.After(time.Now()) {
				grants = append(grants, map[string]any{"grant_id": id, "request_id": grant.request, "approver": nil, "expires_at": grant.expires})
			}
		}
	}
	writeJSON(w, map[string]any{
		"enrollment_id": enrollment, "kind": "session", "operator": nil,
		"lease_expires_at": time.Now().Add(time.Hour), "grants": grants, "projects": []string{},
	})
}

func (s *ghStandIn) status(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, grant := range s.grants {
		if grant.request != r.PathValue("id") {
			continue
		}
		var live any
		if !grant.revoked {
			live = id
		}
		writeJSON(w, map[string]any{"state": "granted", "grant_id": live, "record_id": nil, "approver": nil, "decided_at": nil, "decision": nil})
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (s *ghStandIn) values(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	grant := s.grants[id]
	if grant == nil || grant.revoked {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no such grant"}`))
		return
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "grant-"))
	hosts, password := ghTestBoundHosts, grant.password
	if s.noHosts {
		hosts = nil
	}
	if s.noPassword {
		password = ""
	}
	names := map[string]any{}
	for _, name := range grant.names {
		placeholder := ghPlaceholderOf(n, name)
		names[name] = map[string]any{"value": placeholder, "slots": map[string]string{"value": placeholder}, "hosts": hosts}
	}
	writeJSON(w, map[string]any{
		"values": map[string]string{}, "expires_at": grant.expires, "locations": grant.locations,
		"airlock": map[string]any{"proxy_url": s.proxyURL, "ca_certificate": s.caPEM, "proxy_password": password, "names": names},
	})
}

// revoke ends grant id, as a person or the broker ending it does.
func (s *ghStandIn) revoke(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grants[id].revoked = true
}

// set runs change on s under its lock, which each handler reads s's settings under: the server
// takes calls from newGhStandIn on, so a test sets them through set.
func (s *ghStandIn) set(change func(s *ghStandIn)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// passwordOf is the proxy password of grant id: the placeholder the step gives gh as GH_TOKEN.
func (s *ghStandIn) passwordOf(t *testing.T, id string) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	grant := s.grants[id]
	if grant == nil {
		t.Fatalf("the stand-in made no grant %s", id)
	}
	return grant.password
}

// recorded is every ask and every call the stand-in took so far.
func (s *ghStandIn) recorded() ([]ghAsk, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asks), slices.Clone(s.calls)
}

// asksOnly is the asks the stand-in took, failing t unless it took n.
func (s *ghStandIn) asksOnly(t *testing.T, n int) []ghAsk {
	t.Helper()
	asks, calls := s.recorded()
	if len(asks) != n {
		t.Fatalf("the broker took %d asks (calls %q), want %d", len(asks), calls, n)
	}
	return asks
}
