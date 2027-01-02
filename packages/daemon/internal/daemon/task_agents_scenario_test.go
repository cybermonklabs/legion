package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// TestTheAgentsOfOneIssueFollowTheirKeysAndTheArchitectAcceptsItsOwnTask runs one issue's task plan
// on the daemon and its controlled runtime against a scratch Dispatch. C and D share the key cd and
// their reviews the key r, A and its review have no key and A's first review fails, the architect
// implements G and gives its acceptance while an unkeyed agent reviews G, and X and Y share the key k.
// It reads the sessions, attempts, briefs and launch directories of the agents.
func TestTheAgentsOfOneIssueFollowTheirKeysAndTheArchitectAcceptsItsOwnTask(t *testing.T) {
	t.Parallel()
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ")
		}
	})
	s := newAgentsRun(r, client)
	s.plan(
		agentsTask("c", `role="implementer" agent="cd" merges="false" workspace="issue"`, "Build part C."),
		agentsTask("d", fmt.Sprintf(`role="implementer" agent="cd" needs=%q merges="false"`, s.ref("c")), "Build part D."),
		agentsTask("cr", fmt.Sprintf(`role="reviewer" agent="r" needs=%[1]q attests=%[1]q`, s.ref("c")), "Review part C."),
		agentsTask("dr", fmt.Sprintf(`role="reviewer" agent="r" needs=%q attests=%q`, s.ref("d", "cr"), s.ref("d")), "Review part D."),
		agentsTask("a", `role="implementer" merges="false" workspace="issue"`, "Build part A."),
		agentsTask("ar", fmt.Sprintf(`role="reviewer" needs=%[1]q attests=%[1]q`, s.ref("a")), "Review part A."),
		agentsTask("g", `role="implementer" agent="owner" merges="false"`, "Build part G."),
		agentsTask("gr", fmt.Sprintf(`role="reviewer" needs=%[1]q attests=%[1]q`, s.ref("g")), "Review part G."),
		agentsTask("accept", fmt.Sprintf(`role="acceptance" agent="owner" needs=%q`, s.ref("gr")), "Accept part G."),
		agentsTask("x", `role="implementer" agent="k" merges="false"`, "Build part X."),
		agentsTask("y", `role="implementer" agent="k" merges="false"`, "Build part Y."),
	)
	architectToken := r.token(claim.RoleArchitect)

	shared := s.takeWithin(20*time.Second, "C and A, two distinct agents in the issue's shared directory at once", 2, "c", "a")
	c, a := shared["c"], shared["a"]
	if c.worker.token == a.worker.token || c.worker.session == a.worker.session {
		t.Fatalf("two distinct agents in the issue's shared directory: C ran as %s in session %s and A as %s in session %s, want two agents",
			c.worker.token, c.worker.session, a.worker.token, a.worker.session)
	}
	if cDir, aDir := s.launchDir(c.worker.token), s.launchDir(a.worker.token); cDir != r.issueDir() || aDir != cDir ||
		c.placement.Workspace != "issue" || a.placement.Workspace != "issue" || c.placement.PlaceKey != a.placement.PlaceKey {
		t.Fatalf("two distinct agents in the issue's shared directory: C's agent %s was launched in %q at placement %+v and A's agent %s in %q at placement %+v, want both in the issue's working copy %q",
			c.worker.token, cDir, c.placement, a.worker.token, aDir, a.placement, r.issueDir())
	}
	if cHeld, aHeld := r.d.claim(c.worker.token), r.d.claim(a.worker.token); !claimHeldIn(cHeld, supervise.StateWorking, nil) || !claimHeldIn(aHeld, supervise.StateWorking, nil) {
		t.Fatalf("two distinct agents in the issue's shared directory at once: C's agent is %s (in turn %t) and A's agent %s (in turn %t), want both working",
			cHeld.State, cHeld.InTurn, aHeld.State, aHeld.InTurn)
	}
	s.requireBrief("the brief of C identifies C", c, "implementer", "Build part C.", "Build part D.")
	s.requireBrief("the brief of A identifies A", a, "implementer", "Build part A.")

	g := s.take("G, implemented by the architect", 1, "g")["g"]
	architect := r.claims[architectToken]
	if architect == nil || g.worker.token != architectToken || g.worker.session != architect.session {
		t.Fatalf("the architect implements G: G ran as %s in session %s, want the architect %s", g.worker.token, g.worker.session, architectToken)
	}
	s.requireBrief("the brief of G identifies G", g, "implementer", "Build part G.")

	var firstK attestationTask
	var firstID, secondID string
	for id, task := range s.take("the first of X and Y on key k", 1, "x", "y") {
		firstK, firstID, secondID = task, id, "y"
	}
	if firstID == "y" {
		secondID = "x"
	}

	cHead := s.build("c")
	c.submit(t, client, report.Facts{Summary: "Part C is built.", Commit: cHead, Body: "{}"})
	s.end(c)
	cr := s.take("C's review on key r", 1, "cr")["cr"]
	s.requireAttests(cr, c)
	s.requireBrief("the brief of C's review identifies C's review", cr, "reviewer", "Review part C.", "Review part D.")
	s.report(cr, report.Facts{Summary: "Part C passes review.", Commit: cHead, Verdict: "pass", Body: "{}"})

	d := s.take("D on key cd", 1, "d")["d"]
	if d.worker.token != c.worker.token || d.worker.session != c.worker.session || d.start.Run == c.start.Run {
		t.Fatalf("the two cd tasks share one session: D ran as %s in session %s on attempt %s, and C as %s in session %s on attempt %s",
			d.worker.token, d.worker.session, d.start.Run, c.worker.token, c.worker.session, c.start.Run)
	}
	s.requireBrief("the brief of D identifies D", d, "implementer", "Build part D.", "Build part C.")
	dHead := s.build("d")
	s.report(d, report.Facts{Summary: "Part D is built.", Commit: dHead, Body: "{}"})

	dr := s.take("D's review on key r", 1, "dr")["dr"]
	if dr.worker.token != cr.worker.token || dr.worker.session != cr.worker.session || dr.start.Run == cr.start.Run ||
		dr.worker.token == c.worker.token || dr.worker.session == c.worker.session {
		t.Fatalf("the two r tasks share a different session: D's review ran as %s in session %s on attempt %s, C's review as %s in session %s on attempt %s, and the cd tasks as %s in session %s",
			dr.worker.token, dr.worker.session, dr.start.Run, cr.worker.token, cr.worker.session, cr.start.Run, c.worker.token, c.worker.session)
	}
	s.requireAttests(dr, d)
	s.requireBrief("the brief of D's review identifies D's review", dr, "reviewer", "Review part D.", "Review part C.")
	s.report(dr, report.Facts{Summary: "Part D passes review.", Commit: dHead, Verdict: "pass", Body: "{}"})

	aHead := s.build("a")
	s.report(a, report.Facts{Summary: "Part A is built.", Commit: aHead, Body: "{}"})
	ar := s.take("A's unkeyed review", 1, "ar")["ar"]
	if ar.worker.token == a.worker.token || ar.worker.session == a.worker.session {
		t.Fatalf("A's unkeyed tasks get separate agents: A's review ran as %s in session %s, and A as %s in session %s",
			ar.worker.token, ar.worker.session, a.worker.token, a.worker.session)
	}
	s.requireAttests(ar, a)
	failed := report.Facts{Summary: "Part A fails review: rebuild part A.", Commit: aHead, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"}
	s.report(ar, failed)
	back := s.take("A's returned implementation", 1, "a")["a"]
	if back.start.Run == a.start.Run || back.worker.token != a.worker.token || back.worker.session != a.worker.session {
		t.Fatalf("A's implementation return uses its original available agent: the return ran as %s in session %s on attempt %s, and A first as %s in session %s on attempt %s",
			back.worker.token, back.worker.session, back.start.Run, a.worker.token, a.worker.session, a.start.Run)
	}
	if previous := attestationAttempt(t, readTypedPlan(t, client, r.key), back.start.Run).Previous; previous != a.start.Run || !strings.Contains(back.message, failed.Summary) {
		t.Fatalf("A's return follows its failed review: the returned attempt %s follows %s, want %s, with the finding %q in its brief:\n%s",
			back.start.Run, previous, a.start.Run, failed.Summary, back.message)
	}

	gHead := s.build("g")
	s.report(g, report.Facts{Summary: "Part G is built.", Commit: gHead, Body: "{}"})
	gr := s.take("G's independent review", 1, "gr")["gr"]
	if gr.worker.token == architectToken || gr.worker.session == g.worker.session {
		t.Fatalf("the independent reviewer uses a different session: G's review ran as %s in session %s, and the architect implemented G as %s in session %s",
			gr.worker.token, gr.worker.session, g.worker.token, g.worker.session)
	}
	s.requireAttests(gr, g)
	s.report(gr, report.Facts{Summary: "Part G passes review.", Commit: gHead, Verdict: "pass", Body: "{}"})
	accept := s.take("the acceptance of G", 1, "accept")["accept"]
	s.requireBrief("the brief of the acceptance identifies the acceptance", accept, "acceptance", "Accept part G.")
	accept.submit(t, client, report.Facts{Summary: "The architect accepts part G.", Commit: gHead, Verdict: "pass"})
	accepted := attestationAttempt(t, readTypedPlan(t, client, r.key), accept.start.Run)
	var author string
	if n := len(accepted.Launches); n != 0 {
		author = accepted.Launches[n-1].Session
	}
	if accepted.Report == nil || accepted.Report.Session != g.worker.session || author != g.worker.session || !accepted.PassStands {
		t.Fatalf("the architect gives its assigned acceptance: Dispatch recorded the acceptance %+v from a launch of session %q, want a standing pass from the architect's session %s",
			accepted.Report, author, g.worker.session)
	}
	if accept.worker.token != architectToken {
		t.Fatalf("the architect gives its assigned acceptance: the acceptance ran as %s, want the architect %s", accept.worker.token, architectToken)
	}
	s.end(accept)

	s.drain()
	for _, h := range s.held {
		if h.task == secondID {
			t.Fatalf("X and Y both use k without overlapping turns: task %s was given to %s while the turn of task %s ran on %s",
				secondID, h.agent.token, firstID, firstK.worker.token)
		}
	}
	if held := r.d.claim(firstK.worker.token); !claimHeldIn(held, supervise.StateWorking, nil) {
		t.Fatalf("the first task %s of key k is held in its turn: its agent %s is %s (in turn %t)", firstID, firstK.worker.token, held.State, held.InTurn)
	}
	kHead := s.build(firstID)
	s.report(firstK, report.Facts{Summary: "The first part of key k is built.", Commit: kHead, Body: "{}"})
	secondK := s.take("the second of X and Y on key k", 1, secondID)[secondID]
	if secondK.worker.token != firstK.worker.token || secondK.worker.session != firstK.worker.session {
		t.Fatalf("X and Y both use k: task %s ran as %s in session %s, and task %s as %s in session %s",
			secondID, secondK.worker.token, secondK.worker.session, firstID, firstK.worker.token, firstK.worker.session)
	}
}

