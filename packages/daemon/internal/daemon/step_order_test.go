package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestRepeatedRoleRunsEachPosition(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		word := "implementer"
		if keyed {
			word += ":k"
		}
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			r.givePlan(word, word, "tester", "reviewer", "acceptance:owner")
			r.openGate(phase.Implementing)
			first, step := expectOrderedStep(r, "a", 1, phase.Implementing)
			firstRequest := r.implement(first, step)
			second, step := expectOrderedStep(r, "a", 2, phase.Implementing)
			if (first.token == second.token) != keyed || (first.session == second.session) != keyed {
				t.Fatalf("first implementation ran on %s in %s; second on %s in %s; want same worker and session = %t",
					first.token, first.session, second.token, second.session, keyed)
			}
			if !keyed {
				want, err := claim.AgentToken(r.project, r.key, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
				if err != nil {
					t.Fatal(err)
				}
				if second.token != want {
					t.Fatalf("second unkeyed implementation ran on %s, want %s", second.token, want)
				}
				late := api.HandoffCompleteRequest{Summary: "implemented task a", Commit: r.lasts["a"], Report: r.report(first.session, "implement")}
				if status, body := r.complete(first, late); status != http.StatusConflict {
					t.Fatalf("late completion of step 1 while step 2 runs = %d %s, want 409", status, body)
				}
				assertOrderedPlace(r, "a", 2)
			}
			if keyed {
				status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", firstRequest, false)
				assertOrderedPlace(r, "a", 2)
				var open bool
				if err := r.st.Pool().QueryRow(t.Context(), `select exists (
					select 1 from step_starts
					where issue = $1 and generation = 1 and task = 'a' and kind = 'step'
						and place = 2 and starts = 1 and run = 'open'
				)`, r.key).Scan(&open); err != nil || !open {
					t.Fatalf("replaying the first turn returned %d %s; step 2 must still have its first run open (error: %v)", status, body, err)
				}
				var refusal api.Failure
				if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "HANDOFF_GRANT_SUPERSEDED" ||
					!strings.HasSuffix(refusal.Error, ": "+api.GrantSupersededInstruction) {
					t.Fatalf("replaying the first turn returned %d %s, want 409 HANDOFF_GRANT_SUPERSEDED ending with %q", status, body, api.GrantSupersededInstruction)
				}
			}
			r.lasts["a"] = r.repo.Commit(t, step.branch, map[string]string{"second.txt": "the second implementation\n"}, "Implement the second step")
			finishOrderedImplementation(r, second, r.lasts["a"])
			tester, step := expectOrderedStep(r, "a", 3, phase.Testing)
			r.test(tester, step)
			reviewer, step := expectOrderedStep(r, "a", 4, phase.Reviewing)
			r.requestChanges(reviewer, step)
			returned, step := expectOrderedStep(r, "a", 2, phase.Implementing)
			if returned.token != second.token || returned.session != second.session {
				t.Fatalf("review returned to %s in %s, want %s in %s", returned.token, returned.session, second.token, second.session)
			}
			finishOrderedImplementation(r, returned, r.lasts[step.task])
			tester, step = expectOrderedStep(r, "a", 3, phase.Testing)
			r.test(tester, step)
			reviewer, step = expectOrderedStep(r, "a", 4, phase.Reviewing)
			r.review(reviewer, step)
			r.waitPhase(phase.Accepting)
			r.signOff(r.key)
			finishOrderedRetro(r, second)
			r.waitSteps("both implementation runs and the review's return", func(read stepRecordsRead) error {
				one, two, again := read.find("step", 1, 1), read.find("step", 2, 1), read.find("step", 2, 2)
				if one.EndedAt == nil || two.EndedAt == nil || again.EndedAt == nil || one.ID == two.ID || two.ID == again.ID {
					return fmt.Errorf("want distinct ended runs at 1/1, 2/1 and 2/2, got %+v, %+v and %+v", one, two, again)
				}
				if one.Agent != string(first.token) || one.Session != first.session || two.Agent != string(second.token) || two.Session != second.session || again.Agent != two.Agent || again.Session != two.Session {
					return fmt.Errorf("recorded run workers differ from the agents that did the work: %+v, %+v and %+v", one, two, again)
				}
				if failed := read.find("step", 4, 1); failed.ReturnedTo == nil || *failed.ReturnedTo != 2 {
					return fmt.Errorf("the first review record did not return to step 2: %+v", failed)
				}
				return nil
			})
			checkOrderedRetro(r, second, "implementer")
		})
	}
}

func TestRepeatedDefaultRoleBootsAndRunsTwoFreshAgents(t *testing.T) {
	t.Parallel()
	settings := strings.Replace(stateGoldenSettingsFile, "  LEGION: {}",
		"  LEGION: {default_steps: [implementer, tester, reviewer, tester, acceptance:owner]}", 1)
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load default steps with a tester at places 2 and 4: %v", err)
	}
	r := newTasksRigWith(t, false, cfg.Projects["LEGION"])
	r.openGate(phase.Implementing)
	implementer, step := expectOrderedStep(r, "default", 1, phase.Implementing)
	r.implement(implementer, step)
	first, step := expectOrderedStep(r, "default", 2, phase.Testing)
	r.test(first, step)
	reviewer, step := expectOrderedStep(r, "default", 3, phase.Reviewing)
	r.review(reviewer, step)
	second, step := expectOrderedStep(r, "default", 4, phase.Testing)
	if first.token == second.token || first.session == second.session {
		t.Fatalf("tester at place 2 was %s in %s; tester at place 4 was %s in %s; want separate agents and sessions",
			first.token, first.session, second.token, second.session)
	}
	r.test(second, step)
	r.waitPhase(phase.Accepting)
	assertOrderedPlace(r, "default", 5)
}

