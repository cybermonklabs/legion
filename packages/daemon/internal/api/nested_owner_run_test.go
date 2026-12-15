package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ownerClaim registers a real supervised session and a store-issued run for one selected task.
func ownerClaim(t *testing.T, w planWorld, task, agent string) (liveClaim, record.OwnerRun) {
	t.Helper()
	token, err := claim.AgentToken(testProject, "LEGION-209", claim.Agent(agent))
	if err != nil {
		t.Fatal(err)
	}
	token, boot := w.h.launchAs("LEGION-208", "LEGION-209", claim.RoleSubOwner, token)
	session := "ses_" + agent
	registration := w.h.registered(boot, session)
	c := liveClaim{h: w.h, token: token, session: session, secret: registration.Secret, tree: "LEGION-208", issue: "LEGION-209"}
	working(t, w.h, token, c.issue)
	var run record.OwnerRun
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = record.NewStore().StartOwnerRun(ctx, tx, storedTaskID(t, tx, record.NewStore(), c.issue, 1, task), token, claim.RoleArchitect, time.Now())
		return err
	}); err != nil {
		t.Fatalf("start owner run for %s: %v", task, err)
	}
	return c, run
}

func nestedPlanBlocks(parts bool) []dispatch.DocumentBlock {
	f := taskBlock("f", "")
	f.Attributes["owner"] = "architect"
	g := taskBlock("g", "")
	g.Attributes["owner"] = "architect"
	h := needing(taskBlock("h", "implementer reviewer"), childRef("f"))
	blocks := []dispatch.DocumentBlock{f, g, h}
	if parts {
		for _, id := range []string{"f1", "f2"} {
			part := taskBlock(id, "implementer reviewer")
			part.Attributes["parent"] = childRef("f")
			blocks = append(blocks, part)
		}
	}
	return blocks
}

func registerOwnerVersion(h *harness, grant, runID string, version int) *httptest.ResponseRecorder {
	return h.requestUnsettled(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": grant, "issue": "LEGION-209", "artifactId": childDoc, "version": version, "ownerRunId": runID,
	}, nil)
}

