package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

type grantWire struct {
	grants atomic.Int32
}

func (w *grantWire) Hello(context.Context, agentwire.HelloRequest) (agentwire.HelloAnswer, error) {
	return agentwire.HelloAnswer{}, nil
}

func (w *grantWire) Claim(context.Context, agentwire.ClaimRequest) (agentwire.ClaimAnswer, error) {
	return agentwire.ClaimAnswer{}, nil
}

func (w *grantWire) Renew(context.Context, agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
	return agentwire.RenewAnswer{}, nil
}

func (w *grantWire) Step(context.Context, agentwire.StepRequest) (agentwire.StepAnswer, error) {
	return agentwire.StepAnswer{}, nil
}

func (w *grantWire) Frames(context.Context, agentwire.FramesRequest) (agentwire.FramesAnswer, error) {
	return agentwire.FramesAnswer{}, nil
}

func (w *grantWire) Call(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	if request.Kind == agentwire.KindGrant && w.grants.Add(1) > 1 {
		return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentGrantEnded.FrameName(), Message: "the person's session ended", Reason: "SESSION_ENDED"}
	}
	answer := agentwire.CallAnswer{Status: http.StatusOK}
	if request.Prose {
		answer.Bound = &agentwire.ProseBound{OutputTokens: 8000, Effort: "medium"}
	}
	return answer, nil
}

func (w *grantWire) End(context.Context, agentwire.EndRequest) error { return nil }

func TestTheAgentsModelsAskTheServerAgainAfterTheQuotaWait(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"the test model answers no request"}}`))
	}))
	t.Cleanup(model.Close)
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("agent-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writer, answerer, built := agentModels(envGetter(map[string]string{
		commandBarModel + "KIND":              "anthropic",
		commandBarModel + "ENDPOINT":          model.URL,
		commandBarModel + "DEPLOYMENT":        cardTestModel,
		commandBarModel + "KEY_FILE":          key,
		commandBarModel + "TOKENS_PER_MINUTE": "300000",
	}))
	if !built {
		t.Fatal("the agent built no model from a whole command-bar group")
	}
	for name, write := range map[string]func(context.Context, *goingagent.Work) (string, error){
		"a plan's words": func(ctx context.Context, w *goingagent.Work) (string, error) {
			return w.Write(ctx, "Write a title.", "the export page")
		},
		"an answer's words": func(ctx context.Context, w *goingagent.Work) (string, error) {
			return w.Question().Write(ctx, "Answer the question.", "How many issues are open?", func(string) error { return nil })
		},
	} {
		t.Run(name, func(t *testing.T) {
			wire := &grantWire{}
			agent := &goingagent.Agent{Wire: wire, Writer: writer, Proser: answerer}
			before := requests.Load()
			_, err := write(t.Context(), goingagent.NewWork(agent, agentwire.ClaimedRun{ID: "run-agent-models", LeaseToken: "lease"}))
			var refusal *agentwire.Error
			if !errors.As(err, &refusal) || refusal.Reason != "SESSION_ENDED" {
				t.Errorf("the write answered %v, want the grant's end", err)
			}
			if reached := requests.Load() - before; reached != 0 || wire.grants.Load() != 2 {
				t.Errorf("the model got %d requests after %d grant checks, want none after two", reached, wire.grants.Load())
			}
		})
	}
}

func TestTheAgentBuildsItsModelsFromTheSettingsItsServerPassesIt(t *testing.T) {
	t.Parallel()
	for name, server := range map[string]map[string]string{
		"an anthropic command bar": anthropicGroup(commandBarModel, nil),
		"a stand-in command bar":   standInGroup(commandBarModel, "anthropic", nil),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			passed := map[string]string{}
			for _, setting := range agentModelSettings(envGetter(server)) {
				name, value, _ := strings.Cut(setting, "=")
				passed[name] = value
			}
			if _, _, built := agentModels(envGetter(passed)); !built {
				t.Errorf("the agent built no model from what its server passed it: %v", slices.Sorted(maps.Keys(passed)))
			}
		})
	}
}

func TestTheAgentReadsTheSocketItsServerSets(t *testing.T) {
	t.Parallel()
	const path = "/run/dispatch/agent.sock"
	env := readSettings(func(name string) (string, bool) {
		if name == agentwire.SocketSetting {
			return path, true
		}
		return "", false
	})
	if got := env.get(agentwire.SocketSetting); got != path {
		t.Fatalf("the agent read %s as %q, want the %q its server set", agentwire.SocketSetting, got, path)
	}
}
