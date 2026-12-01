// The live proof of dispatch://INFRA-5602's todo-drops-held-task: the task of a retro after a
// close that a claim holds unsent, behind a turn of its agent's own, is dropped once a todo ends
// that retro, and never sent into the run the todo starts. That was review 1's defect, fixed in
// 09a06c6b9cf5. This test is the one that runs what run wires for it: workflow's
// retroAfterCloseHolds, which run hands the supervisor (daemon.go, plan.retroAfterCloseHolds and
// RetroAfterCloseHolds). Supervise reads a missing check as "the task holds", and the faster tests
// of the drop (outbox_retro_test.go's TestTheTaskOfARetroATodoEndedIsDroppedRatherThanSent and
// supervise's TestATaskOfARetroAfterACloseIsSentOnlyWhileThatRetroIsOpen) each set the check
// themselves, so a run that dropped either line passes them and fails here. The text of a retro's
// task after a close is held by workflow's unit tests (retro_task_test.go, wake_retro_test.go).
//
// It is an ordinary test of the package, which CI's daemon-live job runs by name, on the job's
// PostgreSQL and the package's test NATS server (newLiveProof), with the job's git and jj 0.38 or
// later, which the daemon's boot refuses to start without. The daemon's log goes to the test's
// directory under LEGION_TEST_DAEMON_LOG_DIR (liveLogDir).
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// whole-daemon harness (startDaemonLogging). Facts enter only by the transports production has: the
// Dispatch envelopes of the ENVOY_NOTIFICATIONS stream, the daemon's own HTTP routes, its worker
// stream, and the runtime's own report of a process. The step reads GET /legion/v1/state, the
// operator's claim listing for the task a claim holds, the prompts the implementer's process was
// given, and the step rows the daemon wrote to the Dispatch stand-in.
//
// What the proof stands in for lies outside the change. Dispatch is liveDispatch, the board the
// package's whole-daemon live proofs share (dispatch_board_test.go), fronted by linkedDispatch
// (sub_architect_live_test.go) for the blocked_by links the driver gives an issue; GitHub is
// stepRecordsGitHub (step_records_rig_test.go); Envoy's listener for the daemon's notices is the
// package's noticeListener; and no agent runs: each claim is launched by the package's fake
// runtime, and the driver plays each claim over the daemon's own worker stream and HTTP routes, as
// a pane's shim and its agent do (retroAgent).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	// retroWait bounds each wait for something the daemon must do: long enough for a loaded runner.
	retroWait = 20 * time.Second
	// retroPoll is how often a wait asks its question.
	retroPoll = 50 * time.Millisecond
	// retroCap is the admission cap: a slot for the test root T and one for the child the step runs.
	retroCap = 2
	// retroClosedClause is the clause of R2 that tells the task of a retro after a close from the
	// task of an open issue's retro (workflow's retroAfterCloseTask).
	retroClosedClause = "This issue is closed"
)

// retroLive is one run of the proof: the booted daemon, its test root, and the stand-ins the step
// reads the daemon's writes back from.
type retroLive struct {
	liveProof
	rt    *fake.Runtime
	built *built
	links *linkedDispatch
	// tree is the test root T, under which the step runs its child. It is seeded at admitted with
	// its design gate approved, so the boot starts its first phase.
	tree string
	// seq is the Dispatch sequence the next envelope the driver publishes carries, and issues numbers
	// the issues the step makes.
	mu     sync.Mutex
	seq    int64
	issues int
}

// TestTheRetroRunsAfterTheCloseLive drives the proof's step against one booted daemon.
func TestTheRetroRunsAfterTheCloseLive(t *testing.T) {
	// Not parallel: a live proof of the whole daemon, whose steps hold wall-clock bounds (liveSettle's
	// quiet watch and each wait's own) that the parallel tests' load could make it miss.
	r := newRetroLive(t)
	r.step("todo-drops-held-task", r.todoDropsHeldTask)
}

// newRetroLive boots the daemon over the package's test broker with the test root T recorded, and
// registers and readies T's architect.
func newRetroLive(t *testing.T) *retroLive {
	t.Helper()
	p := newLiveProof(t)
	p.cfg.AdmissionCap = retroCap
	links := &linkedDispatch{board: p.board, links: map[string][]string{}}
	front := httptest.NewServer(links)
	t.Cleanup(front.Close)
	p.cfg.DispatchURL = front.URL
	r := &retroLive{liveProof: p, rt: fake.NewRuntime(), built: &built{}, links: links, tree: p.cfg.Project + "-1", seq: 1, issues: 1}
	r.rt.InPod = true
	r.seedRoot()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = newStepRecordsGitHub(t).url
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	architect := r.register(r.tree, claim.RoleArchitect)
	r.note("booted the daemon over the package's test broker and its own PostgreSQL; registered and readied %s's architect as session %s", r.tree, architect.session)
	return r
}