// TestALostOrIncompatibleKeyedSessionGetsAFreshAgentAndTheArchitectIsToldOnce runs two issues whose D
// follows C on the key cd. On the first, cd's session is lost after C. On the second, D runs as a
// reviewer, a role that C's implementer session cannot serve and a new session can. Each time D runs in
// a fresh session of cd's claim, the architect is told once of the unavailable session, and D's brief
// gives the reason.
func TestALostOrIncompatibleKeyedSessionGetsAFreshAgentAndTheArchitectIsToldOnce(t *testing.T) {
	t.Parallel()
	nats := workflowNATS(t)
	r, client := newAttestationRigOn(t, nats, nil, nil)
	s := newAgentsRun(r, client)
	s.plan(
		agentsTask("c", `role="implementer" agent="cd" merges="false"`, "Build part C."),
		agentsTask("b", `role="implementer" merges="false"`, "Build part B."),
		agentsTask("d", fmt.Sprintf(`role="implementer" agent="cd" needs=%q merges="false"`, s.ref("c", "b")), "Build part D."),
	)
	first := s.take("C and B of the issue that loses cd's session", 2, "c", "b")
	c, b := first["c"], first["b"]
	s.report(c, report.Facts{Summary: "Part C is built.", Commit: s.build("c"), Body: "{}"})
	lost := c.worker.session
	r.loseSession(c.worker)
	r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *c.saved.ProcessLocator, At: time.Now()})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to see the end of cd's process", func() bool {
		held, found, err := r.st.ReadClaim(t.Context(), c.worker.token)
		if err != nil {
			t.Fatalf("read cd's claim: %v", err)
		}
		return found && held.ProcessEnded.Generation == c.saved.ProcessGeneration
	})
	s.report(b, report.Facts{Summary: "Part B is built.", Commit: s.build("b"), Body: "{}"})
	d := s.take("D after cd's session was lost", 1, "d")["d"]
	if d.worker.token != c.worker.token || d.worker.session == lost {
		t.Fatalf("a lost reused session gets a fresh replacement: D ran as %s in session %s, want cd's claim %s in a session other than the lost %s",
			d.worker.token, d.worker.session, c.worker.token, lost)
	}
	r.pod.mu.Lock()
	refused := slices.Clone(r.pod.refusedResumes)
	r.pod.mu.Unlock()
	if !slices.Contains(refused, string(c.worker.token)+" "+sessionFile(lost)) {
		t.Fatalf("a lost reused session gets a fresh replacement: the runtime refused the resumes %v, want the resume of cd's lost session %s", refused, lost)
	}
	s.requireFresh("a lost reused session gets a fresh replacement", d, lost, claim.RoleImplementer, "is in no session store")

	r.d.stop()
	js, err := jetstream.New(testnats.Connect(t, nats))
	if err == nil {
		err = js.DeleteStream(t.Context(), "ENVOY_NOTIFICATIONS")
	}
	if err != nil {
		t.Fatalf("empty the notification stream before the second issue's rig: %v", err)
	}
	r, client = newAttestationRigOn(t, nats, nil, nil)
	s = newAgentsRun(r, client)
	s.plan(
		agentsTask("c", `role="implementer" agent="cd" merges="false"`, "Build part C."),
		agentsTask("b", `role="implementer" merges="false"`, "Build part B."),
		agentsTask("d", fmt.Sprintf(`role="reviewer" agent="cd" needs=%q attests=%q`, s.ref("c", "b"), s.ref("b")), "Review part B."),
	)
	first = s.take("C and B of the issue whose D runs as a reviewer", 2, "c", "b")
	c, b = first["c"], first["b"]
	s.report(c, report.Facts{Summary: "Part C is built.", Commit: s.build("c"), Body: "{}"})
	incompatible, implementer := c.worker.session, c.worker
	r.ended[implementer.token] = true
	r.pod.holdEffects(func(_ context.Context, method string, token claim.Token) error {
		if token == implementer.token && (method == "Stop" || method == "Spawn") {
			implementer.closeConn()
		}
		return nil
	})
	s.report(b, report.Facts{Summary: "Part B is built.", Commit: s.build("b"), Body: "{}"})
	d = s.take("D as a reviewer after C's implementer session", 1, "d")["d"]
	if d.worker.token != c.worker.token || d.worker.session == incompatible {
		t.Fatalf("an incompatible reused session gets a fresh replacement: D ran as %s in session %s, want cd's claim %s in a session other than C's %s",
			d.worker.token, d.worker.session, c.worker.token, incompatible)
	}
	s.requireFresh("an incompatible reused session gets a fresh replacement", d, incompatible, claim.RoleReviewer,
		"the task runs as role reviewer and the previous session ran as implementer")
}

