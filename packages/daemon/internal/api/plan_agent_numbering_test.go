package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// A plan whose steps share a key is taken through register_plan, and a later version in which a
// fresh step would take a name a key holds is taken too: the key keeps its name, and the fresh step
// gets a name of its own, the role with the first free number from 2 (record.NameAgents). Version 1
// names key a implementer; version 2 gives the role implementer to a fresh step 1 beside key a, so
// key a keeps implementer at its step and the fresh step takes implementer-2.
func TestARegisteredVersionThatWouldRenameAKeyTakesItAndNumbersTheOtherAgent(t *testing.T) {
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	statuses := &statusRecorder{
		issues:    map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", LastSeq: 7}},
		documents: map[string]string{planDoc: "LEGION-208"},
		approvals: map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 9}},
		plans:     map[string]dispatch.DocumentVersion{},
	}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Dispatch: statuses,
	}).Handler
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.givePlan(planDoc, 1, taskBlock("a", "implementer:a tester:a reviewer"))
	statuses.givePlan(planDoc, 2, taskBlock("a", "implementer tester:a reviewer"))

	if recorder := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("register version 1 = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if recorder := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 2); recorder.Code != http.StatusOK {
		t.Fatalf("register version 2 = %d %s, want 200: the fresh step takes a name of its own", recorder.Code, recorder.Body)
	}
	var steps []record.PlanStep
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, "LEGION-208", 1)
		if err != nil {
			return err
		}
		steps = stored.Steps["a"]
		return nil
	}); err != nil {
		t.Fatalf("read the plan of LEGION-208: %v", err)
	}
	if len(steps) != 3 {
		t.Fatalf("version 2 stored %d steps of task a, want 3", len(steps))
	}
	if steps[0].Agent != "implementer-2" || steps[1].Agent != "implementer" || steps[2].Agent != "reviewer" {
		t.Fatalf("version 2 names %q, %q and %q, want implementer-2 (fresh step), implementer (key a keeps it) and reviewer",
			steps[0].Agent, steps[1].Agent, steps[2].Agent)
	}
}
