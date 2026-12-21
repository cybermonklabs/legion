package main

//ci:reads packages/envoy/going/decision_models.json TestTheRecordNamesItsChosenModel os.ReadFile (../../going/decision_models.json): the committed record names one chosen model, and each model it holds builds a decider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/redact"
)

// decisionEnvironment is a server configured with the decision model: the measured model, its
// https endpoint and a token file's path, with overrides on top.
func decisionEnvironment(overrides map[string]string) map[string]string {
	return withOverrides(map[string]string{
		"DISPATCH_DECISION_MODEL":            "jev-latest",
		"DISPATCH_DECISION_MODEL_ENDPOINT":   "https://decide.example",
		"DISPATCH_DECISION_MODEL_TOKEN_FILE": "/var/run/secrets/decision/token",
	}, overrides)
}

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_DECISION_MODEL": func(t *testing.T) {
		if cfg := resolveWith(t, decisionEnvironment(nil)).Decision; cfg.Model != "jev-latest" {
			t.Fatalf("decision model = %q", cfg.Model)
		}
	},
	"DISPATCH_DECISION_MODEL_ENDPOINT": func(t *testing.T) {
		if cfg := resolveWith(t, decisionEnvironment(nil)).Decision; cfg.Endpoint != "https://decide.example" {
			t.Fatalf("decision endpoint = %q", cfg.Endpoint)
		}
	},
	"DISPATCH_DECISION_MODEL_TOKEN_FILE": func(t *testing.T) {
		if cfg := resolveWith(t, decisionEnvironment(nil)).Decision; cfg.TokenFile != "/var/run/secrets/decision/token" {
			t.Fatalf("decision token file = %q", cfg.TokenFile)
		}
	},
})

// systemOneStandIn answers a typed question and records the fake bearer it received.
type systemOneStandIn struct {
	url     string
	mu      sync.Mutex
	bearers []string
}

