// Package accountsessiontest stands in for what an account session at the broker
// (cipherclient.AccountSession) reaches: the metadata server and IAM Credentials that mint the
// account's identity token, the broker's exchange, enrollment, renewal, request, cancel and release
// routes, the airlock proxy, and GitHub's repository read. Each stand checks what the real one
// checks of the calls the session makes, and keeps what it was asked, so a test reads which
// session asked for which profile and which profile's token reached GitHub.
package accountsessiontest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The names a rig answers with.
const (
	// Audience is the Google exchange audience the broker stand names.
	Audience = "dispatch-test-exchange-audience"
	// WriterService is the service the broker stand maps the rig's account to, as the broker's
	// BROKER_VM_SERVICES does.
	WriterService = "dispatch-writer"
	// metadataBearer is the access token the metadata stand answers for this pod.
	metadataBearer = "metadata-access-bearer"
	// metadataHostVar is the variable internal/googleidentity reads the metadata server's host from.
	metadataHostVar = "GCE_METADATA_HOST"
)

const (
	// leaseLength is how long an enrollment or a renewal extends a session's lease.
	leaseLength = 15 * time.Minute
	// credentialLife is how long a traded credential lives: as long as the Google identity token
	// it was traded for.
	credentialLife = time.Hour
)

// Request is one POST /v1/requests the broker stand took: the profiles its signed object names,
// the service of the session that signed it, that session's enrollment, and whether that session
// cancelled it while the broker held it for an approver (Hold).
type Request struct {
	Profiles   []string
	Service    string
	Enrollment string
	Cancelled  bool
}

// Seen is one request the proxy stand carried: its method, host and path, and the profile whose
// placeholder it carried, which the proxy swapped for that profile's token.
type Seen struct {
	Method, Host, Path, Profile string
}

// Tunnel is one CONNECT the proxy stand opened: the host it names, and the profile of the grant
// whose password admitted it, whose placeholder each request inside it must carry.
type Tunnel struct {
	Host, Profile string
}

// Read is one GET /repos/{owner}/{name} the GitHub stand answered, with the profile whose token it
// carried.
type Read struct {
	Repo, Profile string
}

// Rig is every stand, wired to one another. Its IAM stand mints a token that names the account and
// the audience it was minted for, which the broker stand reads back as that account's.
type Rig struct {
	// BrokerURL, ProxyURL and IAMURL are the stands' addresses; CAFile is the airlock authority's
	// certificate, which the proxy's certificate for every host chains to. MetadataHost is the
	// metadata stand's host and port, a client's GCE_METADATA_HOST.
	BrokerURL, ProxyURL, IAMURL, CAFile, MetadataHost string

	t        testing.TB
	ca       *x509.Certificate
	caKey    *ecdsa.PrivateKey
	caPEM    string
	upstream map[string]http.Handler

	mu           sync.Mutex
	services     map[string]string
	refused      map[string]string
	holds        map[string]bool
	lifetimes    map[string]time.Duration
	pending      map[string]bool
	credentials  map[string]*credential
	credentialOf map[string]string
	enrollments  map[string]*enrollment
	grants       map[string]*grant
	requests     []Request
	requestIDs   map[string]int
	seen         []Seen
	tunnels      []Tunnel
	reads        []Read
	trades       int
	stall        chan struct{}
	stalled      chan struct{}
}

// credential is a launcher credential a trade minted: the key it is bound to, the service of the
// account it was traded for, and when it ends, as the Google identity token traded for it does.
type credential struct {
	thumbprint, service string
	expires             time.Time
}

// enrollment is a session's key enrolled under a credential for a runtime. Its lease is what
// enrollment and renewal answer; live is what ends it (EndSessions), and its credential ending
// does not.
type enrollment struct {
	thumbprint, service, credential, runtime string
	lease                                    time.Time
	live                                     bool
}

// grant is a granted request of one profile: expires is when it ends, zero for when its session
// does.
type grant struct {
	id, profile, placeholder, token, enrollment string
	expires                                     time.Time
}

// NewRig serves every stand until the test ends and points GCE_METADATA_HOST at its metadata
// stand for the test's length (t.Setenv), so a test that calls it never calls t.Parallel. The
// broker maps account to WriterService.
func NewRig(t testing.TB, account string) *Rig {
	t.Helper()
	r := NewProcessRig(t, account)
	t.Setenv(metadataHostVar, r.MetadataHost)
	return r
}

