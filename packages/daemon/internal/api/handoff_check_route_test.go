package api

import (
	"io"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func newWorkflowHarness(t *testing.T, cfg workflow.Config) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	return newWorkflowHarnessWith(t, cfg, nil)
}

func newWorkflowHarnessWith(t *testing.T, cfg workflow.Config, with func(*Options)) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	h := newHarness(t)
	h.handoffs = &statusRecorder{}
	github := newHandoffGitHub(t)
	facts := &factRecorder{}
	records := record.NewStore()
	engine := workflow.New(records, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.completions = workflowCompletions(h, records, engine)
	options := Options{
		Steps:      cfg.Steps,
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine, facts}, Completions: h.completions, Dispatch: h.handoffs, Deployment: cfg.Deployment,

		Tokens: handoffTokens{}, GitHubAPI: github.url, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}
	if with != nil {
		with(&options)
	}
	h.handler = NewServer("127.0.0.1", 8437, options).Handler
	return h, engine, facts
}