type agentsRun struct {
	r      *tasksRig
	client *dispatch.HTTPClient
	held   []agentsBrief
	tasks  map[string]string
	busy   map[claim.Token]bool
}

type agentsBrief struct {
	agent  *stepClaimant
	prompt shimwire.Prompt
	task   string
	start  reportTaskIdentity
}

func newAgentsRun(r *tasksRig, client *dispatch.HTTPClient) *agentsRun {
	return &agentsRun{r: r, client: client, tasks: map[string]string{}, busy: map[claim.Token]bool{}}
}

func agentsTask(id, attributes, text string) string {
	return fmt.Sprintf(":::plan_task{#%s %s}\n%s\n:::\n", id, attributes, text)
}

func (s *agentsRun) ref(ids ...string) string {
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = "dispatch://" + s.r.key + "/artifact/plan-md#b-" + id
	}
	return strings.Join(refs, " ")
}

func (s *agentsRun) plan(tasks ...string) {
	r := s.r
	r.t.Helper()
	artifact := r.document("plan.md", strings.Join(tasks, "\n"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register the plan of %s = %d %s, want 200", r.key, status, body)
	}
	approveTypedPlan(r)
}

func (s *agentsRun) build(id string) string {
	s.r.t.Helper()
	return s.r.repo.Commit(s.r.t, claim.IssueBranch(s.r.key), map[string]string{id + ".txt": "part " + id + "\n"}, "Build part "+id)
}

func (s *agentsRun) report(task attestationTask, facts report.Facts) {
	s.r.t.Helper()
	task.submit(s.r.t, s.client, facts)
	s.end(task)
}

func (s *agentsRun) end(task attestationTask) {
	task.worker.endTurn()
	delete(s.busy, task.worker.token)
}

func (s *agentsRun) begin(c *stepClaimant, p shimwire.Prompt) {
	if before, begun := c.begunAt(p); begun {
		c.awaitTurn(p, before)
	} else {
		c.startTurn(p)
	}
}

func (s *agentsRun) brief(c *stepClaimant, p shimwire.Prompt) agentsBrief {
	t := s.r.t
	t.Helper()
	h := agentsBrief{agent: c, prompt: p}
	text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
	if !ok || agentsTaskLine(text) == "" {
		return h
	}
	body, _, _ = strings.Cut(body, "\n")
	if err := json.Unmarshal([]byte(body), &h.start); err != nil || h.start.Run == "" || h.start.Launch == 0 || h.start.BindingID != p.DeliveryID {
		t.Fatalf("the brief %s to %s lacks its task's launch identity: %+v (%v)", p.DeliveryID, c.token, h.start, err)
	}
	task, known := s.tasks[h.start.Run]
	if !known {
		task = attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), h.start.Run).Definition.ID
		s.tasks[h.start.Run] = task
	}
	h.task = task
	return h
}