func TestSubOwnerRegistersPartsAndCannotChangeAnotherOwner(t *testing.T) {
	w := newPlanWorld(t, true)
	w.h.handoffs.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 6, Slug: "plan-md"}
	w.h.handoffs.givePlan(childDoc, 1, nestedPlanBlocks(false)...)
	w.h.handoffs.givePlan(childDoc, 2, nestedPlanBlocks(true)...)
	initial := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
	if initial.Code != http.StatusOK {
		t.Fatalf("root registers owner tasks = %d %s", initial.Code, initial.Body)
	}
	f, fRun := ownerClaim(t, w, "f", "sub-owner-2")
	g, gRun := ownerClaim(t, w, "g", "sub-owner-3")
	fGrant := f.grant(t)
	answer := registerOwnerVersion(w.h, fGrant, fRun.ID.String(), 2)
	if answer.Code != http.StatusOK {
		t.Fatalf("F owner registers F1 and F2 = %d %s, want 200", answer.Code, answer.Body)
	}
	beforeVersions, beforeTasks := w.versionsOf(t, 1), w.tasksOf(t, 1)
	if !reflect.DeepEqual(beforeTasks, []string{"f", "f1", "f2", "g", "h"}) {
		t.Fatalf("selected tasks = %q", beforeTasks)
	}
	worker := newLiveClaimIn(t, w.h, "LEGION-208", "LEGION-209", claim.RoleTester)
	beforeOutbox := 0
	if err := w.h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = 'LEGION-209'`).Scan(&beforeOutbox); err != nil {
		t.Fatal(err)
	}
	changedH := nestedPlanBlocks(true)
	changedH[2].Text = "Change H without the root owner."
	w.h.handoffs.givePlan(childDoc, 3, changedH...)
	w.h.handoffs.givePlan(childDoc, 4, nestedPlanBlocks(false)...)
	for _, tc := range []struct {
		name, grant, id string
		version int
	}{
		{"change H", fGrant, fRun.ID.String(), 3},
		{"sibling uses F ID", g.grant(t), fRun.ID.String(), 3},
		{"F uses sibling ID", fGrant, gRun.ID.String(), 3},
		{"worker uses F ID", worker.grant(t), fRun.ID.String(), 3},
		{"malformed ID", fGrant, "not-an-owner-run", 3},
		{"missing ID", fGrant, "", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := registerOwnerVersion(w.h, tc.grant, tc.id, tc.version)
			if answer.Code < 400 || answer.Code >= 500 {
				t.Fatalf("registration = %d %s, want refusal", answer.Code, answer.Body)
			}
			if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, beforeVersions) {
				t.Fatalf("versions changed: %+v -> %+v", beforeVersions, got)
			}
			if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, beforeTasks) {
				t.Fatalf("tasks changed: %q -> %q", beforeTasks, got)
			}
			var outbox int
			if err := w.h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = 'LEGION-209'`).Scan(&outbox); err != nil {
				t.Fatal(err)
			}
			if outbox != beforeOutbox {
				t.Fatalf("refusal changed outbox count: %d -> %d", beforeOutbox, outbox)
			}
		})
	}
	answer = registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 4)
	if answer.Code != http.StatusConflict {
		t.Fatalf("root removes F1 and F2 = %d %s, want 409", answer.Code, answer.Body)
	}
	if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, beforeTasks) {
		t.Fatalf("root removal changed tasks to %q", got)
	}

	// Stop the exact attempt and start another for the same claim. A fresh grant alone cannot
	// make the old run ID current again.
	var resumed record.OwnerRun
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		stopped, err := records.StopOwnerRun(ctx, tx, fRun.ID)
		if err != nil {
			return err
		}
		if !stopped {
			t.Fatal("F's original owner run did not stop")
		}
		resumed, err = records.StartOwnerRun(ctx, tx, storedTaskID(t, tx, records, f.issue, 1, "f"), f.token, claim.RoleArchitect, time.Now())
		return err
	}); err != nil {
		t.Fatalf("resume F owner: %v", err)
	}
	v5 := nestedPlanBlocks(true)
	f3 := taskBlock("f3", "implementer reviewer")
	f3.Attributes["parent"] = childRef("f")
	v5 = append(v5, f3)
	w.h.handoffs.givePlan(childDoc, 5, v5...)
	freshGrant := f.grant(t)
	answer = registerOwnerVersion(w.h, freshGrant, fRun.ID.String(), 5)
	if answer.Code < 400 || answer.Code >= 500 {
		t.Fatalf("stale F owner run registers version 5 = %d %s, want refusal", answer.Code, answer.Body)
	}
	if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, beforeVersions) {
		t.Fatalf("stale run changed versions from %+v to %+v", beforeVersions, got)
	}
	answer = registerOwnerVersion(w.h, freshGrant, resumed.ID.String(), 5)
	if answer.Code != http.StatusOK {
		t.Fatalf("resumed F owner registers F3 = %d %s, want 200", answer.Code, answer.Body)
	}
	v6 := append(v5, taskBlock("i", "implementer reviewer"))
	w.h.handoffs.givePlan(childDoc, 6, v6...)
	answer = registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 6)
	if answer.Code != http.StatusOK {
		t.Fatalf("root adds its own task = %d %s, want 200", answer.Code, answer.Body)
	}
}

type stopOwnerAtPlanApply struct {
	id record.OwnerRunID
}

func (s stopOwnerAtPlanApply) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.PlanGiven); !ok {
		return intake.Result{}, nil
	}
	stopped, err := record.NewStore().StopOwnerRun(ctx, tx, s.id)
	if err != nil {
		return intake.Result{}, err
	}
	if !stopped {
		return intake.Result{}, fmt.Errorf("fixture could not stop owner run")
	}
	return intake.Result{}, nil
}

