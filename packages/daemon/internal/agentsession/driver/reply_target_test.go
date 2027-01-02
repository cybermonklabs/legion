package driver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/answerreply"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// replyTarget is the Dispatch that the entry-point test replies to: a real one when the
// LEGION_MESSAGE_TURN_* variables name it, else a recording fake.
type replyTarget struct {
	base    string
	origin  listenerwire.AnswerOrigin
	attempt int
	// fake is the recording Dispatch, nil for a real one.
	fake *fakeDispatch
	// cred is a real Dispatch's credential, of the session that the variables name.
	cred answerreply.Credential
}

func newReplyTarget(t *testing.T) replyTarget {
	t.Helper()
	url := os.Getenv(envDispatchURL)
	if url == "" {
		fake := newFakeDispatch(t)
		origin := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "delivery-1", Route: listenerwire.AnswerMessageReply, Origin: "msg-1"}
		return replyTarget{base: fake.url(), origin: origin, attempt: 1, fake: fake}
	}
	target := replyTarget{base: url, attempt: 1}
	if err := json.Unmarshal([]byte(os.Getenv(envAnswerOrigin)), &target.origin); err != nil || !target.origin.Valid() {
		t.Fatalf("%s=%q is not a valid answer origin: %v", envAnswerOrigin, os.Getenv(envAnswerOrigin), err)
	}
	if text := os.Getenv(envAnswerAttempt); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 {
			t.Fatalf("%s=%q is not a delivery attempt", envAnswerAttempt, text)
		}
		target.attempt = n
	}
	getenv := os.Getenv
	if file := os.Getenv(envDispatchToken); file != "" {
		keyDir := os.Getenv(envDispatchKeyDir)
		if keyDir == "" {
			t.Fatalf("%s needs %s, the directory of the key.pem that its token is bound to", envDispatchToken, envDispatchKeyDir)
		}
		getenv = tokenFileEnvironment(t, file, keyDir)
	}
	target.cred = brokerCredential(t, getenv)
	announceCredential(t, url, target.cred)
	return target
}

// credential is the credential that session's replies present, and in the fake its token. A real
// Dispatch's is the one the variables name. In the fake, the fake's broker issues session a token,
// which the session holds as a session runtime keeps it, in a token file beside its key.
func (rt replyTarget) credential(t *testing.T, session uuid.UUID) (answerreply.Credential, string) {
	t.Helper()
	if rt.fake == nil {
		return rt.cred, ""
	}
	token, tokenFile, keyDir := rt.fake.issue(t, session.String(), "reviewer@example.com")
	return brokerCredential(t, tokenFileEnvironment(t, tokenFile, keyDir)), token
}

// brokerCredential is answerreply's DPoP credential of the session that getenv's broker
// environment names.
func brokerCredential(t *testing.T, getenv func(string) string) answerreply.Credential {
	t.Helper()
	client, err := answerreply.BrokerClient(getenv)
	if err != nil {
		t.Fatalf("the replying session's Dispatch credential: %v", err)
	}
	return answerreply.BrokerCredential(client)
}

// tokenFileEnvironment is the broker environment of a session whose runtime keeps its token in
// tokenFile and its key in keyDir, for the session that the file names.
func tokenFileEnvironment(t *testing.T, tokenFile, keyDir string) func(string) string {
	t.Helper()
	data, err := os.ReadFile(tokenFile)
	var file struct {
		Session string `json:"session"`
	}
	if err != nil || json.Unmarshal(data, &file) != nil || file.Session == "" {
		t.Fatalf("the token file %s names no session (%v)", tokenFile, err)
	}
	env := map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityTokenFile, cipherclient.TokenFileVar: tokenFile,
		cipherclient.SessionVar: file.Session, cipherclient.KeyDirVar: keyDir,
	}
	return func(name string) string { return env[name] }
}