// seedRoot records T as the daemon holds a root the moment its architect's spec is approved: at
// admitted, handed to Legion, its gate opened, its lifecycle under the workflow, and its
// architect's claim a launch a previous daemon began and never recorded, which the boot relaunches.
// The boot's admission pass then starts its first phase, which is the start of its run.
func (r *retroLive) seedRoot() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	key := r.tree
	r.board.show(key, "in_progress")
	// Dispatch shows T's spec approved at its latest version, as its gate row records it, for the
	// read before each start of a gated step (the outbox's designGateStandsInDispatch).
	r.board.approve("spec-"+key, 1, 1)
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, record.Issue{
			Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
			Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A",
			LastDispatchSeq: 1, HandedOver: true,
		}); err != nil {
			return err
		}
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: "spec-" + key, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true})
	}); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
	r.board.approve("spec-"+key, approved, 1)
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	architect := r.token(key, claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: key, Issue: key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch on %s: %v", key, err)
	}
	writePrompt(t, r.cfg, architect)
}

// todo-drops-held-task: a child of T runs into implementing, and its implementer, idle since its
// task, starts a turn of its own (it reports streaming). A person closes the child, so the task of
// its retro after the close waits on that claim behind the turn, unsent; a person then sets the
// child back to todo under T, held at admitted by a blocked_by link to an open issue, which ends
// that retro stopped. Once the agent's own turn ends, no retro task reaches it: the todo dropped the
// task the claim held.
func (r *retroLive) todoDropsHeldTask() {
	c := r.newKey()
	r.publishIssue(c, "todo", r.tree, nil)
	r.waitIssue(c+" in planning", c, func(i api.Issue) bool { return i.Phase == phase.Planning })
	r.plan(c)
	r.waitIssue(c+" in implementing", c, func(i api.Issue) bool { return i.Phase == phase.Implementing })
	implementer := r.register(c, claim.RoleImplementer)
	implementer.next()
	implementer.endTurn()
	implementer.beginOwnTurn()
	pending := func() string {
		if p := r.d.claim(implementer.token).Pending; p != nil {
			return p.ID
		}
		return "none"
	}
	mark := len(implementer.promptsFrom(0))
	r.publishIssue(c, "done", r.tree, nil)
	r.waitIssue(c+" at done", c, func(i api.Issue) bool { return i.Status == "done" })
	r.requireRetroStarted(c)
	var held *api.DeliveryView
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		held = r.d.claim(implementer.token).Pending
		return held != nil && held.ConfirmedAt == nil && retroTaskText(held.Task, true)
	}) {
		holds := "none"
		if held != nil {
			holds = fmt.Sprintf("%s, confirmed %v, its first line %q", held.ID, held.ConfirmedAt != nil, firstLine(held.Task))
		}
		r.t.Fatalf("the retro after the close's task held unconfirmed on %s behind its own turn: not within %s; the claim's pending task is %s", implementer.token, retroWait, holds)
	}
	r.note("a person closed %s while its implementer is in a turn of its own; read back: the claim holds the retro's task after the close %s unconfirmed, its text naming %q and %q: %s",
		c, held.ID, "Phase: retro.", retroClosedClause, firstLine(held.Task))
	blocker := r.newKey()
	r.waitProcessedAny(r.publishIssue(blocker, "in_progress", "", nil))
	r.waitProcessedAny(r.publishIssue(c, "todo", r.tree, []string{blocker}))
	r.awaitRetroRowStopped(c)
	r.note("a person set %s back to todo under %s, blocked_by %s; read back: its retro row ended stopped; the claim's pending task now %s", c, r.tree, blocker, pending())
	implementer.endOwnTurn()
	time.Sleep(liveSettle)
	got := 0
	for _, p := range implementer.promptsFrom(mark) {
		if retroTaskText(p.Message, false) {
			got++
		}
	}
	r.note("read back: after its own turn ended, %s's implementer was given %d retro tasks over %s; its pending task %s", c, got, liveSettle, pending())
	if got != 0 {
		r.t.Fatalf("%s's implementer was given %d retro tasks after the todo ended its retro after the close, want none", c, got)
	}
}

// ---- the processes the driver plays --------------------------------------------------------------

