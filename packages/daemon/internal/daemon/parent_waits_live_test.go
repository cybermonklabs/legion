//go:build e2e

// The released-child proof runs the real daemon over PostgreSQL and NATS. The architect releases
// a child while the default task is implementing. The worker completes its step; its next start
// waits without a slot. When the child merges and closes, the tester takes the returned task,
// which names the child's merged pull request.
package daemon

import (
	"bytes"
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

// TestParentWaitsLive drives a released child's wait and return through the worker and event routes.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its steps watch liveSettle's 3 s for what must not happen.
func TestParentWaitsLive(t *testing.T) {
	r := newParentWaitsLive(t)
	r.step("step1-a-root-in-implementing-holds-a-slot-and-its-implementer-is-registered", r.rootHoldsASlot)
	r.step("step2-a-released-child-holds-the-parents-next-start-and-the-architect-is-told", r.releaseHoldsNextStart)
	r.step("step3-the-childs-merge-and-done-start-the-held-testing-step-naming-the-child", r.rootComesBack)
}

// newParentWaitsLive boots the daemon over the script's broker once seed has recorded the root as
// seedGatedRoot records it, with its design gate approved and its architect's claim mid-launch too.
// Before the boot it files the child on the Dispatch stand-in alone, unlabelled in backlog under
// the root, as an architect files a child it has not released: the board lists nothing at boot,
// so the daemon has neither a record nor a mirror row of the child until its release.
func newParentWaitsLive(t *testing.T) *parentWaitsLive {
	t.Helper()
	r := &parentWaitsLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/parent-waits.sh", parentWaitsBase, "the parent whose child goes first")}
	r.child, r.childPR, r.seq = r.cfg.Project+"-2", r.number+1, 1
	r.serveGitHub(&liveGitHub{sha: parentWaitsHead})
	r.seed()
	r.board.place(r.child, "backlog", r.key, false)
	r.note("seeded: %s on the Dispatch stand-in alone, backlog under %s, unlabelled", r.child, r.key)
	r.boot(nil)
	return r
}

// seed records the root through seedGatedRoot on an open pull request at parentWaitsHead, with its
// implementer's and architect's unfinished launches, which the daemon relaunches.
// seed places no child: each run's constructor seeds the child its case needs.
func (r *parentWaitsLive) seed() {
	r.t.Helper()
	r.seedGatedRoot(parentWaitsHead)
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer mid-launch serving run 1 and its architect mid-launch",
		r.key, r.number, parentWaitsHead, parentWaitsBase)
}

// publishIssue publishes Dispatch's own issue.updated event of key at status under parent, which
// the daemon's consumer reads as it reads any issue event: the echo of the daemon's own write
// (daemon true, the daemon's session its actor) or a person's move (daemon false). The board moves
// with it, as Dispatch's board moves, and stores the event (publishDispatch), and each event
// carries the next sequence.
func (r *parentWaitsLive) publishIssue(key, status, parent string, daemon bool) {
	r.t.Helper()
	r.board.place(key, status, parent, false)
	r.seq++
	actor := map[string]string{"kind": "user", "id": "operator"}
	if daemon {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)}
	}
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
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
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

