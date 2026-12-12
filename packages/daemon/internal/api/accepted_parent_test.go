package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
// ancestor the daemon has already accepted.
func acceptPhase(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	if _, err := h.store.Pool().Exec(context.Background(), "update issues set phase = $2 where key = $1", key, string(at)); err != nil {
		t.Fatalf("move %s into %s: %v", key, at, err)
	}
}

// holdFrom stands key at phase.Held, held from at: where a root whose worker died stands. The
// head its task's last step passed is wherever the hold left it, so a root held from retro or
// merging is accepted still (record.Accepted).
func holdFrom(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	if _, err := h.store.Pool().Exec(context.Background(), "update issues set phase = $2, held_from = $3 where key = $1",
		key, string(phase.Held), string(at)); err != nil {
		t.Fatalf("hold %s from %s: %v", key, at, err)
	}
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
	if got := recordedChild(t, h, key); got == nil || got.Phase != phase.Done || got.Status != "backlog" || got.LastDispatchSeq != shown.LastSeq {
		t.Fatalf("%s after its owning architect's backlog = %#v, want it out of the workflow at phase done, status backlog, at the write's sequence %d",
			key, got, shown.LastSeq)
	}
}

// A6. Both doors refuse a child under a root held from an accepted phase, as they refuse one
// under a root standing in that phase itself: a worker that dies leaves its issue at held with
// the phase it left recorded, and the head the last step of its task passed is accepted still.
// Read by the phase alone the hold let work in beneath such a head — rerun_child and
// release_children both took it — and the waiting line offered that work a slot of its own.
func TestTheDoorsRefuseAChildUnderARootHeldFromAnAcceptedPhase(t *testing.T) {
	for _, from := range []phase.Phase{phase.Retro, phase.Merging} {
		t.Run(string(from), func(t *testing.T) {
			h, handlers, statuses := statusHarness(t)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			ownersBacklog(t, h, handlers, statuses, architect, statusChild)
			holdFrom(t, h, statusRoot, from)

			recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
			if sentence := refused(t, recorder, http.StatusConflict, "CHILD_UNDER_ACCEPTED_PARENT"); !strings.Contains(sentence, statusRoot) {
				t.Fatalf("rerun refusal under a root held from %s says %q, want it to name %s", from, sentence, statusRoot)
			}

			// The same for a child Dispatch holds in backlog that the daemon has never recorded,
			// which release_children reads the chain of from the Dispatch parent it read.
			const grandchild = "LEGION-300"
			parent := statusChild
			statuses.issues[grandchild] = dispatch.Issue{Key: grandchild, ResolvedRepo: "acme/widgets", Title: "grandchild",
				Status: "backlog", Parent: &parent, Rank: "C", LastSeq: 7}
			writes := len(statuses.writes)

			recorder = h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": architect.grant(t), "issues": []string{grandchild}}, nil)
			if sentence := refused(t, recorder, http.StatusConflict, "CHILD_UNDER_ACCEPTED_PARENT"); !strings.Contains(sentence, statusRoot) {
				t.Fatalf("release refusal under a root held from %s says %q, want it to name %s", from, sentence, statusRoot)
			}
			if len(statuses.writes) != writes {
				t.Fatalf("Dispatch writes of the refused release = %#v, want none", statuses.writes[writes:])
			}
		})
	}
}

// A6. rerun_child is refused while an ancestor of the child has already been accepted: an issue
// entering the workflow beneath a head on its way to the merge queue would let that head merge
// without carrying it. The refusal names the ancestor, and is lifted once that ancestor closes.
func TestRerunChildIsRefusedUnderAnAcceptedAncestor(t *testing.T) {
	for _, at := range []phase.Phase{phase.Retro, phase.Merging} {
		t.Run(string(at), func(t *testing.T) {
			h, handlers, statuses := statusHarness(t)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			ownersBacklog(t, h, handlers, statuses, architect, statusChild)
			acceptPhase(t, h, statusRoot, at)

			recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
			if sentence := refused(t, recorder, http.StatusConflict, "CHILD_UNDER_ACCEPTED_PARENT"); !strings.Contains(sentence, statusRoot) {
				t.Fatalf("rerun refusal under a root in %s says %q, want it to name %s", at, sentence, statusRoot)
			}

			// Once the ancestor has closed there is no order left to keep, and the rerun runs.
			acceptPhase(t, h, statusRoot, phase.Done)
			if recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil); recorder.Code != http.StatusOK {
				t.Fatalf("rerun once the ancestor closed = %d %s, want 200", recorder.Code, recorder.Body)
			}
		})
	}
}

