//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func twoReleasesA(r *twoReleasesRun) {
	t := r.t
	a := newTwoReleasesDaemonA(r)
	a.file(ownerStepsTitle(t, 0))
	a.start()
	architectToken, err := claim.NewToken(a.proof.project, a.key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	architect := a.pane("the architect of "+a.key+" to register with daemon A", func(p twoReleasesPane) bool { return p.token == architectToken })
	a.note("daemon A launched %s's architect %s: session %s in %s", a.key, architect.token, architect.session, architect.dir)

	a.proof.check("earlier-state", func() {
		state := a.earlier(architect, claim.RoleArchitect, "state", map[string]any{"issue": a.key, "project": a.cfg.Project})
		if state.OK {
			if err := olderStateNames(state.Answer, a.key, architect.session); err != nil {
				t.Fatalf("the earlier client's state read of %s from daemon A: %v", a.key, err)
			}
		}
		r.record(twoReleasesOp{ID: "legion-state", Daemon: "A", Outcome: earlierOutcome(state), Detail: state.String()})
	})
	var plan string
	a.proof.check("earlier-plan-publication", func() {
		out, err := a.earlierCLI(architect, "artifact", "--issue", a.key, "--name", "plan.md", "--content", twoReleasesAPlan)
		if err != nil {
			t.Fatalf("publish plan.md on %s through the earlier CLI: %v; stdout %q", a.key, err, out)
		}
		slug := twoReleasesSlug.FindStringSubmatch(out)
		if slug == nil {
			t.Fatalf("the earlier CLI's upload of plan.md on %s names no artifact slug: %q", a.key, out)
		}
		var artifact struct {
			ID string `json:"id"`
		}
		dispatchCallAs(t, a.board.base, http.MethodGet, "/api/v1/issues/"+a.key+"/artifacts/"+slug[1], nil, &artifact, asPerson)
		if artifact.ID == "" {
			t.Fatalf("Dispatch names no artifact id for %s's %s, which the earlier CLI uploaded: %q", a.key, slug[1], out)
		}
		plan = artifact.ID
		r.record(twoReleasesOp{ID: "dispatch-artifact", Daemon: "A", Outcome: "ok", Detail: "artifact " + plan})
	})
	a.proof.check("earlier-plan-selection", func() {
		outcome := a.earlier(architect, claim.RoleArchitect, "register_plan", map[string]any{"issue": a.key, "artifactId": plan, "version": 1})
		r.record(twoReleasesOp{ID: "legion-plans-register", Daemon: "A", Outcome: earlierOutcome(outcome), Detail: outcome.String()})
		if err := earlierPlanTaken(outcome, 1, "a", "b"); err != nil {
			t.Fatal(err)
		}
		view := readTypedPlan(t, a.reads, a.key)
		if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != plan || view.Plan.Version == nil || *view.Plan.Version != 1 {
			t.Fatalf("Dispatch selects %+v for %s after the earlier client's register_plan to daemon A, want version 1 of %s", view.Plan, a.key, plan)
		}
		dispatchCallAs(t, a.board.base, http.MethodPost, "/api/v1/artifacts/"+a.spec+"/reviews", map[string]string{"state": "approved"}, nil, asPerson)
	})
	var implementer twoReleasesPane
	var launch twoReleasesLaunch
	a.proof.check("earlier-plan-launch", func() {
		implementer, launch = a.taskLaunch("a", claim.RoleImplementer)
		r.observed(launch)
	})
	a.proof.check("earlier-handoff-complete", func() {
		body := ownerStepsReport(a.key, a.head, "finished through the earlier client")
		done := a.earlier(implementer, claim.RoleImplementer, "handoff_complete", map[string]any{"summary": "implemented", "report": body})
		outcome := earlierOutcome(done)
		if !done.OK && done.Status == 0 && strings.Contains(done.Message, "names no completionPhase for this claim") {
			outcome = twoReleasesOwnLaunchRefusal
		}
		r.record(twoReleasesOp{ID: "legion-handoff-complete-own-launch", Daemon: "A", Outcome: outcome, Launch: &launch, Detail: done.String()})
		if got := typedPlanSlot(t, readTypedPlan(t, a.reads, a.key), "a"); got.Attempt != launch.Attempt {
			t.Fatalf("the earlier tool's refused completion moved task a of %s off attempt %s: %+v", a.key, launch.Attempt, got)
		}
	})
	a.proof.check("earlier-signoff", func() {
		before := a.currentAttempt("b", "acceptance")
		signed := a.earlier(architect, claim.RoleArchitect, "tool", map[string]any{"host": "omp",
			"input": map[string]any{"op": "sign_off", "issue": a.key, "task": "b"}})
		r.record(twoReleasesOp{ID: "legion-signoff-task-plan", Daemon: "A", Outcome: earlierOutcome(signed), Detail: signed.String()})
		after, ok := taskAttemptOf(readTypedPlan(t, a.reads, a.key), before.ID)
		if !ok || !after.Current || after.Report != nil || after.Decision != before.Decision || after.Delivered != before.Delivered ||
			len(after.Launches) != len(before.Launches) {
			t.Fatalf("the earlier client's sign_off of task b of %s changed its attempt: before %+v, after %+v", a.key, before, after)
		}
	})
	a.proof.check("earlier-claims-register", func() {
		registered := a.earlier(architect, claim.RoleArchitect, "register", map[string]any{"bootToken": architect.bootToken, "sessionId": architect.session,
			"ompSessionFile": architect.sessionFile, "agentId": architect.session, "pluginContract": twoReleasesContract})
		outcome := earlierOutcome(registered)
		if !registered.OK && registered.Status == http.StatusConflict && strings.Contains(registered.Message, "relaunching this process onto the current plugin") {
			outcome = twoReleasesRelaunchRefusal
		}
		r.record(twoReleasesOp{ID: "legion-claims-register-relaunch", Daemon: "A", Outcome: outcome, Detail: registered.String()})
	})
}