// NewProcessRig is NewRig for a client that runs in a process of its own, which is handed
// GCE_METADATA_HOST=MetadataHost: it sets no variable of the test's, so a parallel test may call it.
func NewProcessRig(t testing.TB, account string) *Rig {
	t.Helper()
	r := &Rig{
		t:            t,
		upstream:     map[string]http.Handler{},
		services:     map[string]string{account: WriterService},
		refused:      map[string]string{},
		holds:        map[string]bool{},
		lifetimes:    map[string]time.Duration{},
		pending:      map[string]bool{},
		requestIDs:   map[string]int{},
		credentials:  map[string]*credential{},
		credentialOf: map[string]string{},
		enrollments:  map[string]*enrollment{},
		grants:       map[string]*grant{},
	}
	r.makeAuthority()
	metadata := httptest.NewServer(http.HandlerFunc(r.serveMetadata))
	testcleanup.Add(t, metadata.Close)
	iam := httptest.NewServer(http.HandlerFunc(r.serveIAM))
	testcleanup.Add(t, iam.Close)
	broker := httptest.NewServer(http.HandlerFunc(r.serveBroker))
	testcleanup.Add(t, broker.Close)
	proxy := httptest.NewServer(http.HandlerFunc(r.serveProxy))
	testcleanup.Add(t, proxy.Close)
	r.IAMURL, r.BrokerURL, r.ProxyURL = iam.URL, broker.URL, proxy.URL
	r.MetadataHost = strings.TrimPrefix(metadata.URL, "http://")
	return r
}

// Upstream makes the proxy carry each request for host to handler, after its swap: host is the
// name a CONNECT opens a tunnel to, or the host and port of a plain-HTTP origin.
func (r *Rig) Upstream(host string, handler http.Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upstream[host] = handler
}

// GitHub makes the proxy carry host's requests to a stand of GitHub's repository read: GET
// /repos/{owner}/{name} answers 200 to a token the broker stand issued, and 401 to any other.
func (r *Rig) GitHub(host string) {
	r.Upstream(host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		repo, ok := strings.CutPrefix(req.URL.Path, "/repos/")
		token, bearer := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		profile := r.TokenProfile(token)
		if req.Method != http.MethodGet || !ok || !bearer || profile == "" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		r.mu.Lock()
		r.reads = append(r.reads, Read{Repo: repo, Profile: profile})
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"full_name": repo})
	}))
}

// MapAccount makes the broker map account to service, "" to list it under none.
func (r *Rig) MapAccount(account, service string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if service == "" {
		delete(r.services, account)
		return
	}
	r.services[account] = service
}

// Refuse makes the broker deny every later request of profile, naming rule as its reason.
func (r *Rig) Refuse(profile, rule string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refused[profile] = rule
}

// Hold makes the broker hold every later request of profile for an approver, as it holds one whose
// rule names a person to decide it.
func (r *Rig) Hold(profile string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holds[profile] = true
}

// GrantLifetime makes every later grant of profile end lifetime after the broker grants it, and
// its release name that end as its expires_at.
func (r *Rig) GrantLifetime(profile string, lifetime time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lifetimes[profile] = lifetime
}

// StallTrades makes every later exchange wait, once the broker has taken it, until resume is
// called: taken receives as each one is taken, so a test knows a call is held inside it. The rig
// resumes them as the test ends, before it stops its stands.
func (r *Rig) StallTrades() (taken <-chan struct{}, resume func()) {
	stall, stalled := make(chan struct{}), make(chan struct{}, 16)
	r.mu.Lock()
	r.stall, r.stalled = stall, stalled
	r.mu.Unlock()
	var once sync.Once
	resume = func() {
		once.Do(func() {
			r.mu.Lock()
			r.stall, r.stalled = nil, nil
			r.mu.Unlock()
			close(stall)
		})
	}
	testcleanup.Add(r.t, resume)
	return stalled, resume
}

// EndSessions ends every session the broker holds, as a lapsed lease ends one.
func (r *Rig) EndSessions() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.enrollments {
		e.live = false
	}
}

// ExpireCredential ends every credential of account, now, as the expiry of the Google identity
// token each was traded for ends it. Each session such a credential enrolled stays live until its
// lease lapses, but its renewal is refused ENROLLMENT_NOT_LIVE.
func (r *Rig) ExpireCredential(account string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for subject, id := range r.credentialOf {
		if strings.HasPrefix(subject, account+"#") {
			r.credentials[id].expires = time.Now()
		}
	}
}