func newSystemOneStandIn(t *testing.T) *systemOneStandIn {
	t.Helper()
	standIn := &systemOneStandIn{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		standIn.mu.Lock()
		standIn.bearers = append(standIn.bearers, r.Header.Get("Authorization"))
		standIn.mu.Unlock()
		if r.URL.Path != "/v1/systemone" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"jev-latest","answers":{"fixture":{"type":"noul","noul":0.9}},`+
			`"usage":{"input_tokens":100,"output_tokens":10}}`)
	}))
	t.Cleanup(server.Close)
	standIn.url = server.URL
	return standIn
}

// calls are the bearers the stand-in was presented, one per call it received.
func (s *systemOneStandIn) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bearers...)
}

// decide makes one decision through decider with the questions the server asks.
func decide(t *testing.T, decider *api.Decider) error {
	t.Helper()
	questions := map[string]agentloop.Question{"fixture": {Type: "noul", Instructions: "Does the fixture match?"}}
	result, err := decider.Decide(t.Context(), questions, json.RawMessage(`{"fixture":"test"}`))
	if err == nil && result.Fault != "" {
		t.Fatalf("the decision ended %s: %s", result.Fault, result.Detail)
	}
	if got := result.Answers["fixture"].Noul; err == nil && (got == nil || *got != 0.9) {
		t.Fatalf("the typed decision returned %+v", result.Answers)
	}
	return err
}

// With none of the three set the server boots, builds no decider, and says so in one line.
func TestDecisionModelUnsetBootsAndDecidesNothing(t *testing.T) {
	boot := resolveWith(t, nil)
	if boot.Decision != (decisionConfig{}) {
		t.Fatalf("no decision settings: Decision = %+v, want none", boot.Decision)
	}
	logged := capturedLog(t)
	if decider := newDecider(boot.Decision); decider != nil {
		t.Fatalf("no decision settings: newDecider built %q, want none", decider.Model())
	}
	want := `level=WARN msg="dispatch: no decision model configured, so the command bar decides nothing" setting=DISPATCH_DECISION_MODEL` + "\n"
	if line := logged.String(); !strings.HasSuffix(line, want) || strings.Count(line, "\n") != 1 {
		t.Fatalf("logged %q, want the one line %q", line, want)
	}
}

// The endpoint and the token file are set together or not at all, the refusal naming the one
// missing; the model may be left out; and the endpoint is an absolute https base URL, refused as
// the Azure chat endpoint is (httpsBaseURL), with no cluster-local http URL taken as the endpoint
// form's chat endpoint takes one: a query or a fragment by the setting alone, and any other shape
// with the value quoted through redact.URL, which prints one with no scheme or no host as
// redact.NotPrinted.
func TestDecisionModelRefusesAShapeItCannotUse(t *testing.T) {
	refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_TOKEN_FILE": ""}),
		"DISPATCH_DECISION_MODEL_TOKEN_FILE is required when DISPATCH_DECISION_MODEL_ENDPOINT is set")
	refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": ""}),
		"DISPATCH_DECISION_MODEL_ENDPOINT is required when DISPATCH_DECISION_MODEL_TOKEN_FILE is set")
	const endpointShape = "(expected an absolute https URL with a host and no query or fragment, the base URL the System One route is appended to)"
	// withheld is how the refusal quotes an endpoint redact.URL does not print: one with no scheme
	// or no host, since such a value could hold a credential no check can find.
	const withheld = `DISPATCH_DECISION_MODEL_ENDPOINT="` + redact.NotPrinted + `" ` + endpointShape
	// queried is the refusal of a query or a fragment, which credentialURLRefusal names by the
	// setting alone, as it does a user name, a password and an "@" past the host.
	const queried = "DISPATCH_DECISION_MODEL_ENDPOINT cannot be read: it holds a query or a fragment, which an endpoint's URL has none of"
	for _, row := range []struct{ endpoint, naming string }{
		{"http://decide.example", `DISPATCH_DECISION_MODEL_ENDPOINT="http://decide.example" ` + endpointShape},
		{"decide.example", withheld},
		{"https://", withheld},
		{"https://decide.example?key=1", queried},
		{"https://decide.example#top", queried},
	} {
		refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": row.endpoint}), row.naming)
	}
	if boot := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL": ""})); boot.Decision.Endpoint != "https://decide.example" || boot.Decision.Model != "" {
		t.Errorf("endpoint and token file with no model: Decision = %+v, want the two with no model", boot.Decision)
	}
	if boot := resolveWith(t, map[string]string{"DISPATCH_DECISION_MODEL": "jev-latest"}); boot.Decision.Model != "jev-latest" || boot.Decision.Endpoint != "" {
		t.Errorf("a model with no endpoint: Decision = %+v, want the model alone", boot.Decision)
	}
}

// The bearer every call presents is what the token file holds at that call: a token rewritten
// between two calls is the one the second presents.
func TestDecisionModelReadsItsTokenFileOnEveryCall(t *testing.T) {
	standIn := newSystemOneStandIn(t)
	tokenFile := writeFile(t, "decision-token", "first-bearer\n")
	decider := newDecider(decisionConfig{Model: "jev-latest", Endpoint: standIn.url, TokenFile: tokenFile})
	if decider == nil {
		t.Fatal("newDecider built no decider for the measured model")
	}
	if err := decide(t, decider); err != nil {
		t.Fatalf("the first decision: %v", err)
	}
	if err := os.WriteFile(tokenFile, []byte("second-bearer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := decide(t, decider); err != nil {
		t.Fatalf("the second decision: %v", err)
	}
	if calls := standIn.calls(); len(calls) != 2 || calls[0] != "Bearer first-bearer" || calls[1] != "Bearer second-bearer" {
		t.Fatalf("the endpoint was presented %q, want the file's first bearer and then its rewritten one", calls)
	}
}

// A token file that is absent or empty boots, reads as unreachable, and fails each call as the
// model that cannot be reached with no request made; once the file is written the next call is
// made with it.
func TestDecisionModelWithNoTokenFileIsUnreachable(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "decision-token")
	boot := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_TOKEN_FILE": missing}))
	if boot.Decision.TokenFile != missing {
		t.Fatalf("TokenFile = %q, want %q: a file not written yet boots", boot.Decision.TokenFile, missing)
	}
	standIn := newSystemOneStandIn(t)
	decider := newDecider(decisionConfig{Model: boot.Decision.Model, Endpoint: standIn.url, TokenFile: missing})
	if decider == nil {
		t.Fatal("newDecider built no decider for the measured model")
	}
	// In order: the file is absent first, then written empty.
	for _, name := range []string{"absent", "empty"} {
		if name == "empty" {
			writeConfigFile(t, missing, " \n")
		}
		if decider.Reachable(t.Context()) {
			t.Errorf("%s token file: Reachable = true, want unreachable", name)
		}
		if err := decide(t, decider); !errors.Is(err, api.ErrDecisionModelUnreachable) {
			t.Errorf("%s token file: Decide = %v, want %v", name, err, api.ErrDecisionModelUnreachable)
		}
	}
	if calls := standIn.calls(); len(calls) != 0 {
		t.Fatalf("the endpoint was called %d times with no token to present, want none", len(calls))
	}

	writeConfigFile(t, missing, "written-later")
	if !decider.Reachable(t.Context()) {
		t.Error("written token file: Reachable = false")
	}
	if err := decide(t, decider); err != nil {
		t.Fatalf("written token file: Decide = %v", err)
	}
	if calls := standIn.calls(); len(calls) != 1 || calls[0] != "Bearer written-later" {
		t.Fatalf("the endpoint was presented %q, want the one call with the file written later", calls)
	}
}

// A model the committed record does not hold is no decision model: no decider, one line naming
// it, and no call to its endpoint. A model named with no endpoint, and an endpoint with no model,
// build none either.
func TestDecisionModelUnmeasuredBuildsNoDecider(t *testing.T) {
	standIn := newSystemOneStandIn(t)
	tokenFile := writeFile(t, "decision-token", "bearer")
	logged := capturedLog(t)
	if decider := newDecider(decisionConfig{Model: "unmeasured-model", Endpoint: standIn.url, TokenFile: tokenFile}); decider != nil {
		t.Fatalf("an unmeasured model built a decider of %q", decider.Model())
	}
	line := logged.String()
	if strings.Count(line, "\n") != 1 || !strings.Contains(line, "not one the committed measurement holds") || !strings.Contains(line, "model=unmeasured-model") {
		t.Fatalf("logged %q, want one line naming the unmeasured model", line)
	}
	if calls := standIn.calls(); len(calls) != 0 {
		t.Fatalf("the endpoint was called %d times for an unmeasured model", len(calls))
	}
	if decider := newDecider(decisionConfig{Model: "jev-latest"}); decider != nil {
		t.Error("a model with no endpoint built a decider")
	}
	if decider := newDecider(decisionConfig{Endpoint: standIn.url, TokenFile: tokenFile}); decider != nil {
		t.Error("an endpoint with no model built a decider")
	}
}

// The committed record names one chosen model, and the setting check reads the record as it is
// now, with no threshold in it: each model the record holds, named by DISPATCH_DECISION_MODEL,
// builds a decider carrying that model's own entry, and the boot line names the model, the host
// and whether the record chose it, and no credential.
func TestTheRecordNamesItsChosenModel(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "going", "decision_models.json"))
	if err != nil {
		t.Fatal(err)
	}
	var records []going.Record
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatalf("decision_models.json: %v", err)
	}
	chosen := 0
	for _, want := range records {
		if want.Chosen {
			chosen++
		}
		t.Run(want.Model, func(t *testing.T) {
			cfg := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL": want.Model})).Decision
			logged := capturedLog(t)
			decider := newDecider(cfg)
			if decider == nil {
				t.Fatalf("newDecider built no decider for %s, which the record holds", want.Model)
			}
			if got := decider.Record(); decider.Model() != want.Model || !reflect.DeepEqual(got, want) {
				t.Fatalf("the decider is %q with %+v, want %s with the record's own entry %+v", decider.Model(), got, want.Model, want)
			}
			line := logged.String()
			if strings.Count(line, "\n") != 1 || !strings.Contains(line, fmt.Sprintf("model=%s host=decide.example chosen=%t", want.Model, want.Chosen)) ||
				strings.Contains(line, cfg.TokenFile) || strings.Contains(line, "threshold") {
				t.Fatalf("logged %q, want one line naming the model, the host and whether the record chose it, and no credential", line)
			}
		})
	}
	if chosen != 1 {
		t.Fatalf("the record marks %d models chosen, want one", chosen)
	}
}

func TestDecisionModelBootServesLeasedSocketClient(t *testing.T) {
	db := storetest.Open(t)
	standIn := newSystemOneStandIn(t)
	token := writeFile(t, "mounted-decision-key", "fixture-bearer")
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(decisionEnvironment(map[string]string{
		"DISPATCH_DECISION_MODEL_TOKEN_FILE": token,
		"DISPATCH_NATS_DISABLED":             "1",
	}))))
	if err != nil {
		t.Fatal(err)
	}
	// Endpoint validation is exercised above. Redirect this fixture to the local System One fake.
	boot.Decision.Endpoint = standIn.url
	const origin = "http://127.0.0.1"
	app, err := appContextFor(t, boot, routes.AppContextOptions{ServerURL: origin, Store: db, Lifetime: t.Context(),
		People: peoplestore.NewPgPeopleStore(db.Pool, testSigningKey, nil)})
	if err != nil {
		t.Fatal(err)
	}
	handler, background := routes.New(app)
	t.Cleanup(background.Wait)
	listener, err := background.ListenAgent("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	post := httptest.NewRequest(http.MethodPost, origin+"/api/v2/going-runs", strings.NewReader(`{"words":"What changed?"}`))
	post.Header.Set("Content-Type", "application/json")
	post.Header.Set("X-Dispatch-User", "alice")
	post.Header.Set("Idempotency-Key", "s6-decision-boot-fixture")
	reply := httptest.NewRecorder()
	handler.ServeHTTP(reply, post)
	var run struct{ ID string }
	if reply.Code != http.StatusCreated || json.Unmarshal(reply.Body.Bytes(), &run) != nil || run.ID == "" {
		t.Fatalf("create run = %d %s", reply.Code, reply.Body)
	}
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "boot-fixture"})
	if err != nil || claim.Run == nil || claim.Run.ID != run.ID || !claim.Run.Decider {
		t.Fatalf("claim from the configured server = %+v, %v", claim.Run, err)
	}
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: claim.Run.LeaseToken,
		Kind: agentwire.KindDecision, Decision: &agentwire.DecisionRequest{
			State:     json.RawMessage(`{"fixture":"test"}`),
			Questions: map[string]agentloop.Question{"fixture": {Type: "noul", Instructions: "Does the fixture match?"}},
		}})
	if err != nil || answer.Decision == nil {
		t.Fatalf("decision from the configured server = %+v, %v", answer, err)
	}
	if got := answer.Decision.Answers["fixture"].Noul; got == nil || *got != 0.9 {
		t.Fatalf("decision from the configured server must carry probability 0.9: %+v", answer.Decision)
	}
	if calls := standIn.calls(); len(calls) != 1 || calls[0] != "Bearer fixture-bearer" {
		t.Fatalf("provider calls did not carry the server's mounted bearer: %d requests", len(calls))
	}
}
