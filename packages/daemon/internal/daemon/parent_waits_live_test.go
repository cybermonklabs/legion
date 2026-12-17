//go:build e2e

// The live proof's driver for dispatch://INFRA-3320's check k14 (R9 to R12): a parent starts no
// phase while a Dispatch child of it is open, and an open child stops no phase already under way.
// A root implementing in its slot, whose architect sets a child under it todo, keeps its phase, its
// slot and its implementer's turn, and nobody is told anything. The implementer's completion of
// the phase is taken, and the start that follows it waits: the root stands in awaiting_children
// holding no slot, and its architect gets one awaiting-children notice. Once the child's pull
// request has merged and the child is done, the root goes back to testing, the start it held, and
// its tester is started with a task that names the child that merged and asks for no merge of the
// default branch.
//
// A second run, in parent_waits_close_live_test.go, takes a merging child through its merge and the
// daemon's checks close while the child's mirror still shows testing. Real admission passes and
// durable outbox history must leave the running parent's slot, entry and confirmed task intact
// before and after the close echo. A newer mirror reopen must hold the parent's next start, which
// its worker's completion raises, before and after that event reaches the record; a filed child
// that was never released must still hold it too. The other parent_waits_*_live_test.go runs order
// the child's close against its echoes, a restart, a held listing and a stale todo, and read the
// child's judgement at the parent's next start.
// scripts/e2e/parent-waits.sh builds one driver binary with `-tags e2e` and gives each test a
// fresh nats-server through lib/live-daemon-proof.sh. PostgreSQL is LEGION_TEST_PG_DSN's server.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// whole-daemon harness (startDaemonLogging, by way of liveIssueProof's boot), so the proof exercises
// the real configuration, the real store and its migrations, the real HTTP API, the real claim
// supervision and its worker stream, the real openWorkflow, the real JetStream consumers, the real
// admission pass and the real outbox lanes. Facts enter only as production's do: Dispatch's issue
// envelopes on the ENVOY_NOTIFICATIONS stream for the child's moves, the architect's own todo of it
// in Dispatch among them, and GitHub's pull-request envelopes on the same stream for the opening
// and the merge of the child's pull request; the daemon's own HTTP routes for each role's
// registration, readiness, grants and the implementer's completion; and the daemon's worker stream
// for the implementer's and the tester's turns.
// The other runs also apply controller observations through the supervising hook, with the
// daemon's own mirror, workflow and admission handlers, and the completions of the parent's
// implementer and tester over the daemon's HTTP routes.
// Each step reads the state API, the Dispatch and listener stand-ins and the workers'
// connections; the close interval also reads persisted work and the complete committed outbox
// history, including state changes whose effects have already run.
//
// What the proof stands in for lies outside the change. The broker is a native nats-server the
// script starts and names in LEGION_E2E_NATS_URL. Dispatch is the board the package's whole-daemon
// live proofs share (liveDispatch), which lists no issue at boot, so the child is in no mirror row
// until its release's own event. Envoy's listener is the package's noticeListener. GitHub is the
// harness's REST stand-in for the root's one pull request (liveGitHub), which answers the default
// branch's ref and the create of the issue branch the child's first phase makes. The two Apps'
// tokens are workflowTokenRecorder's placeholders. No agent runs: every claim is launched by the
// package's fake runtime, which provisions each workspace in the claim's own pod, and each role
// the proof acts as is driven over the daemon's own worker stream and HTTP routes. The root, its
// pull request, its slot, its approved design gate and its implementer's and architect's claims
// are seeded through the store, as every daemon test seeds its fixture. In the released-child
// case, the daemon records the child from the envelope of its architect's own todo. The second run
// seeds the child at merging, then drives GitHub's merge through the daemon to verifying and its
// real checks close.
package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// parentWaitsBase is the root's base branch, the repository's default, which the child's pull
// request merges into; parentWaitsHead is the head of the root's pull request, which its
// implementer's completion reports; and parentWaitsChildHead and parentWaitsChildMerge are the
// head the child's pull request merges at and its merge commit.
const (
	parentWaitsBase       = "main"
	parentWaitsHead       = "pw1"
	parentWaitsChildHead  = "pw-child"
	parentWaitsChildMerge = "pw-child-merge"
)

