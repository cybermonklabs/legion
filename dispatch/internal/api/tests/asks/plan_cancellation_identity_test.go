//go:build testhooks

package asks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

// identitySlot is a task slot of the v2 workflow read as its JSON holds it, so a test sees whether
// the cancellation member is absent, and its exact text where it is present.
type identitySlot struct {
	ID           string          `json:"id"`
	Key          string          `json:"key"`
	Authored     bool            `json:"authored"`
	Cancelled    bool            `json:"cancelled"`
	CancelReason *string         `json:"cancel_reason"`
	Cancellation json.RawMessage `json:"cancellation"`
}

// identityRig is a task workflow rig with the reads and writes of this file.
type identityRig struct {
	testserver.TaskWorkflowRig
}

func newIdentityRig(t *testing.T) identityRig {
	t.Helper()
	return identityRig{testserver.NewTaskWorkflowRig(t)}
}

func (rig identityRig) identitySlots(t *testing.T) []identitySlot {
	t.Helper()
	response := apitest.WantStatus(t, "read the workflow", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
	return apitest.DecodeBody[struct {
		Tasks []identitySlot `json:"tasks"`
	}](t, response).Tasks
}

// identitySlotOf answers the one slot whose id or key is name.
func (rig identityRig) identitySlotOf(t *testing.T, name string) identitySlot {
	t.Helper()
	var found []identitySlot
	for _, slot := range rig.identitySlots(t) {
		if slot.ID == name || slot.Key == name {
			found = append(found, slot)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the workflow holds %d slots named %s, want one: %+v", len(found), name, found)
	}
	return found[0]
}

// wantCancelledBy fails unless slot is cancelled and its cancellation member is exactly the plan
// write's: the plan id and the version, a JSON number that is 0 for a default plan.
func wantCancelledBy(t *testing.T, what string, slot identitySlot, plan string, version int) {
	t.Helper()
	want := fmt.Sprintf(`{"plan_id":%q,"version":%d}`, plan, version)
	if !slot.Cancelled || string(slot.Cancellation) != want {
		t.Errorf("%s: slot %s (%s) cancelled=%t holds cancellation %s, want %s", what, slot.ID, slot.Key, slot.Cancelled,
			memberText(slot.Cancellation), want)
	}
}

// wantNoCancellation fails unless slot is active, with no reason and no cancellation member at all:
// a slot that no write has cancelled.
func wantNoCancellation(t *testing.T, what string, slot identitySlot) {
	t.Helper()
	if slot.Cancelled || slot.CancelReason != nil || slot.Cancellation != nil {
		t.Errorf("%s: slot %s (%s) cancelled=%t reason=%s holds cancellation %s, want an active slot with no reason and no cancellation member",
			what, slot.ID, slot.Key, slot.Cancelled, reasonText(slot.CancelReason), memberText(slot.Cancellation))
	}
}

// wantRestored fails unless slot is active with no cancellation member at all, and holds reason,
// the reason of its last cancellation, exactly: a restore clears the cancellation and keeps its
// reason.
func wantRestored(t *testing.T, what string, slot identitySlot, reason string) {
	t.Helper()
	if slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason || slot.Cancellation != nil {
		t.Errorf("%s: slot %s (%s) cancelled=%t reason=%s holds cancellation %s, want an active slot that keeps the reason %q and holds no cancellation member",
			what, slot.ID, slot.Key, slot.Cancelled, reasonText(slot.CancelReason), memberText(slot.Cancellation), reason)
	}
}

func memberText(member json.RawMessage) string {
	if member == nil {
		return "(absent)"
	}
	return string(member)
}

// reasonText prints a slot's nullable reason, naming an absent one.
func reasonText(reason *string) string {
	if reason == nil {
		return "(none)"
	}
	return fmt.Sprintf("%q", *reason)
}

func wantReason(t *testing.T, what string, slot identitySlot, reason string) {
	t.Helper()
	if slot.CancelReason == nil || *slot.CancelReason != reason {
		t.Errorf("%s: slot %s holds reason %v, want %q", what, slot.ID, slot.CancelReason, reason)
	}
}

// ownerPlans uploads one plan document with a version for each selection and writes an owner's plan
// of one id at the version a selection names.
type ownerPlans struct {
	rig      identityRig
	id       string
	document string
}

func newOwnerPlans(t *testing.T, rig identityRig, versions int) ownerPlans {
	t.Helper()
	const blocks = ":::plan_task{#keep}\nKeep the work.\n:::\n\n" +
		":::plan_task{#drop}\nUpdate the index.\n:::\n\n" +
		":::plan_task{#extra}\nUpdate the appendix.\n:::\n"
	texts := make([]string, versions)
	for i := range texts {
		texts[i] = fmt.Sprintf("%s\nSelection %d.\n", blocks, i+1)
	}
	return ownerPlans{rig: rig, id: uuid.NewString(), document: apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", texts...)}
}

func (p ownerPlans) put(t *testing.T, generation, version int, tasks []string, cancellations ...report.PlanTaskCancellation) {
	t.Helper()
	body := map[string]any{"source": "owner", "generation": generation, "artifact_id": p.document, "version": version, "tasks": identityTasks(tasks)}
	if len(cancellations) > 0 {
		body["cancellations"] = cancellations
	}
	apitest.WantStatus(t, fmt.Sprintf("select version %d of the owner's plan", version),
		p.rig.Call(t, http.MethodPut, "/plans/"+p.id, p.rig.Daemon, body), http.StatusOK)
}

func identityTasks(ids []string) []map[string]any {
	tasks := make([]map[string]any, len(ids))
	for i, id := range ids {
		tasks[i] = map[string]any{"id": id, "role": "implementer"}
	}
	return tasks
}

// putDefaultPlan writes a default plan, version 0, under id, and answers the response body.
func (rig identityRig) putDefaultPlan(t *testing.T, id string, generation int, tasks []string, cancellations ...report.PlanTaskCancellation) string {
	t.Helper()
	body := map[string]any{"source": "default", "generation": generation, "tasks": identityTasks(tasks)}
	if len(cancellations) > 0 {
		body["cancellations"] = cancellations
	}
	return apitest.WantStatus(t, fmt.Sprintf("select default plan %s at generation %d", id, generation),
		rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, body), http.StatusOK).Body.String()
}

// TestATaskSlotsCancellationNamesTheWriteThatCancelledIt holds the v2 slot's cancellation to the
// plan write that removed the slot: its plan and version, zero for a default plan. A later write
// that leaves the slot cancelled keeps it, a restore clears it and keeps the reason, a later
// removal replaces that reason, with none where it names none, a replay of the write changes
// nothing, and a removal without a reason names its write as one with a reason does.
func TestATaskSlotsCancellationNamesTheWriteThatCancelledIt(t *testing.T) {
	t.Parallel()
	const reason = "Another task now updates the index."

	t.Run("a default plan names version zero, and a replay and a later plan keep it", func(t *testing.T) {
		t.Parallel()
		rig := newIdentityRig(t)
		rig.putDefaultPlan(t, uuid.NewString(), 1, []string{"keep", "drop"})
		wantNoCancellation(t, "before the removal", rig.identitySlotOf(t, "drop"))
		removal := uuid.NewString()
		first := rig.putDefaultPlan(t, removal, 2, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
		removed := rig.identitySlotOf(t, "drop")
		wantCancelledBy(t, "the default plan's removal", removed, removal, 0)
		wantReason(t, "the default plan's removal", removed, reason)
		if again := rig.putDefaultPlan(t, removal, 2, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason}); again != first {
			t.Errorf("the replay answered %s, want the first answer %s", again, first)
		}
		wantCancelledBy(t, "after the replay", rig.identitySlotOf(t, "drop"), removal, 0)
		rig.putDefaultPlan(t, uuid.NewString(), 3, []string{"keep", "extra"})
		wantCancelledBy(t, "after a later default plan that leaves the task out", rig.identitySlotOf(t, "drop"), removal, 0)
	})

	t.Run("a later unrelated version keeps the cancellation it does not make", func(t *testing.T) {
		t.Parallel()
		rig := newIdentityRig(t)
		plans := newOwnerPlans(t, rig, 4)
		plans.put(t, 1, 1, []string{"keep", "drop", "extra"})
		plans.put(t, 1, 2, []string{"keep", "extra"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
		wantCancelledBy(t, "version 2's removal", rig.identitySlotOf(t, "drop"), plans.id, 2)
		plans.put(t, 1, 3, []string{"keep", "extra"})
		wantCancelledBy(t, "after version 3, which changes only the document", rig.identitySlotOf(t, "drop"), plans.id, 2)
		const appendix = "The appendix is out of scope."
		plans.put(t, 1, 4, []string{"keep"}, report.PlanTaskCancellation{Task: "extra", Reason: appendix})
		wantCancelledBy(t, "after version 4, which removes another task", rig.identitySlotOf(t, "drop"), plans.id, 2)
		wantCancelledBy(t, "version 4's removal", rig.identitySlotOf(t, "extra"), plans.id, 4)
	})

	t.Run("an authored removal without a reason names its write", func(t *testing.T) {
		t.Parallel()
		rig := newIdentityRig(t)
		plans := newOwnerPlans(t, rig, 2)
		plans.put(t, 1, 1, []string{"keep", "drop"})
		plans.put(t, 1, 2, []string{"keep"})
		removed := rig.identitySlotOf(t, "drop")
		wantCancelledBy(t, "the removal without a reason", removed, plans.id, 2)
		if !removed.Authored || removed.CancelReason != nil {
			t.Errorf("the removed slot is authored=%t with reason %v, want an authored slot with no reason", removed.Authored, removed.CancelReason)
		}
	})

	t.Run("a task id another slot reused keeps each slot's own write", func(t *testing.T) {
		t.Parallel()
		rig := newIdentityRig(t)
		rig.putDefaultPlan(t, uuid.NewString(), 1, []string{"keep", "drop"})
		plans := newOwnerPlans(t, rig, 2)
		plans.put(t, 2, 1, []string{"keep", "drop"})
		authored := ""
		for _, slot := range rig.identitySlots(t) {
			if slot.ID == "drop" && slot.Key != "default/drop" {
				authored = slot.Key
			}
		}
		if authored == "" {
			t.Fatalf("the owner's plan made no second slot for task drop: %+v", rig.identitySlots(t))
		}
		wantCancelledBy(t, "the default slot the owner's plan replaced", rig.identitySlotOf(t, "default/drop"), plans.id, 1)
		wantNoCancellation(t, "the authored slot that reuses the id", rig.identitySlotOf(t, authored))
		plans.put(t, 2, 2, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
		wantCancelledBy(t, "the authored slot's removal", rig.identitySlotOf(t, authored), plans.id, 2)
		wantCancelledBy(t, "the default slot after the authored slot's removal", rig.identitySlotOf(t, "default/drop"), plans.id, 1)
	})

	for _, pair := range []struct{ name, second string }{
		{name: "identical reasons", second: reason},
		{name: "different reasons", second: "The index is generated now."},
	} {
		t.Run("two cancellations around a restore with "+pair.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdentityRig(t)
			plans := newOwnerPlans(t, rig, 4)
			plans.put(t, 1, 1, []string{"keep", "drop"})
			plans.put(t, 1, 2, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
			first := rig.identitySlotOf(t, "drop")
			wantCancelledBy(t, "the first cancellation", first, plans.id, 2)
			plans.put(t, 1, 3, []string{"keep", "drop"})
			wantRestored(t, "the restore", rig.identitySlotOf(t, "drop"), reason)
			plans.put(t, 1, 4, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: pair.second})
			second := rig.identitySlotOf(t, "drop")
			wantCancelledBy(t, "the second cancellation", second, plans.id, 4)
			wantReason(t, "the second cancellation", second, pair.second)
			if second.Key != first.Key || string(second.Cancellation) == string(first.Cancellation) {
				t.Errorf("the two cancellations of slot %s (then %s) both read %s, want two cancellations of one slot",
					first.Key, second.Key, memberText(second.Cancellation))
			}
		})
	}

	t.Run("two default plans cancel with identical reasons around a restore and a replay", func(t *testing.T) {
		t.Parallel()
		rig := newIdentityRig(t)
		rig.putDefaultPlan(t, uuid.NewString(), 1, []string{"keep", "drop"})
		firstRemoval := uuid.NewString()
		firstAnswer := rig.putDefaultPlan(t, firstRemoval, 2, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
		wantCancelledBy(t, "the first default removal", rig.identitySlotOf(t, "drop"), firstRemoval, 0)
		rig.putDefaultPlan(t, uuid.NewString(), 3, []string{"keep", "drop"})
		wantRestored(t, "the restore", rig.identitySlotOf(t, "drop"), reason)
		if again := rig.putDefaultPlan(t, firstRemoval, 2, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason}); again != firstAnswer {
			t.Errorf("the replay of the first removal answered %s, want %s", again, firstAnswer)
		}
		wantRestored(t, "after a replay of the first removal", rig.identitySlotOf(t, "drop"), reason)
		secondRemoval := uuid.NewString()
		rig.putDefaultPlan(t, secondRemoval, 4, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
		wantCancelledBy(t, "the second default removal", rig.identitySlotOf(t, "drop"), secondRemoval, 0)
	})

	t.Run("a restore before any read leaves no cancellation", func(t *testing.T) {
		t.Parallel()
		rig := newIdentityRig(t)
		plans := newOwnerPlans(t, rig, 4)
		plans.put(t, 1, 1, []string{"keep", "drop"})
		plans.put(t, 1, 2, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
		plans.put(t, 1, 3, []string{"keep", "drop"})
		wantRestored(t, "the first read, after the restore", rig.identitySlotOf(t, "drop"), reason)
		plans.put(t, 1, 4, []string{"keep"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
		wantCancelledBy(t, "the cancellation after the restore", rig.identitySlotOf(t, "drop"), plans.id, 4)
	})

	t.Run("a write that restores one task and removes another names only its removal", func(t *testing.T) {
		t.Parallel()
		rig := newIdentityRig(t)
		const appendix = "The appendix is out of scope."
		rig.putDefaultPlan(t, uuid.NewString(), 1, []string{"keep", "drop", "named"})
		rig.putDefaultPlan(t, uuid.NewString(), 2, []string{"keep", "named"}, report.PlanTaskCancellation{Task: "drop", Reason: reason})
		both := uuid.NewString()
		rig.putDefaultPlan(t, both, 3, []string{"keep", "drop"}, report.PlanTaskCancellation{Task: "named", Reason: appendix})
		wantRestored(t, "the task the write restores", rig.identitySlotOf(t, "drop"), reason)
		wantCancelledBy(t, "the task the same write removes", rig.identitySlotOf(t, "named"), both, 0)
		again := uuid.NewString()
		rig.putDefaultPlan(t, again, 4, []string{"keep", "named"})
		dropped := rig.identitySlotOf(t, "drop")
		wantCancelledBy(t, "the task a later write removes again, without a reason", dropped, again, 0)
		if dropped.CancelReason != nil {
			t.Errorf("the task a later write removes again, without a reason, holds reason %q, want none: a new cancellation replaces the reason a restore kept",
				*dropped.CancelReason)
		}
		wantRestored(t, "the task the later write restores", rig.identitySlotOf(t, "named"), appendix)
	})
}