// The refusal under an accepted ancestor names the ancestor's head as the head the last step of
// its task passed, which is true of every plan: an issue stands in retro or merging
// (record.Accepted) only once its task's last step has passed, whatever that step is, while a
// plan with no reviewer step (`implementer tester`) has no reviewed head at all. The sentence is
// the daemon's to word, so this holds the refusal to its status and code and to what it changed:
// nothing, no Dispatch write and the child still out of the workflow.
func TestTheRefusalUnderAnAcceptedAncestorNamesTheHeadItsLastStepPassed(t *testing.T) {
	h, handlers, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	ownersBacklog(t, h, handlers, statuses, architect, statusChild)
	acceptPhase(t, h, statusRoot, phase.Retro)
	writes := len(statuses.writes)

	refused(t, h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil),
		http.StatusConflict, "CHILD_UNDER_ACCEPTED_PARENT")
	if len(statuses.writes) != writes {
		t.Fatalf("Dispatch writes of the refused rerun = %#v, want none", statuses.writes[writes:])
	}
	if got := recordedChild(t, h, statusChild); got == nil || got.Phase != phase.Done {
		t.Fatalf("%s after the refused rerun = %#v, want it still out of the workflow at phase done", statusChild, got)
	}
}

// The refusal under an accepted root names a remedy the root's own record allows, and that remedy
// is taken. Waiting for the root to close is none: a root that closes lingers, and a lingering
// tree runs no child again (TREE_LINGERING). The architect's own move back of its root is refused
// outside accepting, so the refusal names the role that works the root's retro or merge and the
// operation that role makes; that role's move back is taken, and the rerun after it is taken too.
// The root walks a real plan task that stands at its retro or merge place, so the role the
// workflow takes the move from is the one the task's running step names. A root held from retro
// stands in a phase no role runs: the implementer's move back of it is refused until the root's
// architect retries the hold, and taken after.
func TestTheRoleWorkingAnAcceptedRootMovesItBackAndTheRerunIsTaken(t *testing.T) {
	steps := []struct {
		role, key string
		typ       plan.Type
		agent     claim.Agent
	}{
		{role: "implementer", typ: plan.TypeImplementation, agent: "implementer"},
		{role: "reviewer", typ: plan.TypeReview, agent: "reviewer"},
	}
	implementing := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	// seed is the live tree with its child out of the workflow by its architect's backlog, and its
	// root's one task a at place, its retro or its merge; held holds the task there, as a failed
	// claim does.
	seed := func(t *testing.T, place string, held bool) (*harness, liveClaim) {
		t.Helper()
		h, handlers, statuses := statusHarness(t, func(opts *Options) {
			opts.Acceptance = opts.Handlers[1].(AcceptanceJudge)
		})
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		ownersBacklog(t, h, handlers, statuses, architect, statusChild)
		seedOwnerActPlan(t, h, statusRoot, ownerActTaskSeed{id: "a", steps: steps, state: record.TaskRunning, place: 1})
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			if err := records.MoveTask(ctx, tx, statusRoot, 1, "a", record.TaskPlace{Kind: place}, record.TaskRunning); err != nil || !held {
				return err
			}
			return records.HoldTask(ctx, tx, statusRoot, 1, "a", "")
		}); err != nil {
			t.Fatalf("move task a of %s to its %s: %v", statusRoot, place, err)
		}
		return h, architect
	}
	rerun := func(t *testing.T, h *harness, architect liveClaim) *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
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
	// movedBackAndRerun fails unless role's move back of the root through grant is taken, puts task a
	// at its implementing step, and lets the rerun of the child be taken.
	movedBackAndRerun := func(t *testing.T, h *harness, architect liveClaim, role claim.Role, grant string) {
		t.Helper()
		if recorder := moveBack(t, h, grant, ""); recorder.Code != http.StatusOK {
			t.Fatalf("the %s's move of %s back = %d %s, want 200", role, statusRoot, recorder.Code, recorder.Body)
		}
		if got := planTasksOf(t, h, statusRoot)["a"]; got.Place != implementing {
			t.Fatalf("task a of %s after the %s's move back = %+v, want it at its implementing step", statusRoot, role, got)
		}
		if recorder := rerun(t, h, architect); recorder.Code != http.StatusOK {
			t.Fatalf("rerun once %s moved back = %d %s, want 200", statusRoot, recorder.Code, recorder.Body)
		}
		if got := recordedChild(t, h, statusChild); got == nil || got.Phase == phase.Done {
			t.Fatalf("%s after the rerun = %#v, want it back in the workflow", statusChild, got)
		}
	}

	for _, tc := range []struct {
		at    phase.Phase
		place string
		role  claim.Role
	}{
		{at: phase.Retro, place: record.PlaceRetro, role: claim.RoleImplementer},
		{at: phase.Merging, place: record.PlaceMerge, role: claim.RoleMerger},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			h, architect := seed(t, tc.place, false)
			acceptPhase(t, h, statusRoot, tc.at)

			message := refused(t, rerun(t, h, architect), http.StatusConflict, "CHILD_UNDER_ACCEPTED_PARENT")
			for _, next := range []string{string(tc.role), "request_backward_move"} {
				if !strings.Contains(message, next) {
					t.Fatalf("the refusal under a root in %s says %q, want it to name %s, which the next call needs", tc.at, message, next)
				}
			}

			// The architect's own move back is refused outside accepting, and moves nothing.
			refused(t, moveBack(t, h, architect.grant(t), statusRoot), http.StatusConflict, "BACKWARD_REFUSED")
			if got := readIssue(t, h, statusRoot); got.Phase != tc.at {
				t.Fatalf("%s after the architect's refused move back stands in %s, want %s", statusRoot, got.Phase, tc.at)
			}

			movedBackAndRerun(t, h, architect, tc.role, newLiveClaim(t, h, statusRoot, tc.role).grant(t))
		})
	}

	t.Run("held from retro", func(t *testing.T) {
		h, architect := seed(t, record.PlaceRetro, true)
		holdFrom(t, h, statusRoot, phase.Retro)

		message := refused(t, rerun(t, h, architect), http.StatusConflict, "CHILD_UNDER_ACCEPTED_PARENT")
		if !strings.Contains(message, "retry_or_escalate") {
			t.Fatalf("the refusal under a root held from retro says %q, want it to name retry_or_escalate, which the next call needs", message)
		}
		implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
		refused(t, moveBack(t, h, implementer.grant(t), ""), http.StatusConflict, "BACKWARD_REFUSED")

		retry := map[string]any{"grantId": architect.grant(t), "issue": statusRoot, "decision": "retry",
			"reason": "Move " + statusRoot + " back to implementing with request_backward_move, so " + statusChild + " can run again."}
		if recorder := h.request(http.MethodPost, "/legion/v1/phase/retry", retry, nil); recorder.Code != http.StatusOK {
			t.Fatalf("the architect's retry of %s's hold = %d %s, want 200", statusRoot, recorder.Code, recorder.Body)
		}
		if got := readIssue(t, h, statusRoot); got.Phase != phase.Retro {
			t.Fatalf("%s after the retry stands in %s, want retro", statusRoot, got.Phase)
		}
		movedBackAndRerun(t, h, architect, claim.RoleImplementer, implementer.grant(t))
	})
}