// Requests is every request the broker took, in order, as a copy.
func (r *Rig) Requests() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

// Seen is every request the proxy carried, in order, as a copy.
func (r *Rig) Seen() []Seen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

// Tunnels is every tunnel the proxy opened, in order, as a copy.
func (r *Rig) Tunnels() []Tunnel {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.tunnels)
}

// Reads is every repository read the GitHub stand answered, in order, as a copy.
func (r *Rig) Reads() []Read {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads)
}

// Trades is how many exchanges the broker took.
func (r *Rig) Trades() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.trades
}

// TokenProfile is the profile whose token the broker issued as token, "" for none.
func (r *Rig) TokenProfile(token string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, g := range r.grants {
		if token != "" && g.token == token {
			return g.profile
		}
	}
	return ""
}

// PlaceholderProfile is the profile of the grant whose placeholder is placeholder, "" for none.
func (r *Rig) PlaceholderProfile(placeholder string) string {
	if g := r.placeholderGrant(placeholder); g != nil {
		return g.profile
	}
	return ""
}

// placeholderGrant is the grant whose placeholder is placeholder, nil for none.
func (r *Rig) placeholderGrant(placeholder string) *grant {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, g := range r.grants {
		if placeholder != "" && g.placeholder == placeholder {
			copied := *g
			return &copied
		}
	}
	return nil
}

func (r *Rig) serveMetadata(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Metadata-Flavor", "Google")
	if req.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/token" || req.Header.Get("Metadata-Flavor") != "Google" {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": metadataBearer, "expires_in": 3600, "token_type": "Bearer"})
}

// serveIAM is generateIdToken: a token naming the account and the audience, minted only for this
// pod's own access token.
func (r *Rig) serveIAM(w http.ResponseWriter, req *http.Request) {
	rest, _ := strings.CutPrefix(req.URL.Path, "/v1/projects/-/serviceAccounts/")
	account, ok := strings.CutSuffix(rest, ":generateIdToken")
	var body struct {
		Audience     string `json:"audience"`
		IncludeEmail bool   `json:"includeEmail"`
	}
	if !ok || req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer "+metadataBearer ||
		json.NewDecoder(req.Body).Decode(&body) != nil || body.Audience == "" || !body.IncludeEmail {
		http.Error(w, `{"error":{"message":"refused"}}`, http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": "google-id." + account + "." + body.Audience})
}

func (r *Rig) serveBroker(w http.ResponseWriter, req *http.Request) {
	switch path := req.URL.Path; {
	case req.Method == http.MethodGet && path == "/v1/settings":
		writeJSON(w, http.StatusOK, map[string]string{"google_exchange_audience": Audience})
	case req.Method == http.MethodPost && path == "/v1/oauth/token":
		r.serveTrade(w, req)
	case req.Method == http.MethodPost && path == "/v1/enrollments":
		r.serveEnroll(w, req)
	case req.Method == http.MethodPost && strings.HasPrefix(path, "/v1/enrollments/") && strings.HasSuffix(path, "/renew"):
		r.serveRenew(w, req)
	case req.Method == http.MethodPost && path == "/v1/requests":
		r.serveRequest(w, req)
	case req.Method == http.MethodPost && strings.HasPrefix(path, "/v1/requests/") && strings.HasSuffix(path, "/cancel"):
		r.serveCancel(w, req)
	case req.Method == http.MethodPost && strings.HasPrefix(path, "/v1/grants/") && strings.HasSuffix(path, "/values"):
		r.serveRelease(w, req)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no such route"})
	}
}

// serveTrade is the exchange of a machine's Google identity token: a DPoP proof of the key the
// credential is bound to, a session name, and a token minted for Audience of a listed account.
// A machine's credential is keyed by its account and the trade's key, as the broker's machine
// subject is: a trade with a new key mints a new credential, and a trade with the same key makes
// its credential live for credentialLife again.
func (r *Rig) serveTrade(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	stall, stalled := r.stall, r.stalled
	r.mu.Unlock()
	if stall != nil {
		select {
		case stalled <- struct{}{}:
		case <-stall:
		}
		select {
		case <-stall:
		case <-req.Context().Done():
			return
		}
	}
	thumbprint, err := dpopThumbprint(req.Header.Get("DPoP"), r.BrokerURL+"/v1/oauth/token")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_dpop_proof", "error_description": err.Error()})
		return
	}
	if err := req.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	subject, _ := strings.CutPrefix(req.PostForm.Get("subject_token"), "google-id.")
	account, forAudience := strings.CutSuffix(subject, "."+Audience)
	r.mu.Lock()
	service, listed := r.services[account]
	r.mu.Unlock()
	switch {
	case req.PostForm.Get("subject_token_type") != oauthwire.SubjectTokenTypeGoogle || !forAudience:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "not a Google identity token for the exchange audience"})
		return
	case !listed:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "no entry lists the Google account " + account})
		return
	case req.PostForm.Get(oauthwire.FormSession) == "":
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": account + " is listed with no session of its own, so the request names one"})
		return
	}
	r.mu.Lock()
	r.trades++
	machine := account + "#" + thumbprint
	id, traded := r.credentialOf[machine]
	if !traded {
		id = fmt.Sprintf("credential-%d", len(r.credentialOf)+1)
		r.credentialOf[machine] = id
	}
	r.credentials[id] = &credential{thumbprint: thumbprint, service: service, expires: time.Now().Add(credentialLife)}
	r.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": randomText(), "token_type": "DPoP", "expires_in": 900, "credential_id": id,
		"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
	})
}

