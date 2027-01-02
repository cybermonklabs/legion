package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestEachAcceptedCheckVariantRunsUnderItsRecordedRoleAgentAndModel runs four implementations of one
// issue on the real daemon, the scratch Dispatch and a controlled runtime: one checked by a tester
// alone, one by a reviewer alone, one by a tester and a reviewer of distinct agents that use one model,
// and one by a tester and a reviewer that share one agent key. Each check starts as its recorded role,
// on its recorded agent and model, at the exact attempt and revision it checks; each report gets its
// receipt; and no task, as none merges, gains a merger.
func TestEachAcceptedCheckVariantRunsUnderItsRecordedRoleAgentAndModel(t *testing.T) {
	t.Parallel()
	const model = "test-provider/checking-model"
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) { r.cfg.Models = []string{model} })
	s := newAgentsRun(r, client)
	s.plan(
		agentsTask("b", `role="implementer" merges="false"`, "Build part B."),
		agentsTask("bt", fmt.Sprintf(`role="tester" needs=%[1]q attests=%[1]q`, s.ref("b")), "Test part B."),
		agentsTask("c", `role="implementer" merges="false"`, "Build part C."),
		agentsTask("cr", fmt.Sprintf(`role="reviewer" needs=%[1]q attests=%[1]q`, s.ref("c")), "Review part C."),
		agentsTask("m", `role="implementer" merges="false"`, "Build part M."),
		agentsTask("mt", fmt.Sprintf(`role="tester" agent="m-tester" model=%[2]q needs=%[1]q attests=%[1]q`, s.ref("m"), model), "Test part M."),
		agentsTask("mr", fmt.Sprintf(`role="reviewer" agent="m-reviewer" model=%[2]q needs=%[1]q attests=%[1]q`, s.ref("m"), model), "Review part M."),
		agentsTask("k", `role="implementer" merges="false"`, "Build part K."),
		agentsTask("kt", fmt.Sprintf(`role="tester" agent="checker" model=%[2]q needs=%[1]q attests=%[1]q`, s.ref("k"), model), "Test part K."),
		agentsTask("kr", fmt.Sprintf(`role="reviewer" agent="checker" model=%[2]q needs=%[1]q attests=%[1]q`, s.ref("k"), model), "Review part K."),
	)

	built := s.takeWithin(20*time.Second, "the four implementations", 4, "b", "c", "m", "k")
	heads := map[string]string{}
	for _, id := range []string{"b", "c", "m", "k"} {
		heads[id] = s.build(id)
		s.report(built[id], report.Facts{Summary: "Part " + id + " is built.", Commit: heads[id], Body: "{}"})
	}

	checks := s.takeWithin(20*time.Second, "the checks of the four implementations", 5, "bt", "cr", "mt", "mr", "kt", "kr")
	first, second := "kt", "kr"
	if _, tested := checks["kt"]; !tested {
		first, second = "kr", "kt"
	}
	verify := func(id, input string, role claim.Role, agent, wantModel string, check attestationTask) {
		t.Helper()
		s.requireBrief("the brief of "+id+" names its role", check, string(role), "")
		s.requireAttests(check, built[input])
		if check.placement.Revision != heads[input] || check.saved.Attempt != check.start.Run {
			t.Errorf("%s checks the revision %s on attempt %s (launch saved for %s), want %s's reported revision %s on its own attempt",
				id, check.placement.Revision, check.start.Run, check.saved.Attempt, input, heads[input])
		}
		start := s.lastStart(check.worker.token)
		slot, _ := check.worker.token.Slot()
		if start.Spec.Role != role || wantModel != "" && start.Spec.Model != wantModel || agent != "" && string(slot) != agent {
			t.Errorf("%s started as role %s on model %q in the slot %s, want role %s on model %q in the slot %q",
				id, start.Spec.Role, start.Spec.Model, slot, role, wantModel, agent)
		}
		attempt := attestationAttempt(t, readTypedPlan(t, client, r.key), check.start.Run)
		if attempt.Definition.Role != string(role) || attempt.Definition.Agent != agent || attempt.Definition.Model != wantModel {
			t.Errorf("Dispatch records %s as role %q, agent %q and model %q, want %s, %q and %q",
				id, attempt.Definition.Role, attempt.Definition.Agent, attempt.Definition.Model, role, agent, wantModel)
		}
		receipt := check.submit(t, client, report.Facts{Summary: id + " passes.", Commit: heads[input], Verdict: "pass", Body: "{}"})
		s.end(check)
		if receipt.Status != report.Accepted || receipt.Run != check.start.Run {
			t.Errorf("the report of %s got the receipt %+v, want it accepted on attempt %s", id, receipt, check.start.Run)
		}
		if role == claim.RoleReviewer && !attestationAttempt(t, readTypedPlan(t, client, r.key), check.start.Run).PassStands {
			t.Errorf("the reviewer %s's pass on %s does not stand", id, input)
		}
	}
	t.Run("a tester alone checks its implementation", func(t *testing.T) {
		verify("bt", "b", claim.RoleTester, "", "", checks["bt"])
	})
	t.Run("a reviewer alone checks its implementation", func(t *testing.T) {
		verify("cr", "c", claim.RoleReviewer, "", "", checks["cr"])
	})
	t.Run("a tester and a reviewer of distinct agents use one model", func(t *testing.T) {
		if checks["mt"].worker.token == checks["mr"].worker.token {
			t.Errorf("the tester and the reviewer of M, of distinct agent keys, ran on one claim %s", checks["mt"].worker.token)
		}
		verify("mt", "m", claim.RoleTester, "m-tester", model, checks["mt"])
		verify("mr", "m", claim.RoleReviewer, "m-reviewer", model, checks["mr"])
	})
	t.Run("a tester and a reviewer share one agent key", func(t *testing.T) {
		roles := map[string]claim.Role{"kt": claim.RoleTester, "kr": claim.RoleReviewer}
		verify(first, "k", roles[first], "checker", model, checks[first])
		later := s.takeWithin(20*time.Second, "the second check of K on the shared key", 1, second)[second]
		if later.worker.token != checks[first].worker.token {
			t.Errorf("the checks of K on the shared key checker ran on %s and %s, want one claim", checks[first].worker.token, later.worker.token)
		}
		verify(second, "k", roles[second], "checker", model, later)
	})
	t.Run("no task gains a merger", func(t *testing.T) {
		if testwait.Holds(2*time.Second, testwait.Poll, func() bool { return taskRoleRuntimeStarts(r, claim.RoleMerger) != 0 }) {
			t.Errorf("the runtime started %d merger processes, want none", taskRoleRuntimeStarts(r, claim.RoleMerger))
		}
		for _, slot := range readTypedPlan(t, client, r.key).Tasks {
			if slot.Role == "merger" {
				t.Errorf("Dispatch holds the unplanned merger %+v", slot)
			}
		}
	})
}