// Step 1. The root is implementing and holds a slot of the cap; its implementer's relaunched
// claim is registered and ready, and works a turn of its own, the phase under way; its architect's
// is registered and ready too, which is the session that releases the child in step 2.
func (r *parentWaitsLive) rootHoldsASlot() {
	t := r.t
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.note("the architect is registered and ready on the launch this boot made for the claim the fixture left mid-launch")
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.takeTask("")
	r.note("the implementer took its implementing task")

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

// The child enters the tree while its parent is implementing. Only the completion can put the
// default task into its wait.
func (r *parentWaitsLive) releaseHoldsNextStart() {
	t := r.t
	status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: r.arch.grant(), Issues: []string{r.child}}, false)
	if status != http.StatusOK {
		t.Fatalf("release_children of %s = %d %s, want 200", r.child, status, body)
	}
	r.note("drove POST /legion/v1/waves/release {%s} by %s's architect: %d %s", r.child, r.key, status, bytes.TrimSpace(body))
	if !r.board.wrote(r.child, "todo") {
		t.Fatalf("the Dispatch stand-in took writes %+v, want the release's todo for %s", r.board.writes(), r.child)
	}
	r.note("read back: the Dispatch stand-in took the release's status write of %s to todo", r.child)
	r.publishIssue(r.child, "todo", r.key, true)
	r.waitForState("the released child recorded and its parent still implementing", func(state api.State) bool {
		child, root := state.Issues[r.child], state.Issues[r.key]
		return child.Tree == r.key && root.Phase == phase.Implementing && root.Slot != nil
	})
	r.completeImplementation()
	r.imp.endTurn()

	state := r.waitForState(r.key+" in awaiting_children, blocked on "+r.child, func(state api.State) bool {
		return state.Issues[r.key].Phase == phase.AwaitingChildren && slices.Contains(blockedBy(state, r.key), r.child)
	})
	root := state.Issues[r.key]
	if root.Slot != nil || slices.Contains(state.Admission.Active, r.key) || slices.Contains(state.Admission.Waiting, r.key) {
		t.Fatalf("%s holds slot %s, admission.active %v, admission.waiting %v; want no slot and in neither list while it waits on %s",
			r.key, slotOf(root), state.Admission.Active, state.Admission.Waiting, r.child)
	}
	if child := state.Issues[r.child]; child.Tree != r.key {
		t.Fatalf("%s is recorded in the tree of %q, want %s's", r.child, child.Tree, r.key)
	}
	r.note("read back: %s in %s, status %s, no slot, in admission.blocked waiting on %v, in neither admission.active %v nor admission.waiting %v",
		r.key, root.Phase, root.Status, blockedBy(state, r.key), state.Admission.Active, state.Admission.Waiting)

	notices := r.waitArchitectNotices(r.key, string(workflow.AwaitingChildrenNoticeKind), 1)
	for _, want := range []string{r.key + " is in awaiting_children, holding the start of testing", r.child} {
		if !strings.Contains(notices[0].Payload, want) {
			t.Fatalf("the architect's %s notice = %q, want it to say %q", workflow.AwaitingChildrenNoticeKind, notices[0].Payload, want)
		}
	}
	r.note("read back: one %s notice on %s's architect topic — %s", workflow.AwaitingChildrenNoticeKind, r.key, notices[0].Payload)

	time.Sleep(liveSettle)
	if again := r.architectNotices(r.key, string(workflow.AwaitingChildrenNoticeKind)); len(again) != 1 {
		t.Fatalf("the architect took %d %s notices over %s, want the one", len(again), workflow.AwaitingChildrenNoticeKind, liveSettle)
	}
}

func (r *parentWaitsLive) completeImplementation() {
	r.t.Helper()
	if status, failure := r.imp.complete("implemented the parent's own part", parentWaitsHead, "", r.imp.report("implement")); status != http.StatusOK {
		r.t.Fatalf("complete the parent's implementing task: %d %s %s", status, failure.Code, failure.Error)
	}
}

// The child merges and closes. The tester's returned start names that merged pull request.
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
	state := r.waitForState(r.key+" in testing with a slot", func(state api.State) bool {
		root := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Done && root.Phase == phase.Testing && root.Slot != nil &&
			root.PhaseEntry > 0
	})
	root := state.Issues[r.key]
	if blocked := blockedBy(state, r.key); blocked != nil {
		t.Fatalf("admission.blocked still names %s waiting on %v, want the wait over", r.key, blocked)
	}
	r.note("read back: %s done; %s in %s holding slot %s, out of admission.blocked",
		r.child, r.key, root.Phase, slotOf(root))
	merged := fmt.Sprintf("These Dispatch children of %s merged during the wait: %s (pull request %s#%d).", r.key, r.child, liveRepo, r.childPR)
	tester := r.claimant(claim.RoleTester, "ses_tester")
	prompt := tester.takeTask(merged)
	if strings.Contains(prompt.Message, "merge the default branch") {
		t.Fatalf("the tester was prompted %q, want no request to merge the default branch", prompt.Message)
	}
	r.note("the tester took the returned task: %s", prompt.Message)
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
