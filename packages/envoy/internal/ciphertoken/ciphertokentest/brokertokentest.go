package ciphertokentest

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/googleidentity"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

type StubBroker struct {
	Server *httptest.Server

	mu                  sync.Mutex
	answers             map[string]ciphertoken.Introspection
	raw                 map[string]string
	written             map[string]func(http.ResponseWriter)
	bearers             []string
	repositories        map[string][]string
	repositoriesRefusal repositoriesRefusal
	forms               map[string][]url.Values
	refusesServes       bool

	introspections atomic.Int64
}

type repositoriesRefusal struct {
	status int
	code   string
}

// ProjectRepositoriesPath is the broker's route of the repositories a project's issues resolve to,
// asked as ?project=<KEY> (internal/cipher/api's projectRepositories).
const ProjectRepositoriesPath = "/v1/project-repositories"

// NewStubBroker serves the stub until the test ends.
func NewStubBroker(t testing.TB) *StubBroker {
	t.Helper()
	broker := &StubBroker{answers: map[string]ciphertoken.Introspection{}, raw: map[string]string{}, written: map[string]func(http.ResponseWriter){},
		repositories: map[string][]string{}, forms: map[string][]url.Values{}}
	broker.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == ProjectRepositoriesPath {
			broker.answerRepositories(w, r)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != ciphertoken.IntrospectPath {
			http.Error(w, "not the introspection route", http.StatusNotFound)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "unreadable form", http.StatusBadRequest)
			return
		}
		broker.introspections.Add(1)
		broker.mu.Lock()
		broker.bearers = append(broker.bearers, r.Header.Get("Authorization"))
		broker.forms[r.PostForm.Get("token")] = append(broker.forms[r.PostForm.Get("token")], r.PostForm)
		lacksPower := broker.refusesServes && r.PostForm.Has(oauthwire.FormServes)
		answer := broker.answers[r.PostForm.Get("token")]
		raw, isRaw := broker.raw[r.PostForm.Get("token")]
		write := broker.written[r.PostForm.Get("token")]
		broker.mu.Unlock()
		if write != nil {
			write(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if lacksPower {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": oauthwire.AccountLacksPower, "error": "the stub broker lets no account say that it serves a session"})
			return
		}
		if isRaw {
			_, _ = w.Write([]byte(raw))
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	testcleanup.Add(t, broker.Server.Close)
	return broker
}

func (b *StubBroker) answerRepositories(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	b.mu.Lock()
	refusal := b.repositoriesRefusal
	repositories, listed := b.repositories[project]
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case refusal.status != 0:
		w.WriteHeader(refusal.status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": refusal.code, "error": "the stub broker refuses every project-repositories read"})
	case !listed:
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "PROJECT_NOT_LISTED", "error": "the stub broker was given no repositories of this project"})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"project": project, "repositories": repositories})
	}
}

// Repositories makes the broker answer project's project-repositories read with repositories,
// each as owner/name, from the next read on; none answers [] for a project whose issues resolve
// to no repository.
func (b *StubBroker) Repositories(project string, repositories ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.repositories[project] = append([]string{}, repositories...)
}

// RefusesRepositories makes the broker answer every later project-repositories read status with
// the broker's code, as it answers a read of Dispatch that failed (503 REPOSITORIES_UNKNOWN); a
// status of 0 answers the repositories again.
func (b *StubBroker) RefusesRepositories(status int, code string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.repositoriesRefusal = repositoriesRefusal{status: status, code: code}
}

// Says makes the broker answer answer for token. A token nothing says anything about is answered
// not live, as a token the broker never issued is.
func (b *StubBroker) Says(token string, answer ciphertoken.Introspection) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answers[token] = answer
}

func (b *StubBroker) SaysRaw(token, body string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.raw[token] = body
}

func (b *StubBroker) Answers(token string, write func(http.ResponseWriter)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.written[token] = write
}

// Forms is the form of every introspection of token so far, in the order in which they came.
func (b *StubBroker) Forms(token string) []url.Values {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.forms[token])
}

// RefusesServes makes the broker refuse every later introspection that says that its caller serves the
// token's session, as it refuses an account without that right.
func (b *StubBroker) RefusesServes() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refusesServes = true
}

func (b *StubBroker) Count() int64 { return b.introspections.Load() }

func (b *StubBroker) Bearers() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.bearers)
}

type capturedRequest struct{}

func (capturedRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    r,
	}, nil
}

type Caller struct {
	client *http.Client
	jkt    string
}

func NewCaller(t testing.TB) *Caller {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatalf("mint the caller's key: %v", err)
	}
	return NewCallerWith(t, key)
}

func NewCallerWith(t testing.TB, key *ecdsa.PrivateKey) *Caller {
	t.Helper()
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint the caller's key: %v", err)
	}
	return &Caller{client: &http.Client{Transport: cipherclient.NewDPoPTransport(key, capturedRequest{})}, jkt: jkt}
}