// serveEnroll enrolls the key a launcher proof of a live credential names, for the runtime the
// body names, under that credential's service. A runtime the credential already holds a live
// enrollment for gets that enrollment back for the same key, and is refused 409 ALREADY_ENROLLED
// for another.
func (r *Rig) serveEnroll(w http.ResponseWriter, req *http.Request) {
	verifier := proof.Verifier{Skew: time.Minute, Replay: fresh, LookupLauncher: func(_ context.Context, id string) (string, bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		c, ok := r.credentials[id]
		if !ok {
			return "", false, nil
		}
		return c.thumbprint, time.Now().Before(c.expires), nil
	}}
	subject, err := verifier.Verify(req.Context(), req.Header.Get("Proof"), req.Method, r.BrokerURL+req.URL.Path, time.Now())
	if err != nil || subject.LauncherID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "PROOF_INVALID", "error": "proof invalid"})
		return
	}
	var body struct {
		Kind       string `json:"kind"`
		RuntimeID  string `json:"runtime_id"`
		Thumbprint string `json:"thumbprint"`
	}
	if json.NewDecoder(req.Body).Decode(&body) != nil || body.Kind != "session" || body.RuntimeID == "" || body.Thumbprint == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "INVALID_REQUEST", "error": "a session enrollment names its runtime and its key"})
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, e := range r.enrollments {
		if !e.live || e.credential != subject.LauncherID || e.runtime != body.RuntimeID {
			continue
		}
		if e.thumbprint != body.Thumbprint {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "ALREADY_ENROLLED", "error": "this runtime is already enrolled and live"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"enrollment_id": id, "lease_expires_at": e.lease})
		return
	}
	id := fmt.Sprintf("enrollment-%d", len(r.enrollments)+1)
	e := &enrollment{
		thumbprint: body.Thumbprint, service: r.credentials[subject.LauncherID].service, credential: subject.LauncherID,
		runtime: body.RuntimeID, lease: time.Now().Add(leaseLength), live: true,
	}
	r.enrollments[id] = e
	writeJSON(w, http.StatusCreated, map[string]any{"enrollment_id": id, "lease_expires_at": e.lease})
}

// serveRenew extends the lease of the enrollment a session proof names. An enrollment that is not
// live, or whose credential has ended though its lease has not, is refused ENROLLMENT_NOT_LIVE,
// which the real renew route alone answers.
func (r *Rig) serveRenew(w http.ResponseWriter, req *http.Request) {
	id, ok := r.verifySession(w, req, "ENROLLMENT_NOT_LIVE", "enrollment is not live")
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.enrollments[id]
	if !time.Now().Before(r.credentials[e.credential].expires) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "the machine login that enrolled this session has ended"})
		return
	}
	e.lease = time.Now().Add(leaseLength)
	writeJSON(w, http.StatusOK, map[string]any{"lease_expires_at": e.lease})
}