const twoReleasesRelaunchRefusal = "409 the daemon relaunches the process onto its current plugin"

func (a *twoReleasesDaemonA) taskLaunch(id string, role claim.Role) (twoReleasesPane, twoReleasesLaunch) {
	t := a.t
	t.Helper()
	var pane twoReleasesPane
	var found twoReleasesLaunch
	var last string
	a.await("daemon A's launch of task "+id+" of "+a.key+" bound in Dispatch", &last, func() bool {
		view := readTypedPlan(t, a.reads, a.key)
		slot := typedPlanSlot(t, view, id)
		if slot.Attempt == "" {
			last = fmt.Sprintf("slot %+v", slot)
			return false
		}
		attempt, ok := taskAttemptOf(view, slot.Attempt)
		if !ok || !attempt.Current || attempt.Definition.Role != string(role) {
			last = fmt.Sprintf("attempt %+v of slot %+v", attempt, slot)
			return false
		}
		panes := a.panes()
		for _, bound := range attempt.Launches {
			if bound.Retired || bound.ReportWriteRoute != report.DurableWriteRoute {
				continue
			}
			for _, candidate := range panes {
				if candidate.session == bound.Session {
					want, err := claim.AgentToken(a.proof.project, a.key, claim.Agent(bound.Agent))
					if err != nil || candidate.token != want {
						t.Fatalf("the session %s of task %s's launch %d registered claim %s, want %s, the claim of its agent %s of %s (%v)",
							bound.Session, id, bound.Number, candidate.token, want, bound.Agent, a.key, err)
					}
					pane = candidate
					found = twoReleasesLaunch{Daemon: "A", Issue: a.key, Task: id, Attempt: attempt.ID, Launch: int(bound.Number),
						Session: bound.Session, Confirmed: true}
					return true
				}
			}
		}
		last = fmt.Sprintf("attempt %s launches %+v, %d registered panes", attempt.ID, attempt.Launches, len(panes))
		return false
	})
	a.note("daemon A launched task %s of %s: attempt %s launch %d to session %s (claim %s) in %s, bound for durable reports in Dispatch",
		id, a.key, found.Attempt, found.Launch, found.Session, pane.token, pane.dir)
	return pane, found
}

const twoReleasesAPlan = `:::plan_task{#a role="implementer" merges="false"}
Make the change the issue asks for.
:::

:::plan_task{#b role="acceptance" agent="owner" merges="false"}
Accept the change the issue asks for.
:::
`

func (a *twoReleasesDaemonA) currentAttempt(id, role string) dispatch.WorkflowAttempt {
	t := a.t
	t.Helper()
	var found dispatch.WorkflowAttempt
	var last string
	a.await("task "+id+" of "+a.key+" to stand at a current "+role+" attempt in Dispatch", &last, func() bool {
		view := readTypedPlan(t, a.reads, a.key)
		slot := typedPlanSlot(t, view, id)
		attempt, ok := taskAttemptOf(view, slot.Attempt)
		last = fmt.Sprintf("slot %+v, attempt %+v", slot, attempt)
		if !ok || !attempt.Current || attempt.Definition.Role != role {
			return false
		}
		found = attempt
		return true
	})
	a.note("Dispatch holds task %s of %s at attempt %s (%s)", id, a.key, found.ID, last)
	return found
}
