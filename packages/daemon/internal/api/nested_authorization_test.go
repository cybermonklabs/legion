package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// These requests exercise grant redemption and the real plan workflow. Removing a grant check
// must let a refused request change the selected version, which the subsequent read catches.
func TestNestedPlanRegistrationRejectsOtherAndExpiredGrants(t *testing.T) {
	w := newPlanWorld(t, true)
	now := time.Now()
	grants := credential.New(func() time.Time { return now })
	github := newHandoffGitHub(t)
	facts := &factRecorder{}
	w.h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: config.DesignGateRootIssues.Steps(),
		Supervisor: w.h.supervisor, BootTokens: w.h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: w.h.store, Grants: grants, Pool: w.h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{w.engine, facts}, Dispatch: w.h.handoffs,
		Acceptance: w.engine, AcceptanceRetryWait: time.Millisecond,
		Tokens: handoffTokens{}, GitHubAPI: github.url, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Handler
	w.h.handoffs.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 2, Slug: "plan-md"}
	w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", "implementer reviewer"))
	w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer"))

	initial := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
	if initial.Code != http.StatusOK {
		t.Fatalf("root registers version 1 = %d %s, want 200", initial.Code, initial.Body)
	}
	before := w.versionsOf(t, 1)
	beforeTasks := w.tasksOf(t, 1)
	expired := w.root.grant(t)
	now = now.Add(time.Minute)
	worker := newLiveClaimIn(t, w.h, "LEGION-208", "LEGION-209", claim.RoleTester)
	seedIssueAt(t, w.h, "LEGION-300", phase.Admitted)
	outside := newLiveClaim(t, w.h, "LEGION-300", claim.RoleArchitect)

	for _, tc := range []struct {
		name, grant, code string
	}{
		{"expired", expired, "GRANT_EXPIRED"},
		{"unrelated worker", worker.grant(t), "ARCHITECT_REQUIRED"},
		{"architect of another tree", outside.grant(t), "ISSUE_OUTSIDE_TREE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := registerPlan(w.h, tc.grant, "LEGION-209", childDoc, 2)
			refused(t, answer, http.StatusForbidden, tc.code)
			if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, before) {
				t.Fatalf("refused registration changed versions: got %+v, want %+v", got, before)
			}
			if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, beforeTasks) {
				t.Fatalf("refused registration changed tasks: got %q, want %q", got, beforeTasks)
			}
		})
	}
	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
	if answer.Code != http.StatusOK {
		t.Fatalf("root registers version 2 = %d %s, want 200", answer.Code, answer.Body)
	}
	if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("tasks after root registration = %q, want [a b]", got)
	}
}

// The root selects F and H through the real workflow. A sub-owner declaration must not
// prevent the root from subsequently adding another top-level task.
func TestRootRegistersNestedTaskAndLaterTopLevelWork(t *testing.T) {
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	owner := taskBlock("f", "")
	owner.Attributes["owner"] = "architect"
	h := needing(taskBlock("h", "implementer reviewer"), childRef("f"))
	w.h.handoffs.givePlan(childDoc, 1, owner, h)
	w.h.handoffs.givePlan(childDoc, 2, owner, h, taskBlock("g", "implementer reviewer"))

	for _, tc := range []struct {
		version int
		tasks   []string
	}{
		{1, []string{"f", "h"}},
		{2, []string{"f", "g", "h"}},
	} {
		answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, tc.version)
		if answer.Code != http.StatusOK {
			t.Fatalf("root registers version %d = %d %s, want 200", tc.version, answer.Code, answer.Body)
		}
		if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, tc.tasks) {
			t.Fatalf("version %d tasks = %q, want %q", tc.version, got, tc.tasks)
		}
		versions := w.versionsOf(t, 1)
		if len(versions) != tc.version || versions[len(versions)-1].Version != tc.version ||
			versions[len(versions)-1].Document != childDoc {
			t.Fatalf("version %d selected in generation 1 = %+v", tc.version, versions)
		}
	}
}

