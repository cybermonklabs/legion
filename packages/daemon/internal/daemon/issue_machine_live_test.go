package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type issueMachineClose struct {
	State       string  `json:"state"`
	Disposition *string `json:"disposition"`
	Blockers    []struct {
		Rule string   `json:"rule"`
		Keys []string `json:"keys"`
	} `json:"blockers"`
	Request *struct {
		RequestID string  `json:"request_id"`
		Outcome   string  `json:"outcome"`
		Code      *string `json:"code"`
		Reason    string  `json:"reason"`
	} `json:"request"`
}

func (c issueMachineClose) requestID() string {
	if c.Request == nil {
		return ""
	}
	return c.Request.RequestID
}

func (c issueMachineClose) refusedFor(rule string) bool {
	return c.State == "open" && c.Request != nil && c.Request.Outcome == "refused" && c.Request.Code != nil && *c.Request.Code == rule
}

func (c issueMachineClose) blocker(rule string) []string {
	for _, b := range c.Blockers {
		if b.Rule == rule {
			return b.Keys
		}
	}
	return nil
}

func (c issueMachineClose) String() string {
	js, _ := json.Marshal(c)
	return string(js)
}

// TestOneLiveTreeKeepsEachIssueStatusWriteWithItsAuthorizedWriter walks one scratch Dispatch and the daemon
// with its fake runtime through display moves, verified closes, writer authority, the parent-status repair, a
// managing park, a reasoned cancellation and parked roots, all on the same project and sessions.
func TestOneLiveTreeKeepsEachIssueStatusWriteWithItsAuthorizedWriter(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	github := newDoneByChecksGitHub(t)
	proof := newLiveProofOn(t, natsURL)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: createsStaged, github: github.url})
	r := seededOwnerStepsRig(t, proof, board, 6, config.Project{}, &stepRecordsGitHub{t: t, url: github.url})
	r.boot()
	r.registerArchitects()
	tree, other, v1, v2, v3, doc := r.issues[0].key, r.issues[1].key, r.issues[2].key, r.issues[3].key, r.issues[4].key, r.issues[5].key
	p := &provenSessionsRun{stepRecordsRig: r.stepRecordsRig}
	architect := func(key string) *stepClaimant { return r.workerOf(key, claim.RoleArchitect) }
	treeArchitect, otherArchitect := architect(tree), architect(other)
	read := func(t *testing.T, key string) scratchIssue {
		t.Helper()
		var issue scratchIssue
		if err := r.personRead("/api/v1/issues/"+key, &issue); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		return issue
	}
	closeOf := func(t *testing.T, key string) issueMachineClose {
		t.Helper()
		var state issueMachineClose
		if err := r.personRead("/api/v2/issues/"+key+"/close", &state); err != nil {
			t.Fatalf("read the close of %s: %v", key, err)
		}
		return state
	}
	create := func(project, title, parent string, fields map[string]any) string {
		body := map[string]any{"project": project, "title": title}
		if parent != "" {
			body["parent"] = parent
		}
		var created createdIssue
		r.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
		if len(fields) > 0 {
			r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, fields, http.StatusOK, nil)
		}
		return created.Key
	}
	write := func(t *testing.T, session, key string, body map[string]any) (code int, answer []byte, before, after string) {
		t.Helper()
		before = read(t, key).Status
		if session == "" {
			code, answer = r.dispatchRequest(http.MethodPatch, "/api/v2/issues/"+key, body, "X-Dispatch-User", "step-records")
		} else {
			code, answer = p.provenAs(session, http.MethodPatch, "/api/v2/issues/"+key, body)
		}
		return code, answer, before, read(t, key).Status
	}
	refused := func(t *testing.T, what, who, session, key string, body map[string]any) {
		t.Helper()
		code, answer, before, after := write(t, session, key, body)
		if code != http.StatusForbidden || refusalCode(answer) != "STATUS_WRITE_NOT_PERMITTED" || after != before {
			t.Fatalf("%s of %s by %s answered %d %s and moved it %s -> %s; want 403 STATUS_WRITE_NOT_PERMITTED and no change",
				what, key, who, code, answerNote(answer), before, after)
		}
	}
	allowed := func(t *testing.T, what, who, session, key string, body map[string]any) {
		t.Helper()
		code, answer, before, after := write(t, session, key, body)
		if want := body["status"]; code != http.StatusOK || after != want {
			t.Fatalf("%s of %s by %s answered %d %s and moved it %s -> %s; want 200 and %s", what, key, who, code, answerNote(answer), before, after, want)
		}
	}
	launches := func(key string) int { return len(launchesOf(r.rt, r.tokenOf(key, claim.RoleArchitect))) }
	stale := func(t *testing.T, what string, c *stepClaimant) {
		t.Helper()
		status, body := r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: c.session, Secret: c.secret, Tree: c.tree, Issue: c.issue}, false)
		if status != http.StatusForbidden {
			t.Fatalf("%s: the grant request of %s's ended launch answered %d %s; want 403", what, c.token, status, body)
		}
	}
	turnsOf := func(token claim.Token, from int) int {
		var turns int
		for line := range strings.Lines(r.logs.String()[from:]) {
			var entry struct{ Msg, Claim string }
			if strings.Contains(line, turnStartedLine()) && json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == turnStartedLine() && entry.Claim == string(token) {
				turns++
			}
		}
		return turns
	}
	staysStopped := func(t *testing.T, what string, keys []string, bound time.Duration) {
		t.Helper()
		was, launched := map[string]api.Issue{}, map[string]int{}
		for _, key := range keys {
			was[key], launched[key] = r.d.state().Issues[key], launches(key)
		}
		var key string
		if testwait.Holds(bound, 100*time.Millisecond, func() bool {
			for _, key = range keys {
				got := r.d.state().Issues[key]
				if got.Phase != phase.Done || got.Slot != nil || got.Generation != was[key].Generation || launches(key) != launched[key] {
					return true
				}
			}
			return false
		}) {
			got := r.d.state().Issues[key]
			t.Fatalf("%s resumed the parked root %s: phase %s, slot %+v, generation %d -> %d, launches %d -> %d; want it stopped",
				what, key, got.Phase, got.Slot, was[key].Generation, got.Generation, launched[key], launches(key))
		}
	}

	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	var capability api.ControllerSecretResponse
	if status != http.StatusOK || json.Unmarshal(body, &capability) != nil {
		t.Fatalf("controller secret = %d %s", status, body)
	}
	controller := "ses_controller_" + randomSuffix(t)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: controller, OmpSessionFile: sessionFile(controller),
		AgentID: controller, PluginContract: api.DaemonAPIVersion(),
	}, false); status != http.StatusOK {
		t.Fatalf("register the controller = %d %s", status, body)
	}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	cfg := config.Config{Project: r.cfg.Project, DispatchURL: r.dispatch.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "")
	if _, err := client.PutProjectController(t.Context(), r.cfg.Project, dispatch.ProjectControllerPublication{StatusSession: &controller, Revision: 1}); err != nil {
		t.Fatalf("publish the project's controller: %v", err)
	}
	if status, body := r.dispatchRequest(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/proven-sessions", nil, "X-Dispatch-User", "step-records"); status/100 != 2 {
		t.Fatalf("turn on proven sessions for %s = %d %s", r.cfg.Project, status, body)
	}

	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(tree)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s = %d %s", tree, status, body)
	}
	r.openTaskGate()
	worker := r.launched(r.taskLaunchOf(tree, claim.RoleImplementer, 0), tree, claim.RoleImplementer, false)
	child, childArchitect := r.childAtWork(tree, "A child at work under the root")
	managed, _ := r.childAtWork(tree, "A second child the writers try")
	unfinished := create(r.cfg.Project, "An unfinished child", other, map[string]any{"status": "testing"})
	complete := create(r.cfg.Project, "A complete child", other, map[string]any{"status": "in_progress"})
	r.person(http.MethodPatch, "/api/v1/issues/"+complete, map[string]any{"status": "done"}, http.StatusOK, nil)
	for _, key := range []string{v1, v2, v3, doc} {
		plan := r.documentOf(key, "plan.md", ":::plan_task{#write role=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n")
		if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: architect(key).grant(), Issue: key, ArtifactID: plan, Version: 1}, false); status != http.StatusOK {
			t.Fatalf("register the plan of %s = %d %s", key, status, body)
		}
	}
	testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the daemon's start of "+managed, func() bool {
		return read(t, managed).Status == "in_progress"
	})

	if !t.Run("display moves", func(t *testing.T) {
		phases := [2]phase.Phase{r.d.state().Issues[tree].Phase, r.d.state().Issues[child].Phase}
		toTesting := map[string]any{"status": "testing"}
		refused(t, "a display move", "its worker", worker.session, tree, toTesting)
		refused(t, "a display move", "an unrelated architect", otherArchitect.session, tree, toTesting)
		refused(t, "a display move", "its managing parent", treeArchitect.session, child, toTesting)
		refused(t, "a display move", "an unrelated architect", otherArchitect.session, child, toTesting)
		allowed(t, "a display move", "its own architect", childArchitect.session, child, toTesting)
		allowed(t, "a display move", "its own architect", treeArchitect.session, tree, toTesting)
		if got := [2]phase.Phase{r.d.state().Issues[tree].Phase, r.d.state().Issues[child].Phase}; got != phases {
			t.Fatalf("the display moves changed the daemon's phases of %s and %s from %v to %v", tree, child, phases, got)
		}
	}) {
		return
	}

	if !t.Run("writers unlisted", func(t *testing.T) {
		refused(t, "a close", "the worker", worker.session, managed, map[string]any{"status": "done"})
		allowed(t, "a close", "the controller", controller, managed, map[string]any{"status": "done"})
		if got := closeOf(t, managed); got.State != "closed" || got.Disposition == nil || *got.Disposition != "ordinary" {
			t.Fatalf("the controller's close of %s reads %s; want closed as ordinary", managed, got)
		}
		refused(t, "a reopen in the unlisted project", "the worker", worker.session, managed, map[string]any{"status": "backlog"})
		allowed(t, "a reopen", "the controller", controller, managed, map[string]any{"status": "backlog"})
		allowed(t, "a close", "a person", "", managed, map[string]any{"status": "done"})
		allowed(t, "a reopen", "a person", "", managed, map[string]any{"status": "backlog"})
	}) {
		return
	}

	closeRoot := func(t *testing.T, key, reason string) string {
		t.Helper()
		before := closeOf(t, key).requestID()
		if status, body := r.d.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{"grantId": architect(key).grant(), "issue": key, "reason": reason}, false); status != http.StatusOK {
			t.Fatalf("close_root of %s = %d %s; want 200", key, status, body)
		}
		return before
	}
	answered := func(t *testing.T, key, before string) issueMachineClose {
		t.Helper()
		var state issueMachineClose
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "Dispatch's answer to the close of "+key, func() bool {
			state = closeOf(t, key)
			return state.State == "closed" || state.requestID() != before
		})
		return state
	}
	if !t.Run("verified close", func(t *testing.T) {
		allowed(t, "a display move", "its own architect", architect(v2).session, v2, map[string]any{"status": "testing"})
		allowed(t, "a display move", "its own architect", architect(v3).session, v3, map[string]any{"status": "needs_review"})
		allowed(t, "a display move", "its own architect", architect(doc).session, doc, map[string]any{"status": "testing"})
		roots := []string{v1, v2, v3, doc}
		stages := map[string]string{}
		requests := map[string]string{}
		for _, key := range roots {
			stages[key] = read(t, key).Status
			requests[key] = closeRoot(t, key, "The work is finished.")
		}
		for _, key := range roots {
			state := answered(t, key, requests[key])
			if now := read(t, key).Status; !state.refusedFor("CLOSE_DELIVERY_MISSING") || now != stages[key] {
				t.Fatalf("the close of %s with nothing delivered ended %s at status %s; want it refused CLOSE_DELIVERY_MISSING and left open at %s", key, state, now, stages[key])
			}
			requests[key] = state.requestID()
		}
		merges := make([]scratchProtectedMerge, 0, 3)
		for i, key := range []string{v1, v2, v3} {
			merges = append(merges, scratchProtectedMerge{issue: key, commit: github.commitOnMain(fmt.Sprintf("%040x", 0xabc000+i))})
		}
		recordScratchProtectedMergesIn(t, r.dispatch.database, liveRepo, 1, merges...)
		head := merges[len(merges)-1].commit
		for _, key := range roots {
			verification := r.documentOf(key, "verification.md", ":::check{#on-main when=\"default_branch\"}\nThe change stands on the default branch.\n:::\n")
			r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
			r.person(http.MethodPost, "/api/v1/issues/"+key+"/results", map[string]any{
				"check": "on-main", "verdict": "pass", "commit": head, "observed": "The change is on the default branch head.",
				"negative_control": "The same read before the change found none of it.",
			}, http.StatusCreated, nil)
			closeRoot(t, key, "The work is delivered.")
		}
		for _, key := range roots {
			state := answered(t, key, requests[key])
			if now := read(t, key).Status; state.State != "closed" || state.Disposition == nil || *state.Disposition != "verified" || now != "done" {
				t.Fatalf("the close of %s from %s with its delivery and a passing check ended %s at status %s; want Dispatch's verified close and done", key, stages[key], state, now)
			}
		}
		for _, key := range roots {
			testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the daemon's end of "+key+" and its slot's release", func() bool {
				got := r.d.state().Issues[key]
				return got.Phase == phase.Done && got.Slot == nil
			})
		}
	}) {
		return
	}

	control := "OC" + strings.ToUpper(randomSuffix(t)[:5])
	r.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": control, "name": "Unlisted control"}, http.StatusCreated, nil)
	controlRoot := create(control, "A closed root of the unlisted project", "", map[string]any{"status": "done"})
	create(control, "An open child of the closed unlisted root", controlRoot, nil)
	create(r.cfg.Project, "An open child of the closed listed root", v1, nil)
	repaired, launched, mark := architect(v1), launches(v1), r.logs.Len()
	r.dispatch.stop()
	r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
	r.dispatch.start()

	if !t.Run("repair", func(t *testing.T) {
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "Dispatch's repair of "+v1, func() bool { return read(t, v1).Status == "in_progress" })
		if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
			return r.d.state().Issues[v1].Slot != nil || launches(v1) != launched || turnsOf(repaired.token, mark) > 0
		}) {
			got := r.d.state().Issues[v1]
			t.Fatalf("the repair of %s gave it a slot or a turn: phase %s, slot %+v, launches %d -> %d, turns %d; want none", v1, got.Phase, got.Slot, launched, launches(v1), turnsOf(repaired.token, mark))
		}
		stale(t, "after the repair", repaired)
		if got := read(t, controlRoot).Status; got != "done" {
			t.Fatalf("the unlisted control root %s stands %s after the listed restart; want done", controlRoot, got)
		}
	}) {
		return
	}

	if !t.Run("writers listed", func(t *testing.T) {
		allowed(t, "a close", "a person", "", managed, map[string]any{"status": "done"})
		refused(t, "a reopen in the listed project", "the worker", worker.session, managed, map[string]any{"status": "backlog"})
		allowed(t, "a reopen", "the controller", controller, managed, map[string]any{"status": "backlog"})
		refused(t, "a close in the listed project", "the worker", worker.session, managed, map[string]any{"status": "done"})
		allowed(t, "a close", "the controller", controller, managed, map[string]any{"status": "done"})
	}) {
		return
	}

	if !t.Run("managing park", func(t *testing.T) {
		refused(t, "a stop", "an unrelated architect", otherArchitect.session, child, map[string]any{"status": "backlog"})
		generation := r.d.state().Issues[child].Generation
		allowed(t, "a park", "its managing parent", treeArchitect.session, child, map[string]any{"status": "backlog"})
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the park of "+child+" and its slot's release", func() bool {
			got := r.d.state().Issues[child]
			return got.Phase == phase.Done && got.Slot == nil
		})
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the release of "+string(childArchitect.token), func() bool {
			_, releases := processEnds(r.rt, childArchitect.token)
			return releases > 0
		})
		stale(t, "after the park", childArchitect)
		before := len(launchesOf(r.rt, childArchitect.token))
		refused(t, "a resume of the parked child", "an unrelated architect", otherArchitect.session, child, map[string]any{"status": "todo"})
		refused(t, "a resume of the parked child", "the worker", worker.session, child, map[string]any{"status": "todo"})
		if got := r.d.state().Issues[child]; got.Phase != phase.Done || got.Slot != nil || len(launchesOf(r.rt, childArchitect.token)) != before {
			t.Fatalf("the refused resumes of %s left it %s with slot %+v and %d launches; want it parked with %d", child, got.Phase, got.Slot, len(launchesOf(r.rt, childArchitect.token)), before)
		}
		allowed(t, "a resume", "its managing parent", treeArchitect.session, child, map[string]any{"status": "todo"})
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the readmission of "+child, func() bool {
			got := r.d.state().Issues[child]
			return got.Phase != phase.Done && got.Generation > generation && len(launchesOf(r.rt, childArchitect.token)) > before
		})
		stale(t, "after the readmission", childArchitect)
	}) {
		return
	}

	if !t.Run("cancellation", func(t *testing.T) {
		before := closeRoot(t, other, "The work is finished.")
		state := answered(t, other, before)
		if keys := state.blocker("CLOSE_CHILD_OPEN"); len(keys) != 1 || keys[0] != unfinished {
			t.Fatalf("the close of %s with one complete and one unfinished child reads %s; want CLOSE_CHILD_OPEN naming %s alone", other, state, unfinished)
		}
		closeBody := func(reason string) map[string]any {
			body := map[string]any{"request_id": uuid.NewString(), "expected_revision": read(t, unfinished).LastSeq}
			if reason != "" {
				body["reason"] = reason
			}
			return body
		}
		code, answer := p.provenAs(otherArchitect.session, http.MethodPost, "/api/v2/issues/"+unfinished+"/close", closeBody(""))
		if now := read(t, unfinished).Status; code != http.StatusForbidden || refusalCode(answer) != "CLOSE_CALLER_FORBIDDEN" || now != "testing" {
			t.Fatalf("the managing parent's close of %s with no reason answered %d %s and left it %s; want 403 CLOSE_CALLER_FORBIDDEN and testing", unfinished, code, answerNote(answer), now)
		}
		refused(t, "a plain close", "its managing parent", otherArchitect.session, unfinished, map[string]any{"status": "done"})
		code, answer, was, now := write(t, otherArchitect.session, unfinished, map[string]any{"status": "done", "folded_into": tree, "fold_reason": "   ", "expected_sequence": read(t, unfinished).LastSeq})
		if code != http.StatusBadRequest || now != was {
			t.Fatalf("a fold of %s with a blank reason answered %d %s and moved it %s -> %s; want 400 and no change", unfinished, code, answerNote(answer), was, now)
		}
		reason := "The parent no longer wants this work."
		code, answer = p.provenAs(otherArchitect.session, http.MethodPost, "/api/v2/issues/"+unfinished+"/close", closeBody(reason))
		var closed struct {
			Outcome string `json:"outcome"`
			Reason  string `json:"reason"`
			Actor   struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
		}
		if code != http.StatusOK || json.Unmarshal(answer, &closed) != nil || closed.Outcome != "closed" || closed.Reason != reason || closed.Actor.ID != otherArchitect.session {
			t.Fatalf("the managing parent's reasoned close of %s answered %d %s; want 200 closed with its reason and session", unfinished, code, answerNote(answer))
		}
		if got, now := closeOf(t, unfinished), read(t, unfinished).Status; got.State != "closed" || got.Disposition == nil || *got.Disposition != "cancelled" || now != "done" {
			t.Fatalf("the reasoned close of %s reads %s at status %s; want closed as cancelled and done", unfinished, got, now)
		}
		if got := closeOf(t, other); got.blocker("CLOSE_CHILD_OPEN") != nil {
			t.Fatalf("after the cancellation of %s the close of %s still reads %s; want no open child", unfinished, other, got)
		}
	}) {
		return
	}

	if !t.Run("parked roots", func(t *testing.T) {
		asks := map[string]string{}
		for _, key := range []string{other, tree} {
			var ask struct {
				ID string `json:"id"`
			}
			code, answer := p.provenAs(architect(key).session, http.MethodPost, "/api/v2/issues/"+key+"/asks", map[string]any{"question": "Which release carries the change?"})
			if code != http.StatusCreated || json.Unmarshal(answer, &ask) != nil || ask.ID == "" {
				t.Fatalf("the ask of %s's architect = %d %s", key, code, answerNote(answer))
			}
			asks[key] = ask.ID
		}
		r.person(http.MethodPatch, "/api/v1/issues/"+other, map[string]any{"status": "backlog"}, http.StatusOK, nil)
		r.person(http.MethodPatch, "/api/v1/issues/"+tree, map[string]any{"status": "icebox"}, http.StatusOK, nil)
		for _, key := range []string{other, tree} {
			testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the stop of "+key+" and its slot's release", func() bool {
				got := r.d.state().Issues[key]
				return got.Phase == phase.Done && got.Slot == nil
			})
		}
		for _, key := range []string{other, tree} {
			code, answer := r.dispatchRequest(http.MethodPut, "/api/v2/asks/"+asks[key]+"/state",
				map[string]any{"state": "answered", "text": "The next release carries it.", "expected_edited_at": nil}, "X-Dispatch-User", "step-records")
			if code != http.StatusOK {
				t.Fatalf("a person's answer on %s = %d %s", key, code, answerNote(answer))
			}
		}
		staysStopped(t, "the answer alone", []string{other, tree}, 2*time.Second)
		for _, key := range []string{other, tree} {
			allowed(t, "a resume", "the controller", controller, key, map[string]any{"status": "todo"})
		}
		staysStopped(t, "the controller's todo", []string{other, tree}, 2*time.Second)
		token := r.tokenOf(tree, claim.RoleArchitect)
		before := launches(tree)
		r.person(http.MethodPatch, "/api/v1/issues/"+tree, map[string]any{"status": "icebox"}, http.StatusOK, nil)
		r.person(http.MethodPatch, "/api/v1/issues/"+tree, map[string]any{"status": "todo"}, http.StatusOK, nil)
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the relaunch of "+string(token), func() bool { return launches(tree) > before })
		launch := lastLaunch(t, r.rt, token)
		treeArchitect.mu.Lock()
		treeArchitect.holdArchitectPrompt = func(shimwire.Prompt) bool { return true }
		treeArchitect.mu.Unlock()
		treeArchitect.attach(launch)
		ref := "dispatch://" + tree + "/ask/" + asks[tree]
		var received []string
		for deadline := time.After(10 * time.Second); ; {
			select {
			case prompt := <-treeArchitect.prompts:
				received = append(received, prompt.Message)
				if strings.Contains(prompt.Message, ref) && strings.Contains(prompt.Message, "ask-answered") {
					return
				}
				continue
			case <-deadline:
			}
			break
		}
		t.Fatalf("the relaunched architect of %s (session %s, resumed from %q) received %q; want a prompt that names the answered ask %s",
			tree, treeArchitect.session, launch.ResumeSessionFile, received, ref)
	}) {
		return
	}

	t.Run("repair after restart", func(t *testing.T) {
		mark := r.logs.Len()
		r.d.stop()
		r.reboot()
		if testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool {
			return r.d.state().Issues[v1].Slot != nil || launches(v1) > 0 || turnsOf(repaired.token, mark) > 0
		}) {
			got := r.d.state().Issues[v1]
			t.Fatalf("the repair of %s gave it a slot or a turn after the daemon's restart: phase %s, slot %+v, launches %d, turns %d; want none",
				v1, got.Phase, got.Slot, launches(v1), turnsOf(repaired.token, mark))
		}
		stale(t, "after the daemon's restart", repaired)
		if got := read(t, v1).Status; got != "in_progress" {
			t.Fatalf("the repaired root %s stands %s after the daemon's restart; want in_progress", v1, got)
		}
	})
}
