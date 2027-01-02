package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TestATradeAnActivationOvertakesIsMintedUnderTheNewPolicy: a generation activates between a
// trade's decision and the transaction it mints in. What the policy decides of the trade is asked
// again under the new one, once, and the transaction begins under it, so a capability is granted
// under that policy's entry; where the new policy refuses, no transaction begins and that refusal is
// the answer.
//
// Control: begin the transaction with no look at the head, and nothing is asked again.
func TestATradeAnActivationOvertakesIsMintedUnderTheNewPolicy(t *testing.T) {
	t.Parallel()
	refusal := errors.New("the new policy refuses the trade")
	for _, row := range []struct {
		name    string
		refusal error
	}{
		{"the new policy allows it", nil},
		{"the new policy refuses it", refusal},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, err := store.Open(t.Context(), storetest.URL(t))
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			secrets := memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v"))
			loader := func(generation int) policy.Loader {
				loader := policytest.Loader(secrets)
				loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[]}`, generation))
				return policytest.Bind(loader, st)
			}
			serving, err := policy.NewCurrentOn(t.Context(), loader(1), 24*time.Hour, nil)
			if err != nil {
				t.Fatalf("load the served policy: %v", err)
			}
			next, err := policy.NewCandidateOn(t.Context(), loader(2), nil)
			if err != nil {
				t.Fatalf("load the candidate policy: %v", err)
			}
			serving.HoldCandidate(t.Context(), next, nil)
			p := &Provider{store: oauthstore.New(st.Pool), policy: serving}

			ctx := p.pinPolicy(t.Context())
			if decided, err := p.policySet(ctx); err != nil || decided.Head.ProfileGeneration != 1 {
				t.Fatalf("the trade is decided under %+v, %v; want generation 1", decided, err)
			}
			if err := policytest.ActivateGeneration(t.Context(), loader(2), st, nil); err != nil {
				t.Fatalf("activate generation 2: %v", err)
			}
			asked := 0
			tx, err := p.beginUnder(ctx, "", nil, func(ctx context.Context) error {
				asked++
				if set, err := p.policySet(ctx); err != nil || set.Head.ProfileGeneration != 2 {
					t.Errorf("the trade is decided again under %+v, %v; want generation 2", set, err)
				}
				return row.refusal
			})
			if err == nil {
				defer func() { _ = p.store.Rollback(tx) }()
			}
			if !errors.Is(err, row.refusal) || asked != 1 {
				t.Fatalf("the trade begins its transaction with %v after it was decided again %d times; want %v after once", err, asked, row.refusal)
			}
		})
	}
}

// TestATradeThePolicyStopsKeepsItsOAuthAnswer: a trade the broker cannot decide under its committed
// policy gets the OAuth answer its clients read, 503 temporarily_unavailable, and no code beside it,
// since the route declares none for this. Its completion line and one line at WARN say that the policy
// was the cause, however deep the refusal was wrapped.
//
// Control: name POLICY_STALE in the answer, and the body has a member no client was told of. Leave the
// cause to the line of every other failure, and nothing tells it from a store that is down.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestATradeThePolicyStopsKeepsItsOAuthAnswer(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	p, err := New(Config{DeviceLifetime: time.Minute, AccessLifetime: time.Minute, RefreshLifetime: time.Minute, ProofSkew: time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const route = "POST /v1/oauth/token"
	completions := answer.PolicyCompletions{}
	handler := completions.Record(route, func(w http.ResponseWriter, r *http.Request) {
		p.writeError(r.Context(), w, nil, machineUndecided(policyUnusable(fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale))))
	})
	w := httptest.NewRecorder()
	answer.Middleware(handler, answer.NewAnswers(metrics.New())).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/oauth/token", nil))

	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("the answer %q is no JSON object: %v", w.Body, err)
	}
	if _, coded := body["code"]; w.Code != http.StatusServiceUnavailable || body["error"] != "temporarily_unavailable" || coded || body["error_description"] == "" {
		t.Errorf("the answer is %d %v; want 503 temporarily_unavailable with a description and no code", w.Code, body)
	}
	var lines []map[string]any
	var causes []string
	for _, record := range capture.Records() {
		if strings.HasPrefix(record.Message, "broker: OAuth request") {
			causes = append(causes, record.Level.String()+" "+record.Message)
		}
		if record.Message != answer.PolicyCompletedMessage {
			continue
		}
		line := map[string]any{}
		record.Attrs(func(a slog.Attr) bool { line[a.Key] = a.Value.Any(); return true })
		lines = append(lines, line)
	}
	if len(lines) != 1 || lines[0]["route"] != route || lines[0]["outcome"] != "refused" || lines[0]["code"] != "POLICY_STALE" {
		t.Errorf("the completion lines are %v; want one refusal of %s naming POLICY_STALE", lines, route)
	}
	if want := []string{"WARN broker: OAuth request: the policy is behind the committed revision"}; !slices.Equal(causes, want) {
		t.Errorf("the lines that say why are %q; want %q", causes, want)
	}
}
