package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// acceptPhase moves the root of the status harness's tree into at, the phase that makes it an
// ancestor the daemon has already accepted (setIssue, through recordtest.SeedAt).
func acceptPhase(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	setIssue(t, h, key, func(issue *record.Issue) { issue.Phase = at })
}

// holdFrom stands key at phase.Held, held from at: where a root whose worker died stands. The
// head its task's last step passed is wherever the hold left it, so a root held from retro or
// merging is accepted still (record.Accepted).
func holdFrom(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	setIssue(t, h, key, func(issue *record.Issue) { issue.Phase, issue.Hold = phase.Held, &record.Hold{From: at} })
}

// ownersIcebox is the owning architect's own write of icebox on key in Dispatch, as the event
// consumer delivers it: the move an architect makes to take a child out of the workflow, the first
// step of a restart, since Dispatch refuses an architect's backlog (only a person or the project's
// controller stops work through backlog). Dispatch shows the write at the issue's next sequence,
// and the write's event, whose actor is owner's session, is applied through handlers, the daemon's
// own chain. The daemon takes that write as it takes a person's move (dispatch://INFRA-3178/spec
// R1), so key leaves the workflow at the write's sequence and nothing sets it back.
func ownersIcebox(t *testing.T, h *harness, handlers []intake.Handler, statuses *statusRecorder, owner liveClaim, key string) {
	t.Helper()
	shown := statuses.issues[key]
	shown.Status, shown.LastSeq = "icebox", shown.LastSeq+1
	statuses.issues[key] = shown
	parent := ""
	if shown.Parent != nil {
		parent = *shown.Parent
	}
	icebox := intake.DispatchIssue{Key: key, Seq: shown.LastSeq, Type: "issue.updated", Status: "icebox", Title: shown.Title, Parent: parent,
		Rank: shown.Rank, HandedOver: shown.HandedOver, ResolvedRepo: shown.ResolvedRepo, ActorSession: owner.session}
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", fmt.Sprintf("owner-icebox-%s-%d", key, shown.LastSeq), icebox, handlers...); err != nil {
		t.Fatalf("apply the owning architect's icebox of %s: %v", key, err)
	}
	settleOwedPasses(t, h.store.Pool(), handlers...)
	if got := recordedChild(t, h, key); got == nil || got.Phase != phase.Done || got.Status != "icebox" || got.LastDispatchSeq != shown.LastSeq {
		t.Fatalf("%s after its owning architect's icebox = %#v, want it out of the workflow at phase done, status icebox, at the write's sequence %d",
			key, got, shown.LastSeq)
	}
}

func TestRerunTakesAChildBeforeItsSignedOffRootMerges(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   phase.Phase
		held bool
	}{
		{name: "retro", at: phase.Retro},
		{name: "merging", at: phase.Merging},
		{name: "held from retro", at: phase.Retro, held: true},
		{name: "held from merging", at: phase.Merging, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, handlers, statuses := statusHarness(t)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			ownersIcebox(t, h, handlers, statuses, architect, statusChild)
			if tc.held {
				holdFrom(t, h, statusRoot, tc.at)
			} else {
				acceptPhase(t, h, statusRoot, tc.at)
			}
			recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
			if recorder.Code != http.StatusOK {
				t.Fatalf("rerun under a root in %s = %d %s, want 200", tc.name, recorder.Code, recorder.Body)
			}
			if got := recordedChild(t, h, statusChild); got == nil || got.Tree != statusRoot || !record.InWorkflow(*got) {
				t.Fatalf("rerun recorded the child as %#v, want it back in the workflow in %s", got, statusRoot)
			}
			wantPhase := tc.at
			if tc.held {
				wantPhase = phase.Held
			}
			if got := recordedChild(t, h, statusRoot); got == nil || got.Phase != wantPhase {
				t.Fatalf("rerun left its root at %#v, want %s", got, wantPhase)
			}
		})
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
	}
	implementing := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	seed := func(t *testing.T) (*harness, liveClaim) {
		t.Helper()
		h, handlers, statuses := statusHarness(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		ownersIcebox(t, h, handlers, statuses, architect, statusChild)
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().DeletePlan(ctx, tx, statusRoot, 1)
		}); err != nil {
			t.Fatalf("replace the default plan of %s: %v", statusRoot, err)
		}
		seedOwnerActPlan(t, h, statusRoot, ownerActTaskSeed{id: "a", steps: steps})
		return h, architect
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

			// The architect's own move back is refused outside accepting, and moves nothing.
			refused(t, moveBack(t, h, architect.grant(t), statusRoot), http.StatusConflict, "BACKWARD_REFUSED")
			if got := readIssue(t, h, statusRoot); got.Phase != tc.at {
				t.Fatalf("%s after the architect's refused move back stands in %s, want %s", statusRoot, got.Phase, tc.at)
			}

			movedBack(t, h, tc.role, newLiveClaim(t, h, statusRoot, tc.role).grant(t))
		})
	}

	t.Run("held from retro", func(t *testing.T) {
		h, architect := seed(t)
		holdFrom(t, h, statusRoot, phase.Retro)

		implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
		refused(t, moveBack(t, h, implementer.grant(t), ""), http.StatusConflict, "BACKWARD_REFUSED")

		retry := map[string]any{"grantId": architect.grant(t), "issue": statusRoot, "decision": "retry",
			"reason": "Move the root back to implementing to correct its work."}
		if recorder := h.request(http.MethodPost, "/legion/v1/phase/retry", retry, nil); recorder.Code != http.StatusOK {
			t.Fatalf("the architect's retry of %s's hold = %d %s, want 200", statusRoot, recorder.Code, recorder.Body)
		}
		if got := readIssue(t, h, statusRoot); got.Phase != phase.Retro {
			t.Fatalf("%s after the retry stands in %s, want retro", statusRoot, got.Phase)
		}
		movedBack(t, h, claim.RoleImplementer, implementer.grant(t))
	})
}

func TestWaveReleaseTakesAGrandchildBeforeItsSignedOffRootMerges(t *testing.T) {
	h, _, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	acceptPhase(t, h, statusRoot, phase.Merging)
	acceptPhase(t, h, statusChild, phase.Done)
	const grandchild = "LEGION-300"
	parent := statusChild
	statuses.issues[grandchild] = dispatch.Issue{Key: grandchild, ResolvedRepo: "acme/widgets", Title: "grandchild",
		Status: "backlog", Parent: &parent, Rank: "C", LastSeq: 7}

	recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": architect.grant(t), "issues": []string{grandchild}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("release under a root in merging = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if got := recordedChild(t, h, grandchild); got == nil || got.Tree != statusRoot || got.Parent == nil || *got.Parent != statusChild || !record.InWorkflow(*got) {
		t.Fatalf("release recorded the grandchild as %#v, want it in %s's workflow under %s", got, statusRoot, statusChild)
	}
}
