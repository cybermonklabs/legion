package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func (c liveClaim) worksTask(t *testing.T, deliver supervise.RequestDeliver) *supervise.Machine {
	t.Helper()
	machine, ok := c.h.supervisor.Machine(c.token)
	if !ok {
		t.Fatalf("no machine for %s", c.token)
	}
	ctx := context.Background()
	if machine.Claim().State == supervise.StateWorking {
		if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: c.token}); err != nil {
			t.Fatalf("end the turn of %s: %v", c.token, err)
		}
	}
	deliver.Claim = c.token
	if err := machine.Handle(ctx, deliver); err != nil {
		t.Fatalf("deliver %s to %s: %v", deliver.ID, c.token, err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: c.token, DeliveryID: deliver.ID}); err != nil {
		t.Fatalf("start the turn of %s on %s: %v", deliver.ID, c.token, err)
	}
	return machine
}

func (c liveClaim) worksLook(t *testing.T, look int, openedAt time.Time) {
	t.Helper()
	var lookID string
	if err := store.Transact(context.Background(), c.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		check, err := record.NewStore().ProductionCheckAt(ctx, tx, c.issue, openedAt)
		if check != nil && check.Looks == look && check.OpenedAt.Equal(openedAt) {
			lookID = check.CurrentLookID()
		}
		return err
	}); err != nil {
		t.Fatalf("read the production check of %s: %v", c.issue, err)
	}
	machine := c.worksTask(t, supervise.RequestDeliver{Task: "Production check of " + c.issue + ".",
		ID: fmt.Sprintf("outbox:look:%s:%d:%d", c.token, openedAt.UnixMicro(), look), Generation: issueGeneration(t, c.h, c.issue),
		CheckLook: supervise.CheckLook{Look: look, OpenedAt: openedAt}, LookID: lookID})
	if got := machine.Claim().ServingCheck(); got.Look != look {
		t.Fatalf("the claim serves look %+v, want look %d of the check opened %s", got, look, openedAt)
	}
}