// retroAgent plays a registered claim over its shim connection and keeps the prompts it receives.
// An architect works a prompt on its own when the driver has no turn running. For other roles,
// the driver ends the turns.
type retroAgent struct {
	r       *retroLive
	token   claim.Token
	issue   string
	role    claim.Role
	session string
	secret  string
	sh      *shim
	// writing serialises frames from the reader, the architect's turns and the driver.
	writing sync.Mutex
	mu      sync.Mutex
	prompts []shimwire.Prompt
	open    []string
	// openSince is the time before the first pending prompt's agent_start was written.
	openSince  time.Time
	inTurn     bool
	aloneTurns aloneTurnQueue
	closed     bool
	taken      int
}

// register brings the launched claim of role on issue, an issue of T's tree, to ready, as its
// pane's shim and its agent do: it waits for the claim's launch, dials the worker stream with that
// launch's boot token, registers the session and reports it ready.
func (r *retroLive) register(issue string, role claim.Role) *retroAgent {
	t := r.t
	t.Helper()
	token := r.token(issue, role)
	var spec runtime.SpawnSpec
	r.until("the runtime launching "+string(token), func() bool {
		launches := launchesSince(r.rt, token, 0)
		if len(launches) == 0 {
			return false
		}
		spec = launches[len(launches)-1].Spec
		return true
	})
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	session := "ses_" + string(role) + "_" + issue
	a := &retroAgent{r: r, token: token, issue: issue, role: role, session: session}
	a.sh = dialShim(t, address, spec.BootToken)
	r.until(string(token)+" with its shim connected", func() bool {
		return r.d.claim(token).State == string(supervise.StateShimConnected)
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: spec.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl", AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	a.secret = registered.Secret
	a.sh.serve(a.serve)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: a.secret, Generation: spec.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	return a
}

// serve reads the shim connection and answers protocol negotiations and state probes. It
// acknowledges prompts and starts the turns the driver ends. It runs each prompt an idle
// architect takes (turnAlone) on a goroutine of its own, so the reader can still answer
// while an activity report waits on the daemon.
func (a *retroAgent) serve() {
	reader := a.sh.lines
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			if !a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}) {
				return
			}
		case shimwire.GetState:
			a.mu.Lock()
			streaming := len(a.open) > 0 || a.inTurn || a.aloneTurns.streaming()
			a.mu.Unlock()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if !a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data}) {
				return
			}
		case shimwire.Prompt:
			if !a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}) {
				return
			}
			a.mu.Lock()
			a.prompts = append(a.prompts, f)
			if a.role == claim.RoleArchitect && !a.inTurn {
				a.aloneTurns.queue(a.sh, &a.mu, func(beforeEnd func()) {
					a.turnAlone(f, beforeEnd)
				})
				a.mu.Unlock()
				continue
			}
			if len(a.open) == 0 {
				a.openSince = time.Now()
			}
			a.open = append(a.open, f.ID)
			a.mu.Unlock()
			a.answer()
			if !a.send(shimwire.AgentStart{DeliveryID: f.DeliveryID}) {
				return
			}
		}
	}
}

// turnAlone plays one architect turn. Its report waits until the daemon records the start. The
// state probe stops reading the turn streaming before its agent_end is written, so a probe the
// daemon sends once it has read that end does not find a turn it never sees end.
func (a *retroAgent) turnAlone(prompt shimwire.Prompt, beforeEnd func()) {
	if a.connectionEnded() {
		return
	}
	a.answer()
	since := time.Now()
	if !a.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID}) || !a.awaitTurnStart(since) {
		return
	}
	a.reportActivity()
	beforeEnd()
	a.send(shimwire.AgentEnd{})
	a.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
}

// awaitTurnStart waits for the store to hold a start of the claim's turn at or after since, or
// returns false if the test ends the connection. It reads the store, whose read returns its error,
// since an architect's prompt turn (turnAlone) waits here on a goroutine that is not the test's.
func (a *retroAgent) awaitTurnStart(since time.Time) bool {
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		if a.connectionEnded() {
			return true
		}
		return a.r.turnStartRecorded(a.token, since)
	}) {
		a.r.t.Errorf("the daemon did not record the start of %s's turn within %s", a.token, retroWait)
		return false
	}
	return !a.connectionEnded()
}

// reportActivity posts the turn-end report unless the connection has ended (connectionEnded).
// It logs a refused report and continues because the plugin reports activity on a best-effort
// basis.
func (a *retroAgent) reportActivity() {
	if a.connectionEnded() {
		return
	}
	if err := a.r.d.reportActivity(a.token, a.session, a.secret, claim.BackgroundWork{}); err != nil && !a.connectionEnded() {
		a.r.t.Logf("the turn-end report of %s was not sent: %v", a.token, err)
	}
}

