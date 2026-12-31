package accountsessiontest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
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
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	Audience        = "dispatch-test-exchange-audience"
	WriterService   = "dispatch-writer"
	WriterAccount   = "example-writer@example-project.iam.gserviceaccount.com"
	metadataBearer  = "metadata-access-bearer"
	metadataHostVar = "GCE_METADATA_HOST"
)

const (
	AWSAudience    = "cipher-aws-test"
	awsIssuer      = "https://00000000-0000-4000-8000-000000000000.tokens.sts.global.api.aws"
	awsSubjectType = "urn:envoy:params:oauth:token-type:aws-identity"
)

const (
	leaseLength    = 15 * time.Minute
	credentialLife = time.Hour
)

type Request struct {
	Profiles   []string
	Service    string
	Enrollment string
	Cancelled  bool
}

type Seen struct {
	Method, Host, Path, Profile string
}

type Tunnel struct {
	Host, Profile string
}

type Read struct {
	Repo, Profile string
}

type Rig struct {
	Account, BrokerURL, ProxyURL, IAMURL, CAFile, MetadataHost string

	t        testing.TB
	ca       *x509.Certificate
	caKey    *ecdsa.PrivateKey
	caPEM    string
	upstream map[string]http.Handler

	mu           sync.Mutex
	services     map[string]string
	refused      map[string]string
	awsRole      string
	awsKey       *rsa.PrivateKey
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
	outages      map[string]func(http.ResponseWriter)
}

type credential struct {
	thumbprint, service string
	expires             time.Time
}

type enrollment struct {
	thumbprint, service, credential, runtime string
	lease                                    time.Time
	live                                     bool
}

type grant struct {
	id, profile, placeholder, token, enrollment string
	expires                                     time.Time
}

func NewRig(t testing.TB, account string) *Rig {
	t.Helper()
	r := NewProcessRig(t, account)
	t.Setenv(metadataHostVar, r.MetadataHost)
	return r
}

func NewProcessRig(t testing.TB, account string) *Rig {
	t.Helper()
	r := &Rig{
		t:            t,
		Account:      account,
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

func NewAWSRoleRig(t testing.TB, role string) *Rig {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	r := NewProcessRig(t, "")
	r.mu.Lock()
	delete(r.services, "")
	r.awsRole, r.awsKey = role, key
	r.mu.Unlock()
	return r
}

func (r *Rig) AWSRoleToken(role string) string {
	r.t.Helper()
	r.mu.Lock()
	key := r.awsKey
	r.mu.Unlock()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	now := time.Now()
	claims := jwt.Claims{
		Issuer: awsIssuer, Subject: role, Audience: jwt.Audience{AWSAudience},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(5 * time.Minute)),
	}
	token, err := jwt.Signed(signer).Claims(claims).Claims(map[string]any{
		"https://sts.amazonaws.com/": map[string]string{"aws_account": "123456789012", "principal_id": role},
	}).Serialize()
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *Rig) TLSProxy() (string, []byte) {
	r.t.Helper()
	proxy := httptest.NewTLSServer(http.HandlerFunc(r.serveProxy))
	testcleanup.Add(r.t, proxy.Close)
	return proxy.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: proxy.Certificate().Raw})
}

func (r *Rig) Upstream(host string, handler http.Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upstream[host] = handler
}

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

func (r *Rig) MapAccount(account, service string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if service == "" {
		delete(r.services, account)
		return
	}
	r.services[account] = service
}

func (r *Rig) Refuse(profile, rule string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refused[profile] = rule
}

func (r *Rig) Hold(profile string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holds[profile] = true
}

func (r *Rig) GrantLifetime(profile string, lifetime time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lifetimes[profile] = lifetime
}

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

func (r *Rig) StopAnswering(answer func(http.ResponseWriter)) (resume func()) {
	return r.stopAnswering(everyPath, answer)
}

func (r *Rig) StopTrades(answer func(http.ResponseWriter)) (resume func()) {
	return r.stopAnswering(tradePath, answer)
}

func (r *Rig) StopTunnels(answer func(http.ResponseWriter)) (resume func()) {
	return r.stopAnswering(http.MethodConnect, answer)
}