func TestSubOwnerRegistrationRechecksRunInsideTransaction(t *testing.T) {
	w := newPlanWorld(t, true)
	w.h.handoffs.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 2, Slug: "plan-md"}
	w.h.handoffs.givePlan(childDoc, 1, nestedPlanBlocks(false)...)
	w.h.handoffs.givePlan(childDoc, 2, nestedPlanBlocks(true)...)
	if answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("root registers plan = %d %s", answer.Code, answer.Body)
	}
	f, run := ownerClaim(t, w, "f", "sub-owner-2")
	beforeVersions, beforeTasks := w.versionsOf(t, 1), w.tasksOf(t, 1)
	var beforeOutbox int
	if err := w.h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = 'LEGION-209'`).Scan(&beforeOutbox); err != nil {
		t.Fatal(err)
	}
	github := newHandoffGitHub(t)
	w.h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: config.DesignGateRootIssues.Steps(),
		Supervisor: w.h.supervisor, BootTokens: w.h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: w.h.store, Grants: credential.New(nil), Pool: w.h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{stopOwnerAtPlanApply{id: run.ID}, w.engine}, Dispatch: w.h.handoffs,
		Acceptance: w.engine, AcceptanceRetryWait: time.Millisecond,
		Tokens: handoffTokens{}, GitHubAPI: github.url, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Handler
	answer := registerOwnerVersion(w.h, f.grant(t), run.ID.String(), 2)
	if answer.Code < 400 || answer.Code >= 500 {
		t.Fatalf("registration after owner run stops = %d %s, want refusal", answer.Code, answer.Body)
	}
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		current, found, err := records.LatestOwnerRunOfTask(ctx, tx, storedTaskID(t, tx, records, f.issue, 1, "f"))
		if err != nil {
			return err
		}
		if !found || current.ID != run.ID || current.EndedAt == nil {
			return fmt.Errorf("race fixture did not stop the request's owner run")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, beforeVersions) {
		t.Fatalf("stopped owner changed versions: %+v -> %+v", beforeVersions, got)
	}
	if got := w.tasksOf(t, 1); !reflect.DeepEqual(got, beforeTasks) {
		t.Fatalf("stopped owner changed tasks: %q -> %q", beforeTasks, got)
	}
	var afterOutbox int
	if err := w.h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = 'LEGION-209'`).Scan(&afterOutbox); err != nil {
		t.Fatal(err)
	}
	if afterOutbox != beforeOutbox {
		t.Fatalf("stopped owner changed outbox: %d -> %d", beforeOutbox, afterOutbox)
	}
}

func TestSubOwnerRegistrationRejectsEarlierGenerationRun(t *testing.T) {
	w := newPlanWorld(t, true)
	w.h.handoffs.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 2, Slug: "plan-md"}
	w.h.handoffs.givePlan(childDoc, 1, nestedPlanBlocks(false)...)
	w.h.handoffs.givePlan(childDoc, 2, nestedPlanBlocks(true)...)
	if answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("register generation 1 = %d %s", answer.Code, answer.Body)
	}
	f, old := ownerClaim(t, w, "f", "sub-owner-2")
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stopped, err := record.NewStore().StopOwnerRun(ctx, tx, old.ID)
		if err != nil {
			return err
		}
		if !stopped {
			return fmt.Errorf("could not stop the old run")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	recordtest.Seed(t, w.h.store.Pool(), record.Issue{
		Key: "LEGION-209", Tree: "LEGION-208", Project: testProject, Generation: 2,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Title: "LEGION-209", Status: "in_progress",
	}, phase.Admitted)
	if answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("register generation 2 = %d %s", answer.Code, answer.Body)
	}
	f.worksTask(t, supervise.RequestDeliver{Task: "F owner", ID: "outbox:f-owner-generation-2", Generation: 2})
	var current record.OwnerRun
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		var err error
		current, err = records.StartOwnerRun(ctx, tx, storedTaskID(t, tx, records, f.issue, 2, "f"), f.token, claim.RoleArchitect, time.Now())
		return err
	}); err != nil {
		t.Fatalf("start generation 2 owner: %v", err)
	}
	beforeVersions, beforeTasks := w.versionsOf(t, 2), w.tasksOf(t, 2)
	freshGrant := f.grant(t)
	answer := registerOwnerVersion(w.h, freshGrant, old.ID.String(), 2)
	if answer.Code < 400 || answer.Code >= 500 {
		t.Fatalf("old generation ID = %d %s, want refusal", answer.Code, answer.Body)
	}
	if got := w.versionsOf(t, 2); !reflect.DeepEqual(got, beforeVersions) {
		t.Fatalf("old generation ID changed versions to %+v", got)
	}
	if got := w.tasksOf(t, 2); !reflect.DeepEqual(got, beforeTasks) {
		t.Fatalf("old generation ID changed tasks to %q", got)
	}
	answer = registerOwnerVersion(w.h, freshGrant, current.ID.String(), 2)
	if answer.Code != http.StatusOK {
		t.Fatalf("current generation ID = %d %s, want 200", answer.Code, answer.Body)
	}
}