// sessionOf is the enrollment a session proof names, answering the refusal itself where there is
// none: PROOF_INVALID, saying "not live" for an enrollment it ended, as every session route but
// renew answers one.
func (r *Rig) sessionOf(w http.ResponseWriter, req *http.Request) (string, bool) {
	return r.verifySession(w, req, "PROOF_INVALID", "proof invalid: not live")
}

// verifySession is the enrollment a session proof names, answering the refusal itself where there
// is none: 401 with notLiveCode and notLiveSaid for an enrollment that is not live, and 401
// PROOF_INVALID for any other proof that fails.
func (r *Rig) verifySession(w http.ResponseWriter, req *http.Request, notLiveCode, notLiveSaid string) (string, bool) {
	verifier := proof.Verifier{Skew: time.Minute, Replay: fresh, Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		e, ok := r.enrollments[id]
		if !ok {
			return proof.Enrollment{}, false, nil
		}
		return proof.Enrollment{Thumbprint: e.thumbprint}, e.live, nil
	}}
	subject, err := verifier.Verify(req.Context(), req.Header.Get("Proof"), req.Method, r.BrokerURL+req.URL.Path, time.Now())
	switch {
	case err != nil && strings.Contains(err.Error(), "not live"):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": notLiveCode, "error": notLiveSaid})
		return "", false
	case err != nil || subject.EnrollmentID == "":
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "PROOF_INVALID", "error": "proof invalid"})
		return "", false
	}
	return subject.EnrollmentID, true
}

// serveRequest grants a request signed by its session's own key, for its own audience, of profiles
// that name the session's service, unless Refuse refused one or Hold holds it for an approver.
func (r *Rig) serveRequest(w http.ResponseWriter, req *http.Request) {
	id, ok := r.sessionOf(w, req)
	if !ok {
		return
	}
	var body struct {
		Request string `json:"request"`
	}
	if json.NewDecoder(req.Body).Decode(&body) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "INVALID_REQUEST", "error": "no body"})
		return
	}
	object, err := record.VerifyRequestObject(body.Request, r.BrokerURL, time.Minute, time.Now())
	r.mu.Lock()
	defer r.mu.Unlock()
	session := r.enrollments[id]
	if err != nil || object.Thumbprint != session.thumbprint {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "INVALID_REQUEST", "error": "the request object is not the session's"})
		return
	}
	profiles := make([]string, len(object.Details))
	for i, detail := range object.Details {
		profiles[i] = detail.Identifier
	}
	r.requests = append(r.requests, Request{Profiles: profiles, Service: session.service, Enrollment: id})
	requestID := fmt.Sprintf("request-%d", len(r.requests))
	r.requestIDs[requestID] = len(r.requests) - 1
	for _, profile := range profiles {
		rule, refused := r.refused[profile]
		if session.service != WriterService {
			rule, refused = "requester-not-listed", true
		}
		if refused {
			writeJSON(w, http.StatusOK, map[string]any{"request_id": requestID, "state": "denied", "detail": profile + ": " + rule})
			return
		}
	}
	if len(profiles) != 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "INVALID_REQUEST", "error": "one profile per request"})
		return
	}
	if r.holds[profiles[0]] {
		r.pending[requestID] = true
		writeJSON(w, http.StatusOK, map[string]any{"request_id": requestID, "state": "pending"})
		return
	}
	g := &grant{id: fmt.Sprintf("grant-%d", len(r.grants)+1), profile: profiles[0], placeholder: "agent-secrets-placeholder-" + randomText(), token: "ghs_" + randomText(), enrollment: id}
	if lifetime, ends := r.lifetimes[g.profile]; ends {
		g.expires = time.Now().Add(lifetime)
	}
	r.grants[g.id] = g
	writeJSON(w, http.StatusOK, map[string]any{"request_id": requestID, "state": "granted", "grant_id": g.id})
}

// serveCancel cancels a request its calling session made, while the broker holds it for an
// approver: a request of another session's is none, and one the broker holds no longer is
// terminal.
func (r *Rig) serveCancel(w http.ResponseWriter, req *http.Request) {
	id, ok := r.sessionOf(w, req)
	if !ok {
		return
	}
	requestID := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1/requests/"), "/cancel")
	r.mu.Lock()
	defer r.mu.Unlock()
	index, made := r.requestIDs[requestID]
	if !made || r.requests[index].Enrollment != id {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no such request"})
		return
	}
	if !r.pending[requestID] {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "REQUEST_TERMINAL", "error": "the request is no longer pending"})
		return
	}
	delete(r.pending, requestID)
	r.requests[index].Cancelled = true
	writeJSON(w, http.StatusOK, map[string]string{"state": "cancelled"})
}