// parentWaitsLive is one run of the proof: the booted daemon, the root it drives and the child
// released under it with the number of the child's pull request, the root's implementer and
// architect as their agents reach the daemon, and the Dispatch sequence the next envelope the
// driver publishes carries.
type parentWaitsLive struct {
	liveIssueProof
	child   string
	childPR int
	imp     *liveClaimant
	arch    *liveSession
	seq     int64
}

// TestParentWaitsLive drives the released-child case's four steps, from the release to the return.
func TestParentWaitsLive(t *testing.T) {
	// Not parallel: a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream
	// ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it
	// would share, and its steps watch liveSettle's 3 s for what must not happen.
	r := newParentWaitsLive(t)
	r.step("step1-a-root-in-implementing-holds-a-slot-and-its-implementer-is-registered", r.rootHoldsASlot)
	r.step("step2-a-released-child-stops-no-phase-under-way", r.releaseStopsNothing)
	r.step("step3-the-implementers-completion-is-taken-and-the-next-start-waits-for-the-child", r.nextStartWaits)
	r.step("step4-the-childs-merge-and-done-take-the-root-back-to-testing-naming-the-child", r.rootComesBack)
}

// newParentWaitsLive boots the daemon over the script's broker once seed has recorded the root as
// seedGatedRoot records it, with its design gate approved and its architect's claim mid-launch too.
// Before the boot it files the child on the Dispatch stand-in alone, unlabelled in triage under
// the root, as an architect's `dispatch create` files a child it has not set todo yet: the board
// lists nothing at boot, so the daemon has neither a record nor a mirror row of the child until
// its release.
func newParentWaitsLive(t *testing.T) *parentWaitsLive {
	t.Helper()
	r := &parentWaitsLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/parent-waits.sh", parentWaitsBase, "the parent whose child goes first")}
	r.child, r.childPR, r.seq = r.cfg.Project+"-2", r.number+1, 1
	r.serveGitHub(&liveGitHub{sha: parentWaitsHead})
	r.seed()
	r.board.place(r.child, "triage", r.key, false)
	r.note("seeded: %s on the Dispatch stand-in alone, triage under %s, unlabelled", r.child, r.key)
	r.boot(nil)
	return r
}

// seed records the root through seedGatedRoot on an open pull request at parentWaitsHead, with its
// implementer serving run 1 and no phases row, so its implementing phase stands under way with no
// start written and not delivered: the phase an open child must not stop. Its design gate is
// approved and its architect's claim is mid-launch for boot to relaunch. seed places no child:
// each run's constructor seeds the child its case needs.
func (r *parentWaitsLive) seed() {
	r.t.Helper()
	r.seedGatedRoot(parentWaitsHead)
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer mid-launch serving run 1 and its architect mid-launch",
		r.key, r.number, parentWaitsHead, parentWaitsBase)
}

// publishIssue publishes Dispatch's own issue.updated event of key at status under parent, which
// the daemon's consumer reads as it reads any issue event: the echo of the daemon's own write
// (daemon true, the daemon's session its actor) or a person's move (daemon false)
// (publishIssueBy).
func (r *parentWaitsLive) publishIssue(key, status, parent string, daemon bool) {
	r.t.Helper()
	actor := map[string]string{"kind": "user", "id": "operator"}
	if daemon {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)}
	}
	r.publishIssueBy(actor, key, status, parent)
}

// publishIssueBy is publishIssue with the event's actor given: a session's own write in Dispatch
// carries {"kind": "session", "id": <its session>}. The board moves with it, as Dispatch's board
// moves, and stores the event (publishDispatch), and each event carries the next sequence.
func (r *parentWaitsLive) publishIssueBy(actor map[string]string, key, status, parent string) {
	r.t.Helper()
	r.board.place(key, status, parent, false)
	r.seq++
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": r.seq, "type": "issue.updated",
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": key, "status": status, "title": key, "parent": parent, "rank": "M",
			"labels": liveDispatchLabels(false), "last_seq": r.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		},
	})
	r.note("drove Dispatch's issue.updated envelope of %s: %s under %s, actor %s %s, sequence %d", key, status, parent, actor["kind"], actor["id"], r.seq)
}