func agentsTaskLine(message string) string {
	for line := range strings.Lines(message) {
		if strings.HasPrefix(line, "Work on task ") {
			return strings.TrimSuffix(line, "\n")
		}
	}
	return ""
}

func (s *agentsRun) drain() {
	r, t := s.r, s.r.t
	t.Helper()
	r.attach()
	for _, c := range r.claims {
		if c.issue != r.key {
			continue
		}
		for more := true; more; {
			select {
			case p := <-c.prompts:
				s.held = append(s.held, s.brief(c, p))
			default:
				more = false
			}
		}
	}
	var kept []agentsBrief
	for _, h := range s.held {
		switch {
		case r.claims[h.agent.token] != h.agent:
		case h.task == "" && !s.busy[h.agent.token]:
			s.begin(h.agent, h.prompt)
			h.agent.endTurn()
		default:
			kept = append(kept, h)
		}
	}
	s.held = kept
}

func (s *agentsRun) take(what string, want int, ids ...string) map[string]attestationTask {
	s.r.t.Helper()
	return s.takeWithin(stepRecordsWait, what, want, ids...)
}

func (s *agentsRun) takeWithin(bound time.Duration, what string, want int, ids ...string) map[string]attestationTask {
	r, t := s.r, s.r.t
	t.Helper()
	got := map[string]attestationTask{}
	if !testwait.Holds(bound, 100*time.Millisecond, func() bool {
		s.drain()
		var rest []agentsBrief
		for _, h := range s.held {
			if _, taken := got[h.task]; h.task == "" || taken || len(got) >= want || !slices.Contains(ids, h.task) {
				rest = append(rest, h)
				continue
			}
			got[h.task] = s.accept(h)
		}
		s.held = rest
		return len(got) >= want
	}) {
		var held []string
		for _, h := range s.held {
			held = append(held, fmt.Sprintf("%s to %s in session %s", cmp.Or(h.task, "a daemon message"), h.agent.token, h.agent.session))
		}
		t.Fatalf("%s: within %s the agents of %s were given the briefs of %v, want %d of %v; the briefs they hold untaken: %v",
			what, bound, r.key, slices.Sorted(maps.Keys(got)), want, ids, held)
	}
	return got
}