func (c *Caller) JKT() string { return c.jkt }

func (c *Caller) Signed(t testing.TB, method, url, token string) *http.Request {
	t.Helper()
	signing, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("build the request to sign: %v", err)
	}
	signing.Header.Set("Authorization", "DPoP "+token)
	response, err := c.client.Do(signing)
	if err != nil {
		t.Fatalf("sign the request: %v", err)
	}
	response.Body.Close()
	return response.Request
}

var narrowedAnswersFile = sync.OnceValues(func() ([]byte, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return nil, errors.New("this test binary carries no path for brokertokentest.go")
	}
	return os.ReadFile(filepath.Join(filepath.Dir(testcheckout.Runfile(file)), "..", "testdata", "narrowed-answers.json"))
})

func NarrowedAnswers(t testing.TB, jkt, session string, exp int64) map[string]ciphertoken.Introspection {
	t.Helper()
	raw, err := narrowedAnswersFile()
	if err != nil {
		t.Fatalf("read the narrowed answers: %v", err)
	}
	filled := strings.NewReplacer(`"${jkt}"`, strconv.Quote(jkt), `"${session}"`, strconv.Quote(session),
		`"${exp}"`, strconv.FormatInt(exp, 10)).Replace(string(raw))
	var golden struct {
		Comment string                               `json:"_comment"`
		Answers map[string]ciphertoken.Introspection `json:"answers"`
	}
	decoder := json.NewDecoder(strings.NewReader(filled))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&golden); err != nil {
		t.Fatalf("decode the narrowed answers: %v", err)
	}
	if len(golden.Answers) == 0 {
		t.Fatal("the narrowed answers file holds no answer")
	}
	return golden.Answers
}

const (
	MetadataIdentityPath = "/computeMetadata/v1/instance/service-accounts/default/identity"
	MetadataTokenPath    = "/computeMetadata/v1/instance/service-accounts/default/token"
)

const (
	MetadataIdentityToken = "metadata-identity-token"
	MetadataAccessBearer  = "metadata-access-token"
	IAMIdentityToken      = "iam-identity-token"
)

type MetadataStand struct {
	Server *httptest.Server

	mu    sync.Mutex
	paths []string
}

func NewMetadataStand(t testing.TB) *MetadataStand {
	t.Helper()
	stand := &MetadataStand{}
	stand.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stand.mu.Lock()
		stand.paths = append(stand.paths, r.URL.Path)
		stand.mu.Unlock()
		w.Header().Set("Metadata-Flavor", "Google")
		switch r.URL.Path {
		case MetadataIdentityPath:
			_, _ = io.WriteString(w, MetadataIdentityToken)
		case MetadataTokenPath:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": MetadataAccessBearer, "expires_in": 3600, "token_type": "Bearer"})
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, stand.Server.Close)
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(stand.Server.URL, "http://"))
	return stand
}

func (s *MetadataStand) Paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.paths)
}

func (s *MetadataStand) Asked(path string) int {
	asked := 0
	for _, got := range s.Paths() {
		if got == path {
			asked++
		}
	}
	return asked
}

type IAMRequest struct {
	Method, Path, Authorization string
	Body                        map[string]any
}

type IAMStand struct {
	Server *httptest.Server

	mu       sync.Mutex
	requests []IAMRequest
	status   int
	body     string
	location string
	held     chan struct{}
	holdFor  time.Duration
}

func NewIAMStand(t testing.TB) *IAMStand {
	t.Helper()
	stand := &IAMStand{}
	stand.AnswersToken(IAMIdentityToken)
	stand.Server = httptest.NewServer(http.HandlerFunc(stand.serve))
	testcleanup.Add(t, stand.Server.Close)
	return stand
}

func (s *IAMStand) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		body = nil
	}
	s.mu.Lock()
	s.requests = append(s.requests, IAMRequest{Method: r.Method, Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), Body: body})
	status, answer, location, held, holdFor := s.status, s.body, s.location, s.held, s.holdFor
	s.mu.Unlock()
	if held != nil {
		select {
		case <-held:
		case <-time.After(holdFor):
		case <-r.Context().Done():
			return
		}
	}
	if location != "" {
		http.Redirect(w, r, location, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, answer)
}

func (s *IAMStand) AnswersToken(token string) {
	body, err := json.Marshal(map[string]string{"token": token})
	if err != nil {
		panic(err)
	}
	s.answer(http.StatusOK, string(body), "")
}

func (s *IAMStand) AnswersStatus(status int, body string) { s.answer(status, body, "") }

func (s *IAMStand) Redirects(location string) {
	s.answer(http.StatusTemporaryRedirect, "", location)
}

func (s *IAMStand) answer(status int, body, location string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.body, s.location = status, body, location
}

func (s *IAMStand) Hold(d time.Duration) (release func()) {
	held := make(chan struct{})
	s.mu.Lock()
	s.held, s.holdFor = held, d
	s.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(held) }) }
}

func (s *IAMStand) Requests() []IAMRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}
