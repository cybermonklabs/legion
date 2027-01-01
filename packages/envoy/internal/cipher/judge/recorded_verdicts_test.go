package judge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/dispatchread/dispatchreadtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

func permittingModel(t *testing.T, permission, secret string) (model Model, shown func() []Data) {
	t.Helper()
	var mu sync.Mutex
	var calls []Data
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		data, err := callData(body)
		if err != nil {
			t.Errorf("%v\n%s", err, body)
		}
		verdict := Deny
		if data.Issue != nil && strings.Contains(data.Issue.Spec, permission) ||
			data.Ask != nil && strings.Contains(data.Ask.Question, secret) && slices.Equal(data.Ask.Selected, []string{"Yes"}) {
			verdict = Grant
		}
		mu.Lock()
		calls = append(calls, data)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chatStream(verdictReply(verdict, "what Dispatch holds"), chatTokens{}))
	}))
	t.Cleanup(server.Close)
	return Model{ID: testModel, Endpoint: agentloop.Endpoint{
		Kind: agentloop.OpenAIChat, BaseURL: server.URL,
		Token: func(context.Context) (string, error) { return "gateway-token", nil },
	}}, func() []Data {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func TestTheJudgeDecidesOnTheSpecAndTheAskOfADispatchWithoutTheOldRoutes(t *testing.T) {
	t.Parallel()
	const (
		secret     = "SHARED_KEY"
		permission = "The release job may read " + secret + "."
		allowed    = "00000000-0000-4000-8000-000000000001"
		other      = "00000000-0000-4000-8000-000000000002"
	)
	dispatch := Dispatch{BaseURL: dispatchreadtest.Recorded(t, "spec-and-ask-answers.json"), HTTP: fixtureDispatchHTTP("projected-token")}
	issue := func(key, title, spec string, present bool) *IssueData {
		return &IssueData{Key: key, Title: title, Status: "triage", Spec: spec, SpecPresent: present, Found: true}
	}
	bare := issue("BRK-3", "An empty spec", "", true)
	answered := func(id, question string) *AskData {
		return &AskData{ID: id, IssueKey: "BRK-3", State: "answered", Question: question,
			Options: []string{"Yes", "No"}, Selected: []string{"Yes"}, AnsweredBy: "alice"}
	}
	for _, tc := range []struct {
		name, reason string
		issue        *IssueData
		ask          *AskData
		granted      bool
	}{
		{"a spec that permits it", "Release for BRK-1", issue("BRK-1", "A spec that permits", "## Requirements\n\n"+permission, true), nil, true},
		{"a spec that permits nothing", "Release for BRK-2", issue("BRK-2", "A spec that permits nothing", "## Requirements\n\nShip it.", true), nil, false},
		{"an issue with an empty spec", "Release for BRK-3", bare, nil, false},
		{"an issue with no spec document", "Release for BRK-4", issue("BRK-4", "No documents", "", false), nil, false},
		{"a document named spec under another slug", "Release for BRK-5", issue("BRK-5", "Another document named spec", "", true), nil, false},
		{"an answered ask that permits it", "Approved at dispatch://BRK-3/ask/" + allowed, bare, answered(allowed, "May the release job read "+secret+"?"), true},
		{"an answered ask on something else", "Approved at dispatch://BRK-3/ask/" + other, bare, answered(other, "May the release job ship?"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, shown := permittingModel(t, permission, secret)
			machine, request := newRequests(), pending()
			machine.policy = policytest.Current(t, memory.New(
				policytest.Judged(policytest.Secret(secret, testApprover, policy.TierHuman, "v"), 900, testGuidance)))
			request.Secrets, request.Decided, request.Reason = []string{secret}, []string{secret}, tc.reason
			New(t.Context(), Options{Policy: machine.policy, Dispatch: dispatch, Model: model, Requests: machine}).consider(t.Context(), request)

			if tc.granted {
				applied, logged := machine.rows()
				if denied, _ := machine.refused(); len(applied) != 1 || len(logged) != 0 || len(denied) != 0 {
					t.Fatalf("the run applied %d decisions, logged %v and refused %v; want the model's grant alone", len(applied), logged, denied)
				}
			} else if row, _ := theOneRefusal(t, machine); row["asked"] != true {
				t.Fatalf("the refusal %v does not rest on the model's verdict", row)
			}
			if decided := machine.recordsDecided(); !slices.Equal(decided, []string{request.RecordID}) {
				t.Fatalf("the judge decided the records %q, want %q alone", decided, request.RecordID)
			}
			calls := shown()
			if len(calls) != 1 {
				t.Fatalf("the model was asked %d times, want once", len(calls))
			}
			if data := calls[0]; !reflect.DeepEqual(data.Issue, tc.issue) || !reflect.DeepEqual(data.Ask, tc.ask) {
				t.Errorf("the model was shown the issue %+v and the ask %+v, want %+v and %+v", data.Issue, data.Ask, tc.issue, tc.ask)
			}
		})
	}
}