const (
	everyPath = "/"
	tradePath = "/v1/oauth/token"
)

func (r *Rig) stopAnswering(where string, answer func(http.ResponseWriter)) (resume func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.outages == nil {
		r.outages = map[string]func(http.ResponseWriter){}
	}
	r.outages[where] = answer
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.outages, where)
	}
}

func (r *Rig) stopped(w http.ResponseWriter, places ...string) bool {
	for _, where := range places {
		r.mu.Lock()
		answer := r.outages[where]
		r.mu.Unlock()
		if answer != nil {
			answer(w)
			return true
		}
	}
	return false
}

func (r *Rig) EndSessions() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.enrollments {
		e.live = false
	}
}

func (r *Rig) ExpireCredential(account string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for subject, id := range r.credentialOf {
		if strings.HasPrefix(subject, account+"#") {
			r.credentials[id].expires = time.Now()
		}
	}
}

func (r *Rig) Requests() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

func (r *Rig) Seen() []Seen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

func (r *Rig) Tunnels() []Tunnel {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.tunnels)
}

func (r *Rig) Reads() []Read {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads)
}

func (r *Rig) Trades() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.trades
}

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

func (r *Rig) PlaceholderProfile(placeholder string) string {
	if g := r.placeholderGrant(placeholder); g != nil {
		return g.profile
	}
	return ""
}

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
	if r.stopped(w, everyPath, req.URL.Path) {
		return
	}
	switch path := req.URL.Path; {
	case req.Method == http.MethodGet && path == "/v1/settings":
		writeJSON(w, http.StatusOK, map[string]string{"google_exchange_audience": Audience})
	case req.Method == http.MethodPost && path == tradePath:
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
	thumbprint, err := dpopThumbprint(req.Header.Get("DPoP"), r.BrokerURL+tradePath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_dpop_proof", "error_description": err.Error()})
		return
	}
	if err := req.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	var account, service string
	switch req.PostForm.Get("subject_token_type") {
	case awsSubjectType:
		var err error
		account, service, err = r.awsService(req.PostForm.Get("subject_token"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": err.Error()})
			return
		}
	case oauthwire.SubjectTokenTypeGoogle:
		subject, _ := strings.CutPrefix(req.PostForm.Get("subject_token"), "google-id.")
		var forAudience bool
		account, forAudience = strings.CutSuffix(subject, "."+Audience)
		if !forAudience {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "not a Google identity token for the exchange audience"})
			return
		}
		r.mu.Lock()
		service = r.services[account]
		r.mu.Unlock()
		if service == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "no entry lists the Google account " + account})
			return
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "the subject token type is unsupported"})
		return
	}
	if req.PostForm.Get(oauthwire.FormSession) == "" {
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

func (r *Rig) awsService(raw string) (string, string, error) {
	r.mu.Lock()
	key, role := r.awsKey, r.awsRole
	r.mu.Unlock()
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if key == nil || err != nil {
		return "", "", fmt.Errorf("the AWS identity is invalid")
	}
	var claims jwt.Claims
	var identity struct {
		AWS struct {
			PrincipalID string `json:"principal_id"`
		} `json:"https://sts.amazonaws.com/"`
	}
	if token.Claims(&key.PublicKey, &claims, &identity) != nil ||
		claims.Validate(jwt.Expected{Issuer: awsIssuer, AnyAudience: jwt.Audience{AWSAudience}}) != nil ||
		claims.Subject != identity.AWS.PrincipalID {
		return "", "", fmt.Errorf("the AWS identity is invalid")
	}
	if claims.Subject != role {
		return "", "", fmt.Errorf("the AWS role is not listed")
	}
	return claims.Subject, WriterService, nil
}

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

func (r *Rig) sessionOf(w http.ResponseWriter, req *http.Request) (string, bool) {
	return r.verifySession(w, req, "PROOF_INVALID", "proof invalid: not live")
}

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

func (r *Rig) serveProxy(w http.ResponseWriter, req *http.Request) {
	if r.stopped(w, req.Method) {
		return
	}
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
	r.serveTunnel(tls.Server(conn, &tls.Config{
		Certificates: []tls.Certificate{r.leaf(host)}, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12,
	}), host, tunnel, upstream)
}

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