// announceCredential asks Dispatch whom it takes cred for, and prints that on one line for the
// runner, which compares it with the binding that Dispatch records. It prints no token, key or
// proof.
func announceCredential(t *testing.T, base string, cred answerreply.Credential) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, strings.TrimSuffix(base, "/")+"/api/v1/whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: cred.Transport(http.DefaultTransport), Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("ask Dispatch whom it takes the credential for: %v", err)
	}
	defer resp.Body.Close()
	var who struct {
		Kind    string  `json:"kind"`
		Session string  `json:"session"`
		Owner   *string `json:"owner"`
		Service *string `json:"service"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&who); resp.StatusCode != http.StatusOK || err != nil {
		t.Fatalf("Dispatch answered whoami %d (%v); the credential is not one Dispatch takes", resp.StatusCode, err)
	}
	principal := "-"
	for _, p := range []*string{who.Owner, who.Service} {
		if p != nil && *p != "" {
			principal = *p
			break
		}
	}
	fmt.Printf("message-turn credential session=%s principal=%s kind=%s\n", who.Session, principal, who.Kind)
}

// sessionCredentials gives each session the credential it holds, and refuses a session that holds
// none, as a harness's credential source refuses a session it has no credential for.
type sessionCredentials struct {
	mu   sync.Mutex
	held map[uuid.UUID]answerreply.Credential
}

func (s *sessionCredentials) hold(session uuid.UUID, cred answerreply.Credential) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = map[uuid.UUID]answerreply.Credential{}
	}
	s.held[session] = cred
}

func (s *sessionCredentials) DispatchCredential(_ context.Context, session uuid.UUID) (answerreply.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cred, ok := s.held[session]
	if !ok {
		return nil, fmt.Errorf("session %s holds no Dispatch credential", session)
	}
	return cred, nil
}

// fakeDispatch answers keyed replies as Dispatch's reply routes do, and reads the caller's
// credential as Dispatch reads it:
//   - A request that presents no broker token under the DPoP scheme is refused 403
//     REPLY_FORBIDDEN. Dispatch reads a bearer token as a personal token (core.PresentedCredential
//     asks ciphertoken.Presented first), and its answer check binds a keyed reply only to a proven
//     session credential (answerBinding).
//   - A presented token is verified by Dispatch's own verifier (ciphertoken.Verifier) against a stub
//     broker: the proof is signed by the key the token is bound to, names the request's method and
//     URL and the token's hash, and carries a jti that no earlier proof used. A failed proof is 401.
//   - It recomputes the key from answer_recipient, answer_delivery and the route and origin that the
//     path names, refuses a mismatch, and answers a repeated key with the first post and
//     Dispatch-Answer-Replayed.
type fakeDispatch struct {
	srv      *httptest.Server
	broker   *ciphertokentest.StubBroker
	verifier *ciphertoken.Verifier

	mu       sync.Mutex
	posted   map[string]string
	sessions []string
}

func newFakeDispatch(t *testing.T) *fakeDispatch {
	t.Helper()
	f := &fakeDispatch{broker: ciphertokentest.NewStubBroker(t), posted: map[string]string{}}
	f.srv = httptest.NewUnstartedServer(f)
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: f.broker.Server.URL, Account: dispatchAccount("dispatch-account-token"),
		Origins: []string{f.url()}, Replay: &spentProofs{}, Address: sourceHost,
	})
	if err != nil {
		t.Fatalf("build Dispatch's broker-token verifier: %v", err)
	}
	f.verifier = verifier
	f.srv.Start()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDispatch) url() string { return "http://" + f.srv.Listener.Addr().String() }

// issue gives session a broker token bound to a new key, as the broker issues one, and writes it as
// a session runtime keeps it: the token file and the directory of the key.
func (f *fakeDispatch) issue(t *testing.T, session, person string) (token, tokenFile, keyDir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(keyDir, cipherclient.RoleKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	token = "session-token-" + uuid.NewString()
	f.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: "person", ValidFor: new(int64(8)),
		ClientID: cipherclient.ExchangeClientID, Thumbprint: ciphertokentest.NewCallerWith(t, key).JKT(),
		ProjectsCheckedAt: time.Now().UnixMilli(),
	})
	data, err := json.Marshal(map[string]string{
		"access_token": token, "token_type": "DPoP", "session": session,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	tokenFile = filepath.Join(t.TempDir(), "token.json")
	if err := os.WriteFile(tokenFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return token, tokenFile, keyDir
}

// answeredSessions is the session whose credential each post that the fake answered presented.
func (f *fakeDispatch) answeredSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sessions...)
}

func (f *fakeDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, `{"code":"METHOD_NOT_ALLOWED"}`, http.StatusMethodNotAllowed)
		return
	}
	if _, presented := ciphertoken.Presented(req); !presented {
		http.Error(w, `{"code":"REPLY_FORBIDDEN"}`, http.StatusForbidden)
		return
	}
	caller, err := f.verifier.Verify(req.Context(), req)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"code":"BROKER_TOKEN_PROOF_INVALID","message":%q}`, err.Error()), http.StatusUnauthorized)
		return
	}
	if caller.Session == "" || (caller.Person == "" && caller.Service == "") || caller.ReadOnly {
		http.Error(w, `{"code":"REPLY_FORBIDDEN"}`, http.StatusForbidden)
		return
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/api/v1/")
	kind, rest, _ := strings.Cut(rest, "/")
	origin, tail, _ := strings.Cut(rest, "/")
	route := map[string]string{"messages": listenerwire.AnswerMessageReply, "comments": listenerwire.AnswerCommentReply}[kind]
	var body answerreply.Body
	if !ok || tail != "reply" || route == "" || json.NewDecoder(req.Body).Decode(&body) != nil || body.Attempt < 1 {
		http.Error(w, `{"code":"INVALID"}`, http.StatusBadRequest)
		return
	}
	if body.AnswerKey != listenerwire.AnswerKey(body.AnswerRecipient, body.AnswerDelivery, route, origin) {
		http.Error(w, `{"code":"ANSWER_KEY_MISMATCH"}`, http.StatusUnprocessableEntity)
		return
	}
	f.mu.Lock()
	id, replay := f.posted[body.AnswerKey]
	if !replay {
		id = "post-" + strconv.Itoa(len(f.posted)+1)
		f.posted[body.AnswerKey] = id
	}
	f.sessions = append(f.sessions, caller.Session)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if replay {
		w.Header().Set(answerreply.ReplayedHeader, "?1")
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(http.StatusCreated)
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
}

// refusesOtherPresentations checks that the fake tells a credential Dispatch takes from the ones it
// refuses, with session's own token: the same token as a bearer, as the writer presented it before,
// is refused 403; the token under a DPoP proof of another key is refused 401. Neither stores a post.
func (f *fakeDispatch) refusesOtherPresentations(t *testing.T, token string, r answerreply.Reply) {
	t.Helper()
	stranger, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	client := answerreply.Client{BaseURL: f.url(), Tries: 1}
	for _, c := range []struct {
		name string
		cred answerreply.Credential
		want int
	}{
		{"the session's token as a bearer", bearerCredential(token), http.StatusForbidden},
		{"the session's token under another key's proof", strangerProof{token: token, key: stranger}, http.StatusUnauthorized},
	} {
		_, err := client.Post(testwait.Context(t), c.cred, r)
		var refused *answerreply.StatusError
		if !errors.As(err, &refused) || refused.Status != c.want {
			t.Fatalf("the fake Dispatch answered %s with %v; want %d", c.name, err, c.want)
		}
	}
	if sessions := f.answeredSessions(); len(sessions) != 0 {
		t.Fatalf("the fake Dispatch answered posts of %v under a credential it refuses", sessions)
	}
}

// bearerCredential presents a broker token as a bearer, which Dispatch reads as a personal token.
type bearerCredential string

func (b bearerCredential) Transport(base http.RoundTripper) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+string(b))
		return base.RoundTrip(req)
	})
}

// strangerProof presents token under the DPoP scheme with a proof that key signs, where key is not
// the key the token is bound to.
type strangerProof struct {
	token string
	key   *ecdsa.PrivateKey
}

func (s strangerProof) Transport(base http.RoundTripper) http.RoundTripper {
	signed := cipherclient.NewDPoPTransport(s.key, base)
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "DPoP "+s.token)
		return signed.RoundTrip(req)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// dispatchAccount is Dispatch's own account token, which it shows the broker when it asks about a
// presented token.
type dispatchAccount string

func (a dispatchAccount) Read() (string, error) { return string(a), nil }

// spentProofs keeps each proof's jti, as Dispatch's replay store does, so a proof sent again is
// refused.
type spentProofs struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (s *spentProofs) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	key := jti + "\x00" + htu
	used := s.seen[key]
	s.seen[key] = true
	return used, nil
}

func sourceHost(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