// serveRelease releases a grant of the calling session in the airlock's form alone.
func (r *Rig) serveRelease(w http.ResponseWriter, req *http.Request) {
	id, ok := r.sessionOf(w, req)
	if !ok {
		return
	}
	grantID := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1/grants/"), "/values")
	r.mu.Lock()
	g, held := r.grants[grantID]
	r.mu.Unlock()
	if !held || g.enrollment != id {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no such grant"})
		return
	}
	var expires any
	if !g.expires.IsZero() {
		expires = g.expires
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"values": map[string]string{}, "expires_at": expires,
		"airlock": map[string]any{
			"proxy_url": r.ProxyURL, "ca_certificate": r.caPEM, "proxy_password": g.placeholder,
			"names": map[string]any{g.profile: map[string]any{
				"value": g.placeholder, "slots": map[string]string{"value": g.placeholder},
				"hosts": []string{"api.github.com", "github.com"},
			}},
		},
	})
}

// serveProxy is the airlock proxy: a CONNECT whose Proxy-Authorization password is a live
// placeholder, answered with the authority's certificate for the host it names, and each request
// inside it carried to that host's upstream with the placeholder in its Authorization swapped for
// the grant's token (serveTunnel). A plain-HTTP request in absolute form, which a client sends a
// proxy for an http origin, is carried to that origin's upstream the same way (servePlain). A
// request that carries no placeholder, or another grant's, is refused.
func (r *Rig) serveProxy(w http.ResponseWriter, req *http.Request) {
	password := proxyPassword(req.Header.Get("Proxy-Authorization"))
	tunnel := r.placeholderGrant(password)
	if tunnel != nil && req.Method != http.MethodConnect && req.URL.IsAbs() {
		r.servePlain(w, req, tunnel)
		return
	}
	if req.Method != http.MethodConnect || tunnel == nil {
		w.Header().Set("Proxy-Authenticate", `Basic realm="airlock"`)
		http.Error(w, "this port takes a CONNECT, or an absolute-form request, with a placeholder of a live grant", http.StatusProxyAuthRequired)
		return
	}
	host, _, err := net.SplitHostPort(req.Host)
	if err != nil {
		http.Error(w, "no host and port", http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	upstream := r.upstream[host]
	r.mu.Unlock()
	if upstream == nil {
		http.Error(w, "this proxy carries no request for "+host, http.StatusForbidden)
		return
	}
	conn, buffered, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buffered.Flush() != nil {
		return
	}
	r.mu.Lock()
	r.tunnels = append(r.tunnels, Tunnel{Host: host, Profile: tunnel.profile})
	r.mu.Unlock()
	// The tunnel offers HTTP/2, so a client that would pool an HTTP/2 connection by its host
	// alone, whichever grant opened it, is seen doing so.
	r.serveTunnel(tls.Server(conn, &tls.Config{
		Certificates: []tls.Certificate{r.leaf(host)}, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12,
	}), host, tunnel, upstream)
}

// serveTunnel serves the requests inside one tunnel until the client closes it, over HTTP/2 where
// the client's TLS chose it and HTTP/1.1 otherwise. Each is carried to upstream with g's
// placeholder swapped for g's token; one that carries no placeholder of g is refused.
func (r *Rig) serveTunnel(conn *tls.Conn, host string, g *grant, upstream http.Handler) {
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	closed := make(chan struct{})
	var once sync.Once
	server := &http.Server{
		Protocols: &protocols,
		ErrorLog:  log.New(io.Discard, "", 0),
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed || state == http.StateHijacked {
				once.Do(func() { close(closed) })
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, inner *http.Request) {
			if !r.swap(inner, g) {
				http.Error(w, "the request carries no placeholder of the grant its tunnel opened with", http.StatusForbidden)
				return
			}
			r.mu.Lock()
			r.seen = append(r.seen, Seen{Method: inner.Method, Host: host, Path: inner.URL.Path, Profile: g.profile})
			r.mu.Unlock()
			upstream.ServeHTTP(w, inner)
		}),
	}
	_ = server.Serve(&tunnelListener{conn: conn, closed: closed})
}

// tunnelListener is the listener of one tunnel's connection: Accept answers it once, then waits
// until it closes. Only the one goroutine of http.Server.Serve calls Accept.
type tunnelListener struct {
	conn   net.Conn
	closed <-chan struct{}
	served bool
}

func (l *tunnelListener) Accept() (net.Conn, error) {
	if !l.served {
		l.served = true
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *tunnelListener) Close() error { return nil }

func (l *tunnelListener) Addr() net.Addr { return l.conn.LocalAddr() }

// servePlain carries one plain-HTTP request through the proxy to the upstream of its URL's host
// and port, with g's placeholder in its Authorization swapped for g's token.
func (r *Rig) servePlain(w http.ResponseWriter, req *http.Request, g *grant) {
	r.mu.Lock()
	upstream := r.upstream[req.URL.Host]
	r.mu.Unlock()
	if upstream == nil {
		http.Error(w, "this proxy carries no request for "+req.URL.Host, http.StatusForbidden)
		return
	}
	inner := req.Clone(req.Context())
	inner.Header.Del("Proxy-Authorization")
	inner.RequestURI = req.URL.RequestURI()
	if !r.swap(inner, g) {
		http.Error(w, "the request carries no placeholder of the grant it is admitted with", http.StatusForbidden)
		return
	}
	r.mu.Lock()
	r.seen = append(r.seen, Seen{Method: inner.Method, Host: req.URL.Host, Path: inner.URL.Path, Profile: g.profile})
	r.mu.Unlock()
	upstream.ServeHTTP(w, inner)
}

// swap puts g's token where its placeholder is in req's Authorization: a bearer or token scheme,
// or the password of a Basic credential, as git sends one. It reports false where the header holds
// no placeholder of g.
func (r *Rig) swap(req *http.Request, g *grant) bool {
	value := req.Header.Get("Authorization")
	scheme, credential, ok := strings.Cut(value, " ")
	if !ok {
		return false
	}
	switch strings.ToLower(scheme) {
	case "bearer", "token":
		if credential != g.placeholder {
			return false
		}
		req.Header.Set("Authorization", scheme+" "+g.token)
	case "basic":
		decoded, err := base64.StdEncoding.DecodeString(credential)
		user, password, _ := strings.Cut(string(decoded), ":")
		if err != nil || password != g.placeholder {
			return false
		}
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+g.token)))
	default:
		return false
	}
	return true
}