func (s *agentsRun) accept(h agentsBrief) attestationTask {
	r, t := s.r, s.r.t
	t.Helper()
	view := readTypedPlan(t, s.client, r.key)
	attempt := attestationAttempt(t, view, h.start.Run)
	slot := typedPlanSlot(t, view, h.task)
	var launch *dispatch.WorkflowLaunch
	for i := range attempt.Launches {
		if attempt.Launches[i].Number == h.start.Launch {
			launch = &attempt.Launches[i]
		}
	}
	if !attempt.Current || slot.Attempt != h.start.Run || launch == nil || launch.Retired || launch.Session != h.agent.session || launch.Placement == nil {
		t.Fatalf("the brief of task %s to %s in session %s names attempt %s launch %d, and Dispatch holds the task's current attempt %s with the launches %+v",
			h.task, h.agent.token, h.agent.session, h.start.Run, h.start.Launch, slot.Attempt, attempt.Launches)
	}
	saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, h.start.Run)
	if err != nil || !found || saved.Launch != h.start.Launch || saved.Claim != h.agent.token || saved.Session != h.agent.session || saved.ProcessLocator == nil {
		t.Fatalf("the daemon saved the launch of task %s as %+v (found %t, %v), want launch %d on %s in session %s",
			h.task, saved, found, err, h.start.Launch, h.agent.token, h.agent.session)
	}
	s.begin(h.agent, h.prompt)
	s.busy[h.agent.token] = true
	return attestationTask{worker: h.agent, start: h.start, saved: saved, placement: *launch.Placement, message: h.prompt.Message}
}