// connectionEnded says whether the proof closed the connection or began its cleanup.
func (a *retroAgent) connectionEnded() bool {
	if a.sh.ending() {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closed
}

// send writes one frame to the daemon, and says whether the connection took it.
func (a *retroAgent) send(frame shimwire.Frame) bool {
	a.writing.Lock()
	defer a.writing.Unlock()
	return a.sh.writer.WriteFrame(frame) == nil
}

// answer is the agent's model answering, which Oh My Pi's message_end names as message.provider and
// message.model. It runs on serve's goroutine too, so a failure marks the test failed and goes on.
func (a *retroAgent) answer() {
	provider, model, _ := strings.Cut(stepRecordsModel, "/")
	frame, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "provider": provider, "model": model}})
	if err != nil {
		a.r.t.Errorf("encode the model's answer: %v", err)
		return
	}
	a.send(shimwire.Raw{Type: "message_end", JSON: frame})
}

// endTurn reports the end of the running prompt turn and sends its end and prompt results.
func (a *retroAgent) endTurn() {
	a.mu.Lock()
	running, since := len(a.open) > 0, a.openSince
	a.mu.Unlock()
	if !running || !a.awaitTurnStart(since) {
		return
	}
	a.reportActivity()
	a.mu.Lock()
	open := a.open
	a.open = nil
	a.mu.Unlock()
	a.send(shimwire.AgentEnd{})
	for _, id := range open {
		a.send(shimwire.PromptResult{ID: id, AgentInvoked: true})
	}
}

// next waits for the next prompt of this agent the step has not read, and answers it.
func (a *retroAgent) next() shimwire.Prompt {
	a.r.t.Helper()
	var prompt shimwire.Prompt
	a.r.until("a task for "+string(a.token), func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if len(a.prompts) <= a.taken {
			return false
		}
		prompt = a.prompts[a.taken]
		a.taken++
		return true
	})
	return prompt
}

// promptsFrom is the prompts of this agent from the n-th on.
func (a *retroAgent) promptsFrom(n int) []shimwire.Prompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	if n >= len(a.prompts) {
		return nil
	}
	return slices.Clone(a.prompts[n:])
}

// grant is a capability grant minted for this session now, as its `legion` tool mints one per
// operation: in T's tree, for its own issue.
func (a *retroAgent) grant() string {
	a.r.t.Helper()
	status, body := a.r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: a.session, Secret: a.secret, Tree: a.r.tree, Issue: a.issue}, false)
	if status != http.StatusOK {
		a.r.t.Fatalf("the grant of %s = %d %s, want 200", a.token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		a.r.t.Fatalf("decode the grant of %s: %v", a.token, err)
	}
	return granted.GrantID
}

// beginOwnTurn waits for every prompt turn the architect works alone to finish writing its
// frames. It starts a turn no prompt of the daemon's started and returns once the
// store records its start. The agent reports it streaming until endOwnTurn.
func (a *retroAgent) beginOwnTurn() {
	a.r.t.Helper()
	a.r.until("no prompt turn running on "+string(a.token), func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.aloneTurns.open() != nil {
			return false
		}
		a.inTurn = true
		return true
	})
	since := time.Now()
	a.send(shimwire.AgentStart{})
	if !a.awaitTurnStart(since) {
		a.r.t.Fatalf("the turn of %s did not start", a.token)
	}
}

// endOwnTurn answers with the model, reports activity and ends the turn beginOwnTurn started.
func (a *retroAgent) endOwnTurn() {
	a.r.t.Helper()
	a.answer()
	a.reportActivity()
	a.mu.Lock()
	a.inTurn = false
	a.mu.Unlock()
	a.send(shimwire.AgentEnd{})
}

// ---- what the step drives and reads ---------------------------------------------------------------

// plan plays the planner's turn on key: it takes the task, writes its handoff record of the plan to
// Dispatch under its own session, completes, and ends its turn.
func (r *retroLive) plan(key string) {
	r.t.Helper()
	planner := r.register(key, claim.RolePlanner)
	planner.next()
	req := api.HandoffCompleteRequest{Summary: "planned", GrantID: planner.grant()}
	req.HandoffID, req.HandoffVersion = r.board.handoff(key, "plan", planner.session), 1
	if status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false); status != http.StatusOK {
		r.t.Fatalf("the planner's completion of %s's plan = %d %s, want 200", key, status, strings.TrimSpace(string(body)))
	}
	planner.endTurn()
}