// A6. release_children is refused the same way, for a child Dispatch holds in backlog that the
// daemon has never recorded: the chain is read from the Dispatch parent the release itself read,
// and it is walked past a parent already done, so a grandchild under a done parent is refused by
// whichever issue above it is still merging.
func TestWaveReleaseIsRefusedForAGrandchildUnderADoneParent(t *testing.T) {
	h, _, statuses := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	acceptPhase(t, h, statusRoot, phase.Merging)
	acceptPhase(t, h, statusChild, phase.Done)
	const grandchild = "LEGION-300"
	parent := statusChild
	statuses.issues[grandchild] = dispatch.Issue{Key: grandchild, ResolvedRepo: "acme/widgets", Title: "grandchild",
		Status: "backlog", Parent: &parent, Rank: "C", LastSeq: 7}

	recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": architect.grant(t), "issues": []string{grandchild}}, nil)
	sentence := refused(t, recorder, http.StatusConflict, "CHILD_UNDER_ACCEPTED_PARENT")
	if !strings.Contains(sentence, statusRoot) || !strings.Contains(sentence, grandchild) {
		t.Fatalf("release refusal of a grandchild under a merged root says %q, want it to name %s and %s", sentence, grandchild, statusRoot)
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none: the whole wave is refused before anything is written", statuses.writes)
	}
	if recorded := recordedChild(t, h, grandchild); recorded != nil {
		t.Fatalf("the refused grandchild = %#v, want it unrecorded", recorded)
	}

	// With the root back before acceptance the same release is taken.
	acceptPhase(t, h, statusRoot, phase.Implementing)
	if recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": architect.grant(t), "issues": []string{grandchild}}, nil); recorder.Code != http.StatusOK {
		t.Fatalf("release once the root is back in implementing = %d %s, want 200", recorder.Code, recorder.Body)
	}
}

// A6. The refusal is the daemon's own reading of its records, so the ancestor it names is the
// one record.AcceptedAncestor finds over the tree: the nearest issue above the child in retro or
// merging, found by walking past a parent that is already done.
func TestTheAcceptedAncestorIsFoundByWalkingThePartlyDoneChain(t *testing.T) {
	h, _, _ := statusHarness(t)
	acceptPhase(t, h, statusRoot, phase.Merging)
	acceptPhase(t, h, statusChild, phase.Done)
	parent := statusChild
	h.recordIssue(record.Issue{Key: "LEGION-300", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: statusRoot, Parent: &parent, Project: testDispatchProject, Title: "grandchild", Phase: phase.Admitted,
		Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "C", LastDispatchSeq: 7})

	var ancestor string
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ancestor, err = record.AcceptedAncestorOf(context.Background(), record.NewStore(), tx, statusRoot, "LEGION-300", "")
		return err
	}); err != nil {
		t.Fatalf("read the accepted ancestor: %v", err)
	}
	if ancestor != statusRoot {
		t.Fatalf("the accepted ancestor of the grandchild = %q, want %s", ancestor, statusRoot)
	}
}