// quoted is GET /legion/v1/state now, with its `admission` member printed under the step as the
// route served it and one line for the root and one for the child naming the fields the steps
// turn on, so what the run prints is the answer the step was judged on.
func (r *parentWaitsLive) quoted(what string) api.State {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, false)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d %s, want 200", status, body)
	}
	var served struct {
		Admission json.RawMessage `json:"admission"`
	}
	var state api.State
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	r.note("%s: admission %s", what, served.Admission)
	for _, key := range []string{r.key, r.child} {
		issue, recorded := state.Issues[key]
		if !recorded {
			r.note("   issues.%s: the state records no such issue", key)
			continue
		}
		implementer := "none"
		if worker, ok := issue.Workers[claim.RoleImplementer]; ok {
			implementer = fmt.Sprintf("%s (session %s)", worker.Claim.State, worker.Claim.Session)
		}
		r.note("   issues.%s: phase %s, status %s, tree %s, slot %s, implementer %s, phaseEntry %d, givenEntry %d",
			key, issue.Phase, issue.Status, issue.Tree, slotOf(issue), implementer, issue.PhaseEntry, issue.GivenEntry)
	}
	return state
}

// waitForState polls GET /legion/v1/state until want holds of it, then prints and returns that
// answer under the step's heading. A wait that gives up prints the answer it last had.
func (r *parentWaitsLive) waitForState(what string, want func(api.State) bool) api.State {
	r.t.Helper()
	held := false
	defer func() {
		if !held {
			r.quoted("the last answer before the wait for " + what + " gave up")
		}
	}()
	testwait.Eventually(r.t, what, func() bool { return want(r.d.state()) })
	held = true
	return r.quoted(what)
}

// implementerTopic is the Envoy role topic of the root's implementer, which nothing of the child
// reaches.
func (r *parentWaitsLive) implementerTopic() string {
	return notify.RoleTopicPrefix + string(r.token(claim.RoleImplementer))
}

// Step 1. The root is implementing and holds a slot of the cap; its implementer's relaunched
// claim is registered and ready, and works a turn of its own, the phase under way; its architect's
// is registered and ready too, which is the session that releases the child in step 2.
func (r *parentWaitsLive) rootHoldsASlot() {
	t := r.t
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.note("the architect is registered and ready on the launch this boot made for the claim the fixture left mid-launch")
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.startTurn("")
	r.note("the implementer is registered and ready on the launch this boot made, and began a turn of its own on its implementing phase")
	state := r.waitForState(r.key+" implementing in its slot with its implementer registered", func(state api.State) bool {
		root := state.Issues[r.key]
		return root.Phase == phase.Implementing && root.Slot != nil && slices.Contains(state.Admission.Active, r.key) &&
			root.Workers[claim.RoleImplementer].Claim.Session == r.imp.session
	})
	root := state.Issues[r.key]
	if worker := root.Workers[claim.RoleImplementer].Claim; worker.State != string(supervise.StateWorking) {
		t.Fatalf("%s's implementer is %s, want working the turn it began", r.key, worker.State)
	}
	if root.Architect == nil || root.Architect.Session != r.arch.session {
		t.Fatalf("%s's architect is %+v, want the registered session %s", r.key, root.Architect, r.arch.session)
	}
	if blocked := blockedBy(state, r.key); blocked != nil {
		t.Fatalf("admission.blocked names %s waiting on %v, want nothing: no child of it is open yet", r.key, blocked)
	}
	if _, recorded := state.Issues[r.child]; recorded {
		t.Fatalf("the state records %s before its release, want no record of it", r.child)
	}
	r.note("read back: %s in %s holding slot %s and in admission.active %v, its implementer %s on session %s, its architect %s on session %s",
		r.key, root.Phase, slotOf(root), state.Admission.Active, root.Workers[claim.RoleImplementer].Claim.State, r.imp.session,
		root.Architect.State, r.arch.session)
}

