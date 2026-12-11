package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A priority's liveness and an architecture component need neither the number nor the project
// owner lock. Both reads finish while the create waits at that lock; their refusals are still
// delivered in their original order, with the advances refusal before the component refusal.
func TestACreateReadsItsUnkeyedTargetsBeforeItsProjectOwnerLock(t *testing.T) {
	t.Parallel()
	trace := &storetest.StatementRecorder{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: trace, settle: time.Hour})
	const project = "PRELOCK"
	createAdviceProject(t, handler, project)
	ctx := t.Context()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
		t.Fatal(err)
	}
	before := len(trace.Statements())
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Read the unkeyed targets", "force": true,
		"advances":   []string{"missing-priority"},
		"components": map[string]any{"mode": "explicit", "ids": []string{"missing-component"}},
		"spec":       ":::ask{#q1}\nPRELOCK-1 and dispatch://PRELOCK-1/spec name this create; #q2 and dispatch://OTHER-1/ask/deadbeef name asks.\n:::\n\n:::ask{#q2}\nDoes #q1 settle it?\n:::\n",
	}, "alice").WithContext(ctx)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	storetest.WaitForStatementBehind(t, database, holder, storetest.OwnerLockStatement)
	statements := trace.Statements()[before:]
	for _, fragment := range []string{
		"from priority_nodes", "from components where project_key",
		"select key from issues where key = any", "from asks item",
		"from artifacts where ref_key = any",
	} {
		if !slices.ContainsFunc(statements, func(sql string) bool {
			return strings.Contains(strings.Join(strings.Fields(strings.ToLower(sql)), " "), fragment)
		}) {
			t.Errorf("the create has not read %q before its project owner lock\n%s", fragment, strings.Join(statements, "\n"))
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "create to answer after its project owner lock is released", answered)
	_, message := refusalOf(t, response)
	if response.Code != http.StatusBadRequest || message != "advances priority missing-priority not found" {
		t.Fatalf("create: status=%d body=%s; want the missing-priority refusal before the component refusal", response.Code, response.Body.String())
	}
}

// Stored-target reads happen before the new key is known. A retained missing-target
// refusal must not outrank the original self-blocker check once that key is allocated.
func TestACreatesSelfBlockerStillPrecedesItsStoredTargetRefusal(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createAdviceProject(t, handler, "PRELOCK")
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	targets := []string{"ABSENT-1", "PRELOCK-1"}
	read := readCreateBlockerTargets(ctx, tx, "PRELOCK", "", targets)
	if read.err == nil {
		t.Fatal("the stored-target read did not retain its missing-target refusal")
	}
	for _, row := range []struct{ key, want string }{
		{"PRELOCK-1", "PRELOCK-1 cannot be blocked by itself"},
		{"PRELOCK-2", "blocked_by issue ABSENT-1 not found"},
	} {
		err := read.check(ctx, tx, row.key, targets)
		if err == nil || err.Error() != row.want {
			t.Errorf("blockers of %s: %v, want %s", row.key, err, row.want)
		}
	}
}