// until waits up to retroWait for cond to hold, asking every retroPoll, and fails the test with
// what it waited for and that bound otherwise (testwait.WithinPolling).
func (r *retroLive) until(what string, cond func() bool) {
	r.t.Helper()
	testwait.WithinPolling(r.t, retroWait, retroPoll, fmt.Sprintf("%s within %s", what, retroWait), cond)
}

// newKey is the key of the next issue the proof makes.
func (r *retroLive) newKey() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issues++
	return fmt.Sprintf("%s-%d", r.cfg.Project, r.issues)
}

// token is the claim token of role on issue, as the daemon spells it.
func (r *retroLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// publishIssue publishes Dispatch's issue.updated event of a person's move of key to status from
// the Dispatch dashboard, under parent ("" for none), blocked_by blockers, on the next sequence,
// and answers its event id. The event stands for a write already on Dispatch's board, so the board
// shows it first, and Dispatch's reads of key answer its links (linkedDispatch).
func (r *retroLive) publishIssue(key, status, parent string, blockers []string) string {
	r.t.Helper()
	r.board.place(key, status, parent, false)
	r.links.link(key, blockers)
	r.mu.Lock()
	r.seq++
	seq := r.seq
	r.mu.Unlock()
	var parentKey any
	if parent != "" {
		parentKey = parent
	}
	issue := map[string]any{
		"key": key, "status": status, "title": key, "parent": parentKey, "rank": "M",
		"labels": liveDispatchLabels(false), "last_seq": seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
	}
	if len(blockers) > 0 {
		issue["blocked_by"] = blockers
	}
	payload, err := json.Marshal(map[string]any{
		"id": seq, "issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": issue,
	})
	if err != nil {
		r.t.Fatalf("encode the Dispatch event: %v", err)
	}
	return r.publish("notifications.dispatch.issue."+key+".issue.updated", "dispatch", fmt.Sprintf("%s-%s-%d", key, status, seq), string(payload))
}

// waitIssue waits for GET /legion/v1/state to show key as want says.
func (r *retroLive) waitIssue(what, key string, want func(api.Issue) bool) {
	r.t.Helper()
	var last api.Issue
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		issue, ok := r.d.state().Issues[key]
		last = issue
		return ok && want(issue)
	}) {
		r.t.Fatalf("%s: %s is %s/%s, not within %s", what, key, last.Phase, last.Status, retroWait)
	}
}

// waitProcessedAny waits for the daemon's processed_events row of the envelope eventID.
func (r *retroLive) waitProcessedAny(eventID string) {
	r.t.Helper()
	r.until("the daemon taking the envelope "+eventID, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(), "select exists(select 1 from processed_events where event_id = $1)", eventID).Scan(&taken); err != nil {
			r.t.Fatalf("read the processed event %s: %v", eventID, err)
		}
		return taken
	})
}

// retroTaskText says whether message is a retro's task, and, with closed, one after a close.
func retroTaskText(message string, closed bool) bool {
	return strings.Contains(message, "Phase: retro.") && (!closed || strings.Contains(message, retroClosedClause))
}

// retroRows is every retro record of issue the daemon wrote to the Dispatch stand-in, in the order of
// their first write, each as its fields stand.
func (r *retroLive) retroRows(issue string) []map[string]any {
	b := r.board
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows []map[string]any
	for _, id := range b.stepOrder {
		row := b.steps[id]
		if row["issue"] != issue || row["kind"] != "retro" {
			continue
		}
		copied := map[string]any{}
		for field, value := range row {
			copied[field] = value
		}
		rows = append(rows, copied)
	}
	return rows
}

// requireRetroStarted holds that issue's first retro record started and has not ended.
func (r *retroLive) requireRetroStarted(issue string) {
	r.t.Helper()
	var rows []map[string]any
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		if rows = r.retroRows(issue); len(rows) == 0 {
			return false
		}
		return rows[0]["started_at"] != nil && rows[0]["ended_at"] == nil
	}) {
		r.t.Fatalf("%s's retro row did not show its start and no end in Dispatch's step rows within %s; the rows: %v", issue, retroWait, rows)
	}
}

// awaitRetroRowStopped waits for a retro record of issue to show its start and its end stopped,
// with no plan rating.
func (r *retroLive) awaitRetroRowStopped(issue string) {
	r.t.Helper()
	var rows []map[string]any
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		rows = r.retroRows(issue)
		for _, row := range rows {
			if row["started_at"] != nil && row["ended_at"] != nil && row["result"] == "stopped" {
				return row["rating"] == nil
			}
		}
		return false
	}) {
		r.t.Fatalf("%s's retro row did not show its start and its end stopped, with no rating, in Dispatch's step rows within %s; the rows: %v", issue, retroWait, rows)
	}
}