func TestAReaderBeforeTheLastImplementationIsRefused(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	document := r.document("plan.md", planOf("implementer", "tester", "implementer", "acceptance:owner"))
	if status, body := r.registerPlan(document, 1); status != http.StatusConflict || !strings.Contains(body, "last implementation step") {
		t.Fatalf("register_plan with a tester between implementations = %d %s, want a refusal naming the last implementation step", status, body)
	}
}

// The early tester can run, but only the readers after the last implementation attest its head.
func TestReadersAfterTheLastImplementationAttestItsHead(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	registerOrderedPlan(r, planOf("implementer", "tester", "implementer", "tester", "reviewer", "acceptance:owner"))
	r.openGate(phase.Implementing)
	first, step := expectOrderedStep(r, "a", 1, phase.Implementing)
	earlier := r.implement(first, step).Commit
	earlyTester, step := expectOrderedStep(r, "a", 2, phase.Testing)
	r.test(earlyTester, step)
	second, step := expectOrderedStep(r, "a", 3, phase.Implementing)
	const changedFile, change = "second.txt", "the second implementation\n"
	final := r.repo.Commit(t, step.branch, map[string]string{changedFile: change}, "Implement the second step")
	if final == earlier || !r.ancestor(earlier, final) {
		t.Fatalf("second implementation must advance the first head %s, got %s", earlier, final)
	}
	r.lasts["a"] = final
	finishOrderedImplementation(r, second, final)

	tester, step := expectOrderedStep(r, "a", 4, phase.Testing)
	r.test(tester, step)
	if got := r.tested[changedFile]; got != change {
		t.Fatalf("the tester read %q in %s, want the final implementation's %q", got, changedFile, change)
	}
	reviewer, step := expectOrderedStep(r, "a", 5, phase.Reviewing)
	r.review(reviewer, step)
	r.waitPhase(phase.Accepting)
	assertOrderedPlace(r, "a", 6)

	var earlyEvidence int
	if err := r.st.Pool().QueryRow(t.Context(), `
		select count(*) from task_attestations
		where issue = $1 and generation = 1 and attester = 'a' and position = 2`, r.key).Scan(&earlyEvidence); err != nil || earlyEvidence != 0 {
		t.Fatalf("early tester recorded %d attestations (error: %v), want none", earlyEvidence, err)
	}
	for _, position := range []int{4, 5} {
		var head, verdict string
		err := r.st.Pool().QueryRow(t.Context(), `
			select read_head, verdict from task_attestations
			where issue = $1 and generation = 1 and task = 'a' and attester = 'a' and position = $2`,
			r.key, position).Scan(&head, &verdict)
		if err != nil || head != final || verdict != "pass" {
			t.Fatalf("attestation of task a by step %d = %q at %s (error: %v), want pass at the final head %s, not %s",
				position, verdict, head, err, final, earlier)
		}
	}
}

func expectOrderedStep(r *tasksRig, task string, place int, p phase.Phase) (*stepClaimant, taskStep) {
	r.t.Helper()
	c, step := r.nextStep(fmt.Sprintf("task %s step %d (%s)", task, place, p))
	if step.task != task || step.place != place || step.phase != string(p) {
		r.t.Fatalf("next work was task %s step %d (%s) on %s, want task %s step %d (%s)", step.task, step.place, step.phase, c.token, task, place, p)
	}
	return c, step
}

func assertOrderedPlace(r *tasksRig, task string, want int) {
	r.t.Helper()
	var kind string
	var place int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select running_kind, position from plan_tasks where issue = $1 and generation = 1 and task = $2`, r.key, task).Scan(&kind, &place); err != nil {
		r.t.Fatalf("read where task %s stands: %v", task, err)
	}
	if kind != "step" || place != want {
		r.t.Fatalf("task %s is at %s %d; want step %d", task, kind, place, want)
	}
}

func finishOrderedImplementation(r *tasksRig, worker *stepClaimant, head string) {
	r.t.Helper()
	req := api.HandoffCompleteRequest{Summary: "implemented", Commit: head}
	if worker.role == claim.RoleImplementer {
		req.Report = r.report(worker.session, "implement")
	} else {
		req.Verdict = "pass"
	}
	if status, body := r.complete(worker, req); status != http.StatusOK {
		r.t.Fatalf("the completion by %s = %d %s, want 200", worker.token, status, body)
	}
	worker.endTurn()
}

func finishOrderedRetro(r *tasksRig, want *stepClaimant) {
	r.t.Helper()
	for {
		c, prompt := r.nextPrompt("the retro")
		if step, ok := taskStepOf(prompt); ok && step.phase == string(phase.Retro) {
			if c.token != want.token || c.session != want.session {
				r.t.Fatalf("retro goes to %s in %s, want %s in %s", c.token, c.session, want.token, want.session)
			}
			r.take(c, prompt, step)
			r.retroOf(c, step)
			return
		}
		r.passOver(c, prompt)
	}
}

func checkOrderedRetro(r *tasksRig, worker *stepClaimant, role string) {
	r.t.Helper()
	var got stepRecordRead
	r.waitSteps("the completed and rated retro record", func(read stepRecordsRead) error {
		got = read.find("retro", 0, 1)
		if got.EndedAt == nil || got.Rating == nil {
			return fmt.Errorf("retro not yet recorded with its end and rating: %+v", got)
		}
		return nil
	})
	if got.Role != role || got.Agent != string(worker.token) || got.Session != worker.session || *got.Rating != 4 {
		r.t.Fatalf("retro record has role %s, worker %s in %s and rating %d; want %s, %s in %s and 4",
			got.Role, got.Agent, got.Session, *got.Rating, role, worker.token, worker.session)
	}
}
