package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func acceptPhase(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	setIssue(t, h, key, func(issue *record.Issue) { issue.Phase = at })
}

// ownersBacklog is the owning architect's own write of backlog on key in Dispatch, as the event
// consumer delivers it. Dispatch shows the write at the issue's next sequence, and the write's
// event, whose actor is owner's session, is applied through handlers, the daemon's own chain. The
// daemon takes that write as it takes a person's move (dispatch://INFRA-3178/spec R1), so key
// leaves the workflow at the write's sequence and nothing sets it back.
func ownersBacklog(t *testing.T, h *harness, handlers []intake.Handler, statuses *statusRecorder, owner liveClaim, key string) {
	t.Helper()
	shown := statuses.issues[key]
	shown.Status, shown.LastSeq = "backlog", shown.LastSeq+1
	statuses.issues[key] = shown
	parent := ""
	if shown.Parent != nil {
		parent = *shown.Parent
	}
	backlog := intake.DispatchIssue{Key: key, Seq: shown.LastSeq, Type: "issue.updated", Status: "backlog", Title: shown.Title, Parent: parent,
		Rank: shown.Rank, HandedOver: shown.HandedOver, ResolvedRepo: shown.ResolvedRepo, ActorSession: owner.session}
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", fmt.Sprintf("owner-backlog-%s-%d", key, shown.LastSeq), backlog, handlers...); err != nil {
		t.Fatalf("apply the owning architect's backlog of %s: %v", key, err)
	}
	settleOwedPasses(t, h.store.Pool(), handlers...)
	if got := readIssue(t, h, key); got == nil || got.Phase != phase.Done || got.Status != "backlog" || got.LastDispatchSeq != shown.LastSeq {
		t.Fatalf("%s after its owning architect's backlog = %#v, want it out of the workflow at phase done, status backlog, at the write's sequence %d",
			key, got, shown.LastSeq)
	}
}

func TestTheRoleWorkingASignedOffRootCanMoveItBack(t *testing.T) {
	steps := []struct {
		role, key string
		typ       plan.Type
		agent     claim.Agent
	}{
		{role: "implementer", typ: plan.TypeImplementation, agent: "implementer"},
		{role: "reviewer", typ: plan.TypeReview, agent: "reviewer"},
		{role: "acceptance", key: "owner", typ: plan.TypeReview},
	}
	implementing := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	seed := func(t *testing.T) (*harness, liveClaim) {
		t.Helper()
		h, handlers, statuses := statusHarness(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		ownersBacklog(t, h, handlers, statuses, architect, statusChild)
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().DeletePlan(ctx, tx, statusRoot, 1)
		}); err != nil {
			t.Fatalf("replace the default plan of %s: %v", statusRoot, err)
		}
		seedOwnerActPlan(t, h, statusRoot, ownerActTaskSeed{id: "a", steps: steps})
		return h, architect
	}
	// A run from before retros ran beside their merges still enters retro at sign-off.
	signOffIntoRetro := func(t *testing.T, h *harness, architect liveClaim) {
		t.Helper()
		acceptPhase(t, h, statusRoot, phase.Accepting)
		answer := h.request(http.MethodPost, "/legion/v1/signoff", SignOffRequest{
			GrantID: architect.grant(t), Issue: statusRoot,
		}, nil)
		if answer.Code != http.StatusOK {
			t.Fatalf("sign-off of %s = %d %s, want 200", statusRoot, answer.Code, answer.Body)
		}
		if at := issuePhaseOf(t, h, statusRoot); at != phase.Retro {
			t.Fatalf("%s after sign-off stands in %s, want retro", statusRoot, at)
		}
		run := entryRunOf(t, h, statusRoot, claim.RoleImplementer)
		if run.Mark != record.RunOpen || run.Ref.Kind() != record.PlaceRetro || run.Entry.Entry == 0 {
			t.Fatalf("the implementer's run after sign-off = %+v, want an open retro entry", run)
		}
	}
	// moveBack is grant's request_backward_move of the root to implementing: an architect's names
	// the root as issue, and a phase worker's names none, since it moves its own issue.
	moveBack := func(t *testing.T, h *harness, grant, issue string) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"grantId": grant, "to": "implementing", "reason": statusChild + " runs again beneath it"}
		if issue != "" {
			body["issue"] = issue
		}
		return h.request(http.MethodPost, "/legion/v1/phase/backward", body, nil)
	}
	movedBack := func(t *testing.T, h *harness, role claim.Role, grant string) {
		t.Helper()
		if recorder := moveBack(t, h, grant, ""); recorder.Code != http.StatusOK {
			t.Fatalf("the %s's move of %s back = %d %s, want 200", role, statusRoot, recorder.Code, recorder.Body)
		}
		if got := planTasksOf(t, h, statusRoot)["a"]; got.State != record.TaskRunning || got.Place != implementing {
			t.Fatalf("task a of %s after the %s's move back = %+v, want it running at its implementing step", statusRoot, role, got)
		}
		if at := issuePhaseOf(t, h, statusRoot); at != phase.Implementing {
			t.Fatalf("%s after the %s's move back stands in %s, want implementing", statusRoot, role, at)
		}
	}

	for _, tc := range []struct {
		at   phase.Phase
		role claim.Role
	}{
		{at: phase.Retro, role: claim.RoleImplementer},
		{at: phase.Merging, role: claim.RoleMerger},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			h, architect := seed(t)
			if tc.at == phase.Retro {
				signOffIntoRetro(t, h, architect)
			} else {
				acceptPhase(t, h, statusRoot, tc.at)
			}

			// The architect's own move back is refused outside accepting, and moves nothing.
			refused(t, moveBack(t, h, architect.grant(t), statusRoot), http.StatusConflict, "BACKWARD_REFUSED")
			if got := readIssue(t, h, statusRoot); got.Phase != tc.at {
				t.Fatalf("%s after the architect's refused move back stands in %s, want %s", statusRoot, got.Phase, tc.at)
			}

			movedBack(t, h, tc.role, newLiveClaim(t, h, statusRoot, tc.role).grant(t))
		})
	}

	t.Run("stopped from retro", func(t *testing.T) {
		h, architect := seed(t)
		signOffIntoRetro(t, h, architect)
		implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
		if stopped := stopTask(h, architect.grant(t), statusRoot, "a"); stopped.Code != http.StatusOK {
			t.Fatalf("stop task a of %s = %d %s, want 200", statusRoot, stopped.Code, stopped.Body)
		}

		refused(t, moveBack(t, h, implementer.grant(t), ""), http.StatusConflict, "BACKWARD_REFUSED")
		if got := readIssue(t, h, statusRoot); got.Phase != phase.Held || got.Hold == nil ||
			got.Hold.Reason != record.HoldTaskStopped || got.Hold.From != phase.Retro {
			t.Fatalf("%s after the refused move stands in %s with hold %+v, want stopped from retro", statusRoot, got.Phase, got.Hold)
		}
		if got := planTasksOf(t, h, statusRoot)["a"]; got.State != record.TaskStopped || got.Place.Kind != record.PlaceRetro {
			t.Fatalf("task a of %s after the refused move = %+v, want it still stopped at retro", statusRoot, got)
		}
	})
}
