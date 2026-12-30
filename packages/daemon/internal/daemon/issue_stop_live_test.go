package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func processEnds(rt *fake.Runtime, token claim.Token) (stops, releases int) {
	for _, call := range rt.Calls() {
		switch {
		case call.Method == "Stop" && call.Locator.Claim == token:
			stops++
		case call.Method == "Release" && call.Released.Claim == token:
			releases++
		}
	}
	return stops, releases
}

func (r *ownerStepsRig) diag(label, issue string, met bool, tokens ...claim.Token) {
	r.t.Helper()
	var workflow json.RawMessage
	werr := r.personRead("/api/v2/issues/"+issue+"/workflow", &workflow)
	var calls []string
	for i, call := range r.rt.Calls() {
		mine := call.Spec.Issue == issue || call.Issue == issue
		for _, token := range tokens {
			mine = mine || call.Spec.Claim == token || call.Locator.Claim == token || call.Released.Claim == token || call.Token == token
		}
		if mine {
			calls = append(calls, fmt.Sprintf("%d:%s spec=%s/%s locator=%s released=%s token=%s", i, call.Method, call.Spec.Claim, call.Spec.Role,
				call.Locator.Claim, call.Released.Claim, call.Token))
		}
	}
	state := r.d.state()
	issueView, _ := json.Marshal(state.Issues[issue])
	admission, _ := json.Marshal(state.Admission)
	rows := func(query string) string {
		got, err := r.st.Pool().Query(context.Background(), query, issue)
		if err != nil {
			return "error: " + err.Error()
		}
		defer got.Close()
		var out []string
		for got.Next() {
			var row json.RawMessage
			if err := got.Scan(&row); err != nil {
				return "error: " + err.Error()
			}
			out = append(out, string(row))
		}
		if err := got.Err(); err != nil {
			return "error: " + err.Error()
		}
		return strings.Join(out, "\n")
	}
	var lines []string
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if strings.Contains(line, issue) {
			lines = append(lines, line)
		}
	}
	if len(lines) > 60 {
		lines = lines[len(lines)-60:]
	}
	r.t.Logf("DIAG %s met=%v\nWORKFLOW %s (err %v)\nCALLS %s\nISSUE %s\nADMISSION %s\nCLAIMS %s\nTASK LAUNCHES %s\nSLOTS %s\nLOG\n%s\nDIAG END %s",
		label, met, workflow, werr, strings.Join(calls, " | "), issueView, admission,
		rows(`select to_jsonb(c) - 'boot_token_hash' - 'capability_hash' from claims c where c.issue = $1 order by c.token`),
		rows(`select to_jsonb(l) from task_agent_launches l where l.issue = $1`),
		rows(`select to_jsonb(s) from slots s where s.issue = $1`),
		strings.Join(lines, "\n"), label)
}

func implementerLaunches(rt *fake.Runtime, issue string) int {
	launches := 0
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer {
			launches++
		}
	}
	return launches
}

func (r *ownerStepsRig) childAtWork(parent, title string) (string, *stepClaimant) {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": title, "parent": parent, "labels": []string{"legion"}}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "todo"}, http.StatusOK, nil)
	return child.Key, r.workerOf(child.Key, claim.RoleArchitect)
}

