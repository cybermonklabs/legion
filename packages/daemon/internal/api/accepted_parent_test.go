package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func acceptPhase(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	setIssue(t, h, key, func(issue *record.Issue) { issue.Phase = at })
}

func holdFrom(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	setIssue(t, h, key, func(issue *record.Issue) { issue.Phase, issue.Hold = phase.Held, &record.Hold{From: at} })
}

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
	if got := recordedChild(t, h, key); got == nil || got.Phase != phase.Done || got.Status != "backlog" || got.LastDispatchSeq != shown.LastSeq {
		t.Fatalf("%s after its owning architect's backlog = %#v, want it out of the workflow at phase done, status backlog, at the write's sequence %d",
			key, got, shown.LastSeq)
	}
}

// The role that works a signed-off root's retro or merge moves the root back; the architect's own
// move back is refused outside accepting. No role can move a root back while its owner's stop holds
// it from retro, the hold this release writes there (an earlier release's generic hold is released
// by store migration 20261223231252_obsolete_holds).
func TestTheRoleWorkingASignedOffRootCanMoveItBack(t *testing.T) {
	t.Parallel()
	steps := []struct {
		role, key string
		typ       plan.Type
		agent     claim.Agent
	}{
		{role: "implementer", typ: plan.TypeImplementation, agent: "implementer"},
		{role: "reviewer", typ: plan.TypeReview, agent: "reviewer"},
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
		if got := planTasksOf(t, h, statusRoot)["a"]; got.Place != implementing {
			t.Fatalf("task a of %s after the %s's move back = %+v, want it at its implementing step", statusRoot, role, got)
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
			acceptPhase(t, h, statusRoot, tc.at)

			refused(t, moveBack(t, h, architect.grant(t), statusRoot), http.StatusConflict, "BACKWARD_REFUSED")
			if got := readIssue(t, h, statusRoot); got.Phase != tc.at {
				t.Fatalf("%s after the architect's refused move back stands in %s, want %s", statusRoot, got.Phase, tc.at)
			}

			movedBack(t, h, tc.role, newLiveClaim(t, h, statusRoot, tc.role).grant(t))
		})
	}

	t.Run("held from retro", func(t *testing.T) {
		h, _ := seed(t)
		heldByStop(t, h, statusRoot, phase.Retro)

		implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
		refused(t, moveBack(t, h, implementer.grant(t), ""), http.StatusConflict, "BACKWARD_REFUSED")
		if got := readIssue(t, h, statusRoot); got.Phase != phase.Held {
			t.Fatalf("%s after the refused move stands in %s, want held", statusRoot, got.Phase)
		}
	})
}