func TestRootCannotWriteAnInitialSubOwnersPart(t *testing.T) {
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	f := taskBlock("f", "")
	f.Attributes["owner"] = "architect"
	f1 := taskBlock("f1", "implementer reviewer")
	f1.Attributes["parent"] = childRef("f")
	h := needing(taskBlock("h", "implementer reviewer"), childRef("f"))
	w.h.handoffs.givePlan(childDoc, 1, f, f1, h)
	w.h.handoffs.givePlan(childDoc, 2, f, h)

	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
	if answer.Code != http.StatusConflict {
		t.Fatalf("root writes sub-owner part = %d %s, want 409", answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	found := false
	for _, reason := range refusal.Reasons {
		if reason.Task == "f1" && strings.Contains(strings.ToLower(reason.Reason), "sub-owner") {
			found = true
		}
	}
	if refusal.Code != "PLAN_REFUSED" || !found {
		t.Fatalf("refusal = %+v, want the ownership refusal for f1", refusal)
	}
	if got := w.versionsOf(t, 1); len(got) != 0 {
		t.Fatalf("refused registration selected versions %+v", got)
	}
	if got := w.tasksOf(t, 1); len(got) != 0 {
		t.Fatalf("refused registration wrote tasks %q", got)
	}

	answer = registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
	if answer.Code != http.StatusOK {
		t.Fatalf("root writes only top-level tasks = %d %s, want 200", answer.Code, answer.Body)
	}
	if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, []string{"f", "h"}) {
		t.Fatalf("selected tasks = %q, want [f h]", got)
	}
}

// The fixture represents a selected plan after F's owner added F1. The request itself uses
// the route and the real workflow; the document supplies ownership in this schema.
func TestRootCannotRemoveAnotherOwnersPart(t *testing.T) {
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	f := taskBlock("f", "")
	f.Attributes["owner"] = "architect"
	f1 := taskBlock("f1", "implementer reviewer")
	f1.Attributes["parent"] = childRef("f")
	h := needing(taskBlock("h", "implementer reviewer"), childRef("f"))
	w.h.handoffs.givePlan(childDoc, 1, f, f1, h)
	w.h.handoffs.givePlan(childDoc, 2, f, h)

	ctx := context.Background()
	version := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, ArtifactID: childDoc,
		Source: record.PlanSourceOwner, GivenBy: w.root.token, GivenAt: time.Now()}
	tasks := []record.PlanTask{
		{Issue: "LEGION-209", Generation: 1, Task: "f", PlanVersion: 1, BlockText: "Do the change.", State: record.TaskWaiting},
		{Issue: "LEGION-209", Generation: 1, Task: "f1", PlanVersion: 1, BlockText: "Do the change.", State: record.TaskWaiting},
		{Issue: "LEGION-209", Generation: 1, Task: "h", PlanVersion: 1, BlockText: "Do the change.", Needs: []string{"f"}, State: record.TaskWaiting},
	}
	var steps []record.PlanStep
	for _, task := range []string{"f1", "h"} {
		steps = append(steps,
			record.PlanStep{Issue: "LEGION-209", Generation: 1, Task: task, Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			record.PlanStep{Issue: "LEGION-209", Generation: 1, Task: task, Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"})
	}
	if err := store.Transact(ctx, w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPlan(ctx, tx, version, tasks, steps)
	}); err != nil {
		t.Fatalf("store selected version: %v", err)
	}
	before := w.versionsOf(t, 1)
	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
	if answer.Code != http.StatusConflict {
		t.Fatalf("root removes f1 = %d %s, want 409", answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	found := false
	for _, reason := range refusal.Reasons {
		if reason.Task == "f1" && strings.Contains(strings.ToLower(reason.Reason), "sub-owner") {
			found = true
		}
	}
	if refusal.Code != "PLAN_REFUSED" || !found {
		t.Fatalf("refusal = %+v, want the ownership refusal for f1", refusal)
	}
	if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, before) {
		t.Fatalf("refused removal changed versions from %+v to %+v", before, got)
	}
	if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, []string{"f", "f1", "h"}) {
		t.Fatalf("refused removal left tasks %q, want [f f1 h]", got)
	}
}

// A nonempty owner-run field does not turn a worker with no owner run into a plan owner.
func TestPlanRegistrationRejectsOwnerRunIDWithoutOwnerRun(t *testing.T) {
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", "implementer reviewer"))
	w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer"))
	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
	if answer.Code != http.StatusOK {
		t.Fatalf("root registers version 1 = %d %s, want 200", answer.Code, answer.Body)
	}
	worker := newLiveClaimIn(t, w.h, "LEGION-208", "LEGION-209", claim.RoleTester)
	grant := worker.grant(t)
	beforeVersions, beforeTasks := w.versionsOf(t, 1), w.tasksOf(t, 1)
	countOutbox := func() int {
		t.Helper()
		var count int
		if err := w.h.store.Pool().QueryRow(context.Background(),
			`select count(*) from outbox where issue = 'LEGION-209'`).Scan(&count); err != nil {
			t.Fatalf("read outbox: %v", err)
		}
		return count
	}
	beforeOutbox := countOutbox()
	answer = w.h.requestUnsettled(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": grant, "issue": "LEGION-209", "artifactId": childDoc, "version": 2,
		"ownerRunId": "not-an-owner-run",
	}, nil)
	if answer.Code < http.StatusBadRequest || answer.Code >= http.StatusInternalServerError {
		t.Fatalf("worker registers with a nonempty ownerRunId = %d %s, want a client refusal", answer.Code, answer.Body)
	}
	if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, beforeVersions) {
		t.Fatalf("refusal changed versions from %+v to %+v", beforeVersions, got)
	}
	if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, beforeTasks) {
		t.Fatalf("refusal changed tasks from %q to %q", beforeTasks, got)
	}
	if got := countOutbox(); got != beforeOutbox {
		t.Fatalf("refusal changed outbox count from %d to %d", beforeOutbox, got)
	}
	answer = registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
	if answer.Code != http.StatusOK {
		t.Fatalf("root registers version 2 without ownerRunId = %d %s, want 200", answer.Code, answer.Body)
	}
}
