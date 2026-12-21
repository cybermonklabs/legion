package api

import (
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A plan with a keyed step is taken through register_plan, and so is a later version whose fresh
// step would take the name the key holds, through the engine itself: that step takes its role's
// first free numbered name and the key keeps its own, so the route answers 200 and never the
// write's error, 500 FACT_APPLY_FAILED. Version 1 names key a implementer; version 2 gives the role
// implementer to a fresh step 1 beside key a, which is stored as implementer-2 while key a, now at
// step 2, stays implementer.
func TestARegisteredVersionThatWouldRenameAKeyNumbersTheFreshStep(t *testing.T) {
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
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
	statuses.givePlan(planDoc, 1, taskBlock("a", "implementer:a tester reviewer acceptance:owner"))
	statuses.givePlan(planDoc, 2, taskBlock("a", "implementer tester:a reviewer acceptance:owner"))

	if recorder := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("register version 1 = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if recorder := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 2); recorder.Code != http.StatusOK {
		t.Fatalf("register version 2 = %d %s, want 200: its fresh implementer takes a numbered name", recorder.Code, recorder.Body)
	}
	rows, err := h.store.Pool().Query(t.Context(), `select agent from plan_steps where issue = 'LEGION-208' and task = 'a' order by position`)
	if err != nil {
		t.Fatalf("read the stored steps of task a: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"implementer-2", "implementer", "reviewer", ""}; !slices.Equal(names, want) {
		t.Fatalf("the stored agents of version 2 = %q, want %q: the fresh implementer takes implementer-2 and key a keeps implementer", names, want)
	}
}