// proxyPassword is the password of a Basic Proxy-Authorization, "" for none.
func proxyPassword(value string) string {
	scheme, payload, ok := strings.Cut(value, " ")
	if !ok || !strings.EqualFold(scheme, "basic") {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return ""
	}
	_, password, _ := strings.Cut(string(decoded), ":")
	return password
}

// makeAuthority makes the airlock authority and writes its certificate to CAFile.
func (r *Rig) makeAuthority() {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		r.t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "airlock test authority"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		r.t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		r.t.Fatal(err)
	}
	r.ca, r.caKey = cert, key
	r.caPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	r.CAFile = filepath.Join(r.t.TempDir(), "ca.crt")
	if err := os.WriteFile(r.CAFile, []byte(r.caPEM), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// leaf is a certificate for host the authority signed, as the airlock proxy answers each host.
func (r *Rig) leaf(host string) tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, r.ca, &key.PublicKey, r.caKey)
	if err != nil {
		panic(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// dpopThumbprint is the thumbprint of the key a DPoP proof for a POST to target embeds, once the
// proof verifies under that key.
func dpopThumbprint(compact, target string) (string, error) {
	signed, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 || signed.Signatures[0].Protected.JSONWebKey == nil {
		return "", fmt.Errorf("no DPoP proof with an embedded key")
	}
	jwk := signed.Signatures[0].Protected.JSONWebKey
	payload, err := signed.Verify(jwk)
	if err != nil {
		return "", fmt.Errorf("the DPoP proof does not verify under its own key")
	}
	var claims struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.HTM != http.MethodPost || claims.HTU != target {
		return "", fmt.Errorf("the DPoP proof is not for POST %s", target)
	}
	key, ok := jwk.Key.(*ecdsa.PublicKey)
	if !ok {
		return "", fmt.Errorf("the DPoP proof's key is no EC key")
	}
	return proof.Thumbprint(key)
}

func fresh(context.Context, string, time.Time) (bool, error) { return true, nil }

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// randomText is 32 random letters and digits.
func randomText() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	for i, b := range raw {
		raw[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(raw)
}