func (s *agentsRun) requireBrief(what string, task attestationTask, role, text string, others ...string) {
	t := s.r.t
	t.Helper()
	line := agentsTaskLine(task.message)
	want := fmt.Sprintf("Work on task %s of %s as %s.", task.saved.Task, s.r.key, role)
	if line != want || task.saved.Attempt != task.start.Run || !strings.Contains(task.message, text) ||
		slices.ContainsFunc(others, func(other string) bool { return strings.Contains(task.message, other) }) {
		t.Fatalf("%s: the brief of attempt %s opens %q, want %q, with %q and none of %q; the brief:\n%s",
			what, task.start.Run, line, want, text, others, task.message)
	}
}

func (s *agentsRun) requireAttests(review, work attestationTask) {
	t := s.r.t
	t.Helper()
	inputs := attestationAttempt(t, readTypedPlan(t, s.client, s.r.key), review.start.Run).Inputs
	if !slices.ContainsFunc(inputs, func(input dispatch.WorkflowInput) bool { return input.Attempt == work.start.Run && input.Attests }) {
		t.Fatalf("each reviewer names its implementation in attests: the review attempt %s holds the inputs %+v, want attempt %s attested",
			review.start.Run, inputs, work.start.Run)
	}
}

func (s *agentsRun) lastStart(token claim.Token) fake.Call {
	t := s.r.t
	t.Helper()
	var last fake.Call
	for _, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			last = call
		}
	}
	if last.Method == "" {
		t.Fatalf("the runtime started no process of %s", token)
	}
	return last
}

func (s *agentsRun) requireFresh(what string, task attestationTask, unavailable string, role claim.Role, why string) {
	r, t := s.r, s.r.t
	t.Helper()
	start := s.lastStart(task.worker.token)
	if start.Method != "Spawn" || start.Spec.Role != role || start.Spec.ResumeSessionFile != "" || start.Spec.ResumeSessionID != "" || start.Spec.ResumeSession != "" {
		t.Fatalf("%s: the runtime last started %s by %s as %s resuming %q (%q, %q), want a fresh process as %s",
			what, start.Spec.Claim, start.Method, start.Spec.Role, start.Spec.ResumeSessionFile, start.Spec.ResumeSessionID, start.Spec.ResumeSession, role)
	}
	opening, _, _ := strings.Cut(task.message, "\n\n")
	if !strings.HasPrefix(opening, fmt.Sprintf("The session this claim ran before this one, %q, was abandoned where it stood: ", unavailable)) ||
		!strings.Contains(opening, why) {
		t.Fatalf("the fresh agent's brief gives the reason: the brief of attempt %s opens %q, want that session %s was abandoned because %s",
			task.start.Run, opening, unavailable, why)
	}
	r.lostSessionNotices(unavailable)
	s.drain()
	if told := r.lostSessionNotices(unavailable); len(told) != 1 {
		t.Fatalf("the architect receives one notice identifying the unavailable session %s: it was told %+v", unavailable, told)
	}
}

func (s *agentsRun) launchDir(token claim.Token) string {
	t := s.r.t
	t.Helper()
	spec := s.lastStart(token).Spec
	dir, err := rolestart.WorkspaceDir(spec.Repository, spec.Issue)
	if err == nil && spec.TaskWorktree != nil {
		dir, err = workspace.TaskDir(dir, spec.TaskWorktree.Name)
	}
	if err != nil {
		t.Fatalf("the launch directory of %s: %v", token, err)
	}
	return dir
}