func TestAStoppedTreeStaysStoppedAcrossARestartAndItsRootsResumeUntilEachIssuesOwnTodo(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{})
	root := r.key
	plan := r.document("plan.md", ":::plan_task{#a role=\"implementer\" agent=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n")
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's task-form plan = %d %s, want 200", root, status, body)
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[root]+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": root, "artifactId": r.specs[root], "version": 1}, false); status != http.StatusOK {
		t.Fatalf("register_gate of %s = %d %s, want 200", root, status, body)
	}
	implementerToken, err := claim.NewToken(r.project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	implementer := r.launched(implementerToken, root, claim.RoleImplementer, false)
	implementer.take()
	child, childArchitect := r.childAtWork(root, "A child at work under the root")
	grandchild, grandchildArchitect := r.childAtWork(child, "A grandchild at work under the child")
	agents := []*stepClaimant{implementer, childArchitect, grandchildArchitect}

	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog"}, http.StatusOK, nil)

	for _, agent := range agents {
		testwait.Eventually(t, "the release of "+string(agent.token), func() bool {
			_, releases := processEnds(r.rt, agent.token)
			return releases > 0
		})
	}
	stopped := testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		return r.d.state().Issues[child].Phase == phase.Done && r.d.state().Issues[grandchild].Phase == phase.Done
	})
	if !stopped {
		r.diag("S child stop", child, false, childArchitect.token)
		t.Fatalf("DIAG: %s or %s did not reach done within 30s of the root's backlog", child, grandchild)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: implementer.session, Secret: implementer.secret, Tree: implementer.tree, Issue: implementer.issue}, false); status != http.StatusForbidden {
		t.Fatalf("the stopped implementer's late report asked for a grant and got %d %s, want 403: an ended launch reports nothing", status, body)
	}

	r.diag("0 before the restart", root, true, implementer.token)
	r.d.stop()
	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "todo"}, http.StatusOK, nil)
	r.reboot()
	readmitted := testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
		got, ok := r.d.state().Issues[root]
		return ok && got.Phase != phase.Done
	})
	architectToken := r.tokenOf(root, claim.RoleArchitect)
	r.diag("A re-admission", root, readmitted, implementer.token, architectToken)
	if !readmitted {
		t.Fatalf("DIAG: %s was not re-admitted within 20s of the restart", root)
	}
	architectStarted := testwait.Holds(15*time.Second, 100*time.Millisecond, func() bool { return len(launchesOf(r.rt, architectToken)) > 0 })
	r.diag("B architect launch", root, architectStarted, implementer.token, architectToken)
	if !architectStarted {
		t.Fatalf("DIAG: %s's architect was not launched within 15s of its re-admission", root)
	}
	for _, key := range []string{child, grandchild} {
		if got := r.d.state().Issues[key]; got.Phase != phase.Done {
			t.Fatalf("%s after the restart and its root's resume stands in %s, want it still stopped", key, got.Phase)
		}
	}
	architect := r.worker(claim.RoleArchitect)
	architect.attach(lastLaunch(t, r.rt, architect.token))
	status, answer := r.d.request(http.MethodPost, "/legion/v1/roots/close",
		map[string]any{"grantId": architect.grant(), "issue": root, "reason": "the change is moot"}, false)
	// close_root queues a verified close request and judges no child itself (contract
	// 20261225061236). Dispatch is the one judge of the close: it refuses CLOSE_CHILD_OPEN naming the
	// stopped child, the root stays open, and the outbox tells the root's architect (close-refused).
	if status != http.StatusOK {
		t.Fatalf("close_root of %s while its stopped child %s is open = %d %s, want 200: the verified close request is queued and Dispatch decides", root, child, status, answer)
	}
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "Dispatch's refusal of the verified close of "+root+", told to its architect", func() bool {
		for _, line := range loggedMessages(t, r.logs.String(), closeRefusedLine) {
			if line["issue"] == root {
				return strings.Contains(fmt.Sprint(line["error"]), "CLOSE_CHILD_OPEN")
			}
		}
		return false
	})
	var closeState struct {
		State   string `json:"state"`
		Request *struct {
			Outcome string  `json:"outcome"`
			Code    *string `json:"code"`
			Reason  string  `json:"reason"`
		} `json:"request"`
	}
	if err := r.personRead("/api/v2/issues/"+root+"/close", &closeState); err != nil {
		t.Fatalf("read Dispatch's close of %s: %v", root, err)
	}
	if closeState.State != "open" || closeState.Request == nil || closeState.Request.Outcome != "refused" || closeState.Request.Code == nil ||
		*closeState.Request.Code != "CLOSE_CHILD_OPEN" || !strings.Contains(closeState.Request.Reason, child) {
		t.Fatalf("Dispatch's close of %s while its stopped child %s is open = %+v, want it open and the request refused CLOSE_CHILD_OPEN naming %s", root, child, closeState, child)
	}
	if got := r.d.state().Issues[root]; got.Phase == phase.Done {
		t.Fatalf("%s after Dispatch refused its close stands at done, want it open: nothing closes before Dispatch does", root)
	}
	relaunched := testwait.Holds(25*time.Second, 100*time.Millisecond, func() bool { return implementerLaunches(r.rt, root) > 0 })
	r.diag("C implementer relaunch", root, relaunched, implementer.token, architectToken)
	if !relaunched {
		t.Fatalf("DIAG: %s's implementer task was not launched again after the close refusal", root)
	}
	if testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool {
		return len(launchesOf(r.rt, childArchitect.token)) > 0 || len(launchesOf(r.rt, grandchildArchitect.token)) > 0 ||
			r.d.state().Issues[child].Phase != phase.Done || r.d.state().Issues[grandchild].Phase != phase.Done
	}) {
		t.Fatalf("within 5 s of its root's tree running again a descendant ran: %s at %s with launches %+v, %s at %s with launches %+v; "+
			"want each stopped until its own todo", child, r.d.state().Issues[child].Phase, launchesOf(r.rt, childArchitect.token),
			grandchild, r.d.state().Issues[grandchild].Phase, launchesOf(r.rt, grandchildArchitect.token))
	}

	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, http.StatusOK, nil)
	testwait.Eventually(t, "the re-entry of "+child+" on its own todo", func() bool {
		got, ok := r.d.state().Issues[child]
		return ok && got.Phase != phase.Done
	})
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool { return len(launchesOf(r.rt, childArchitect.token)) > 0 }) {
		t.Fatalf("%s's own todo launched no agent of it while its tree runs, want its architect launched to resume its work; %s stands at %s",
			child, child, r.d.state().Issues[child].Phase)
	}
	resumed := launchesOf(r.rt, childArchitect.token)[0]
	if resumed.Method != "Resume" || resumed.Spec.ResumeSessionFile != sessionFile(childArchitect.session) {
		t.Fatalf("%s's architect was launched by %s with session file %q, want its session %q resumed: the stop kept its work",
			child, resumed.Method, resumed.Spec.ResumeSessionFile, sessionFile(childArchitect.session))
	}
	if got := r.d.state().Issues[grandchild]; got.Phase != phase.Done || len(launchesOf(r.rt, grandchildArchitect.token)) != 0 {
		t.Fatalf("%s after its parent's own todo stands in %s with launches %+v, want it still stopped until its own todo", grandchild, got.Phase,
			launchesOf(r.rt, grandchildArchitect.token))
	}
}