// Step 2. The architect sets the child todo in Dispatch itself, from triage, as `dispatch
// issue-update` writes it, and Dispatch's event of that write, whose actor is the architect's
// session, records the child in the root's tree; the daemon sets nothing of it back. The child is
// open under the root, whose implementer is in the middle of its phase, and an open child stops no
// phase under way: over liveSettle the root stays implementing in admission.active with its slot,
// its implementer keeps its turn, no message reaches the implementer's role topic and the
// architect gets no awaiting-children notice.
func (r *parentWaitsLive) releaseStopsNothing() {
	t := r.t
	r.publishIssueBy(map[string]string{"kind": "session", "id": r.arch.session}, r.child, "todo", r.key)
	r.waitForState(r.child+" recorded in the tree of "+r.key, func(state api.State) bool {
		return state.Issues[r.child].Tree == r.key
	})

	topic := r.implementerTopic()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		state := r.d.state()
		root := state.Issues[r.key]
		if root.Phase != phase.Implementing || root.Slot == nil || !slices.Contains(state.Admission.Active, r.key) {
			t.Fatalf("%s is %s holding slot %s, admission.active %v, within %s of %s's release; want it implementing in its slot: an open child stops no phase under way",
				r.key, root.Phase, slotOf(root), state.Admission.Active, liveSettle, r.child)
		}
		if told := r.notices.acceptedOn(topic); len(told) != 0 {
			t.Fatalf("%s took %+v after %s's release, want nothing: the implementer's phase goes on", topic, told, r.child)
		}
		if told := r.architectNotices(r.key, string(workflow.AwaitingChildrenNoticeKind)); len(told) != 0 {
			t.Fatalf("the architect took %s notices %+v while the phase runs, want none", workflow.AwaitingChildrenNoticeKind, told)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if working := r.d.claim(r.imp.token); working.State != string(supervise.StateWorking) {
		t.Fatalf("the implementer's claim is %s after the release, want it still working the turn it began", working.State)
	}
	if r.board.wrote(r.child, "triage") {
		t.Fatalf("the daemon set %s back to triage (writes %+v), want its architect's todo to stand", r.child, r.board.writes())
	}
	r.quoted(fmt.Sprintf("after %s", liveSettle))
	r.note("read back over %s: %s stayed implementing in admission.active with its slot, nothing on %s, no %s notice, the implementer's claim still working its turn, and no triage written on %s",
		liveSettle, r.key, topic, workflow.AwaitingChildrenNoticeKind, r.child)
}

// Step 3. From the turn it kept, the implementer writes its implement record and reports its
// completion of the phase. The daemon takes it, and the start that follows, testing, waits for the
// open child: the root stands in awaiting_children, in admission.blocked naming the child, and once
// the admission pass the completion owes has run, in neither admission.active nor
// admission.waiting, with no slot; its architect gets one awaiting-children notice naming the start
// it holds and the child. The implementer ends its turn, and over liveSettle nothing changes and
// nothing repeats.
func (r *parentWaitsLive) nextStartWaits() {
	t := r.t
	handoff := r.imp.handoff("implement")
	if status, failure := r.imp.complete("implemented the parent's own part", parentWaitsHead, "", handoff); status != http.StatusOK {
		t.Fatalf("the implementer's completion of implementing at %s naming record %s = %d %s %s, want 200",
			parentWaitsHead, handoff, status, failure.Code, failure.Error)
	}
	r.note("drove the implementer's POST /legion/v1/handoff/complete at %s naming its own implement record %s: 200", parentWaitsHead, handoff)
	r.imp.endTurn()
	r.note("drove the implementer's agent_end: its claim is idle")

	// The completion's fact moves the root into awaiting_children; the slot goes back in the
	// admission pass that fact owes, which runs after it (reason children_wait).
	state := r.waitForState(r.key+" in awaiting_children with no slot, blocked on "+r.child, func(state api.State) bool {
		root := state.Issues[r.key]
		return root.Phase == phase.AwaitingChildren && slices.Contains(blockedBy(state, r.key), r.child) && root.Slot == nil &&
			!slices.Contains(state.Admission.Active, r.key) && !slices.Contains(state.Admission.Waiting, r.key)
	})
	root := state.Issues[r.key]
	r.note("read back: %s in %s, status %s, no slot, in admission.blocked waiting on %v, in neither admission.active %v nor admission.waiting %v",
		r.key, root.Phase, root.Status, blockedBy(state, r.key), state.Admission.Active, state.Admission.Waiting)

	notices := r.waitArchitectNotices(r.key, string(workflow.AwaitingChildrenNoticeKind), 1)
	for _, want := range []string{
		r.key + " is in awaiting_children, holding the start of testing: the implementer completed implementing",
		r.child + " (todo)",
	} {
		if !strings.Contains(notices[0].Payload, want) {
			t.Fatalf("the architect's %s notice = %q, want it to say %q", workflow.AwaitingChildrenNoticeKind, notices[0].Payload, want)
		}
	}
	r.note("read back: one %s notice on %s's architect topic — %s", workflow.AwaitingChildrenNoticeKind, r.key, notices[0].Payload)

	topic := r.implementerTopic()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		state := r.d.state()
		root := state.Issues[r.key]
		if root.Phase != phase.AwaitingChildren || root.Slot != nil || slices.Contains(state.Admission.Active, r.key) || slices.Contains(state.Admission.Waiting, r.key) {
			t.Fatalf("%s is %s holding slot %s, admission.active %v, admission.waiting %v within %s of the wait, want awaiting_children with no slot and in neither list",
				r.key, root.Phase, slotOf(root), state.Admission.Active, state.Admission.Waiting, liveSettle)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if again := r.architectNotices(r.key, string(workflow.AwaitingChildrenNoticeKind)); len(again) != 1 {
		t.Fatalf("the architect took %d %s notices over %s, want the one", len(again), workflow.AwaitingChildrenNoticeKind, liveSettle)
	}
	if told := r.notices.acceptedOn(topic); len(told) != 0 {
		t.Fatalf("%s took %+v, want nothing: the implementer finished its phase itself", topic, told)
	}
	r.quoted(fmt.Sprintf("after %s", liveSettle))
	r.note("read back over %s: %s stayed in awaiting_children with no slot, one %s notice and nothing on %s",
		liveSettle, r.key, workflow.AwaitingChildrenNoticeKind, topic)
}

// Step 4. The child's pull request opens and merges, as GitHub's events say, and a person then
// closes the child, as Dispatch's event says. The admission pass of that event finds no open
// child under the root, which goes back to testing, the start it held, takes a slot and is out of
// admission.blocked; its tester, launched for that start, is given the task the root held, which
// now names the child that merged during the wait with its pull request, and which asks for no
// merge of the default branch (dispatch://INFRA-3320 R12).
func (r *parentWaitsLive) rootComesBack() {
	t := r.t
	childPullRequest := func(want record.PullRequestState) func(api.State) bool {
		return func(served api.State) bool {
			pr := served.Issues[r.child].PullRequest
			return pr != nil && pr.Number == r.childPR && pr.State == string(want)
		}
	}
	r.publishChildPullRequest("opened")
	r.waitForState(fmt.Sprintf("%s's pull request #%d recorded open", r.child, r.childPR), childPullRequest(record.PullRequestOpen))
	r.publishChildPullRequest("closed")
	r.waitForState(fmt.Sprintf("%s's pull request #%d recorded merged", r.child, r.childPR), childPullRequest(record.PullRequestMerged))
	r.note("read back: %s's pull request #%d recorded open, then merged", r.child, r.childPR)
	r.publishIssue(r.child, "done", r.key, false)
	state := r.waitForState(r.key+" back in testing with a slot", func(state api.State) bool {
		root := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Done && root.Phase == phase.Testing && root.Slot != nil
	})
	root := state.Issues[r.key]
	if blocked := blockedBy(state, r.key); blocked != nil {
		t.Fatalf("admission.blocked still names %s waiting on %v, want the wait over", r.key, blocked)
	}
	r.note("read back: %s done; %s in %s holding slot %s, out of admission.blocked", r.child, r.key, root.Phase, slotOf(root))
	tester := r.claimant(claim.RoleTester, "ses_tester")
	merged := fmt.Sprintf("These Dispatch children of %s merged during the wait: %s (pull request %s#%d).", r.key, r.child, liveRepo, r.childPR)
	prompt := tester.takeTask(merged)
	for _, unsaid := range []string{"merge the default branch", "full test round"} {
		if strings.Contains(prompt.Message, unsaid) {
			t.Fatalf("the tester was prompted %q, want no %q in it: the return asks for no forward merge", prompt.Message, unsaid)
		}
	}
	r.note("read back: the tester, registered on the launch the return made, was sent its start, which it took — %s", prompt.Message)
}

// publishChildPullRequest publishes GitHub's event of action on the child's pull request, from its
// issue branch into the default branch (publishPullRequest): "opened" records the pull request for
// the child, and "closed", carrying the merge commit, is its merge.
func (r *parentWaitsLive) publishChildPullRequest(action string) {
	r.t.Helper()
	event := livePullRequestEvent{action: action, number: r.childPR, issue: r.child, head: parentWaitsChildHead,
		base: parentWaitsBase, title: r.child, updated: time.Now().UTC()}
	if action == "closed" {
		event.merge = parentWaitsChildMerge
	}
	r.publishPullRequest(event, fmt.Sprintf("pr-%d-%s", r.childPR, action))
	r.note("drove GitHub's %s envelope of %s's pull request #%d, %s into %s at %s", action, r.child, r.childPR,
		claim.IssueBranch(r.child), parentWaitsBase, parentWaitsChildHead)
}
