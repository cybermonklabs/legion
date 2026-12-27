//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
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
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

//nolint:paralleltest // The template must outlive all child processes that borrow it.
func TestParentWaitsTemplate(t *testing.T) {
	script := os.Getenv("LEGION_E2E_PARENT_WAITS_SCRIPT")
	if script == "" {
		t.Skip("parent-waits.sh owns this fixture")
	}
	args := []string{script}
	if part := os.Getenv("LEGION_E2E_PARENT_WAITS_PART"); part != "" {
		args = append(args, part)
	}
	cmd := exec.CommandContext(t.Context(), "bash", args...)
	cmd.Env = append(os.Environ(), "LEGION_E2E_PARENT_WAITS_TEMPLATE="+testpg.PreparedName(t))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run parent waits cases: %v", err)
	}
}

const (
	parentWaitsBase       = "main"
	parentWaitsHead       = "pw1"
	parentWaitsChildHead  = "pw-child"
	parentWaitsChildMerge = "pw-child-merge"
)

type parentWaitsLive struct {
	liveIssueProof
	child   string
	childPR int
	imp     *liveClaimant
	arch    *liveSession
	seq     int64
}

//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its steps watch liveSettle's 3 s for what must not happen.
func TestParentWaitsLive(t *testing.T) {
	r := newParentWaitsLive(t)
	r.step("step1-a-root-in-implementing-holds-a-slot-and-its-implementer-is-registered", r.rootHoldsASlot)
	r.step("step2-a-released-child-moves-the-root-to-awaiting-children-and-its-worker-and-architect-are-told", r.releaseMovesTheRoot)
	r.step("step3-the-implementers-completion-of-the-ended-phase-is-refused", r.endedPhaseRefused)
	r.step("step4-the-childs-merge-and-done-take-the-root-back-to-implementing-naming-the-child", r.rootComesBack)
}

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

func (r *parentWaitsLive) seed() {
	r.t.Helper()
	r.seedGatedRoot(parentWaitsHead)
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer mid-launch serving run 1 and its architect mid-launch",
		r.key, r.number, parentWaitsHead, parentWaitsBase)
}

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
			"unmet_blockers": []string{}, "eligible": true,
		},
	})
	r.note("drove Dispatch's issue.updated envelope of %s: %s under %s, actor %s %s, sequence %d", key, status, parent, actor["kind"], actor["id"], r.seq)
}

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

func (r *parentWaitsLive) implementerTopic() string {
	return notify.RoleTopicPrefix + string(r.token(claim.RoleImplementer))
}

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
	if worker := root.Workers[claim.RoleImplementer].Claim; worker.InTurn == nil || !*worker.InTurn {
		t.Fatalf("%s's implementer is %s (inTurn %v), want working the turn it began", r.key, worker.State, worker.InTurn != nil && *worker.InTurn)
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

func (r *parentWaitsLive) releaseMovesTheRoot() {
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

	topic := r.implementerTopic()
	var told []listenerPublish
	testwait.Eventually(t, fmt.Sprintf("a message on %s's implementer's role topic %s after the release of %s", r.key, topic, r.child), func() bool {
		told = r.notices.acceptedOn(topic)
		return len(told) > 0
	})
	message := told[0].Message
	for _, want := range []string{
		r.key + ": the daemon ended your implementing phase, and the issue is in awaiting_children now",
		"A completion of implementing is refused (HANDOFF_NOT_CURRENT_PHASE).",
		"The daemon gives the issue its next task once its children are finished.",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("the implementer was told %q on %s, want it to say %q", message, topic, want)
		}
	}
	if want := r.child + " (todo)"; !strings.Contains(message, want) {
		t.Fatalf("the implementer was told %q on %s, want it to name %s at the todo the release wrote: a release that enters the child into the daemon's copy at its status before the write lets a pass in between name the child at that status", message, topic, r.child)
	}
	r.note("read back: a message on %s — %s", topic, message)

	state := r.waitForState(r.key+" in awaiting_children, blocked on "+r.child, func(state api.State) bool {
		return state.Issues[r.key].Phase == phase.AwaitingChildren && slices.Contains(blockedBy(state, r.key), r.child)
	})
	root := state.Issues[r.key]
	if root.Slot == nil || !slices.Contains(state.Admission.Active, r.key) || slices.Contains(state.Admission.Waiting, r.key) {
		t.Fatalf("%s holds slot %s, admission.active %v, admission.waiting %v; want it to keep its slot, in admission.active and not admission.waiting, while it waits on %s (R58)",
			r.key, slotOf(root), state.Admission.Active, state.Admission.Waiting, r.child)
	}
	if child := state.Issues[r.child]; child.Tree != r.key {
		t.Fatalf("%s is recorded in the tree of %q, want %s's", r.child, child.Tree, r.key)
	}
	r.note("read back: %s in %s, status %s, keeping slot %s, in admission.blocked waiting on %v and in admission.active %v, not in admission.waiting %v",
		r.key, root.Phase, root.Status, slotOf(root), blockedBy(state, r.key), state.Admission.Active, state.Admission.Waiting)

	notices := r.waitArchitectNotices(r.key, string(workflow.AwaitingChildrenNoticeKind), 1)
	for _, want := range []string{r.key + " is in awaiting_children, holding the start of implementing", r.child + " (todo)"} {
		if !strings.Contains(notices[0].Payload, want) {
			t.Fatalf("the architect's %s notice = %q, want it to say %q: a release that enters the child into the daemon's copy at its status before the write lets a pass in between name the child at that status",
				workflow.AwaitingChildrenNoticeKind, notices[0].Payload, want)
		}
	}
	r.note("read back: one %s notice on %s's architect topic — %s", workflow.AwaitingChildrenNoticeKind, r.key, notices[0].Payload)

	time.Sleep(liveSettle)
	if again := r.notices.acceptedOn(topic); len(again) != 1 {
		t.Fatalf("%s took %d messages over %s, want the one", topic, len(again), liveSettle)
	}
	if again := r.architectNotices(r.key, string(workflow.AwaitingChildrenNoticeKind)); len(again) != 1 {
		t.Fatalf("the architect took %d %s notices over %s, want the one", len(again), workflow.AwaitingChildrenNoticeKind, liveSettle)
	}
	if working := r.d.claim(r.imp.token); !claimHeldIn(working, supervise.StateWorking, nil) {
		t.Fatalf("the implementer's claim is %s (inTurn %t) after the move, want it still working the turn it began", working.State, working.InTurn)
	}
	r.note("read back over %s: one message on %s and one %s notice, no other, and the implementer's claim still working its turn",
		liveSettle, topic, workflow.AwaitingChildrenNoticeKind)
}

func (r *parentWaitsLive) endedPhaseRefused() {
	t := r.t
	status, failure := r.imp.complete("implemented the parent's own part", parentWaitsHead, "", r.imp.report("implement"))
	if status != http.StatusConflict || failure.Code != "HANDOFF_NOT_CURRENT_PHASE" {
		t.Fatalf("the implementer's completion of implementing at %s with its report = %d %s %s, want 409 HANDOFF_NOT_CURRENT_PHASE",
			parentWaitsHead, status, failure.Code, failure.Error)
	}
	r.note("drove the implementer's POST /legion/v1/handoff/complete at %s with its implement report: %d %s — %s",
		parentWaitsHead, status, failure.Code, failure.Error)
	r.imp.endTurn()
	r.note("drove the implementer's agent_end: its claim is idle")
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if root := r.issue(r.key); root.Phase != phase.AwaitingChildren || root.Slot == nil {
			t.Fatalf("%s is %s holding slot %s within %s of the refusal, want awaiting_children keeping its slot (R58)", r.key, root.Phase, slotOf(root), liveSettle)
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.quoted(fmt.Sprintf("after %s", liveSettle))
	r.note("read back over %s: %s stayed in awaiting_children on its slot", liveSettle, r.key)
}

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
	state := r.waitForState(r.key+" back in implementing with a slot and its implementer given the entry", func(state api.State) bool {
		root := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Done && root.Phase == phase.Implementing && root.Slot != nil &&
			root.PhaseEntry > 0 && root.GivenEntry == root.PhaseEntry
	})
	root := state.Issues[r.key]
	if blocked := blockedBy(state, r.key); blocked != nil {
		t.Fatalf("admission.blocked still names %s waiting on %v, want the wait over", r.key, blocked)
	}
	r.note("read back: %s done; %s in %s holding slot %s, out of admission.blocked, its implementer given entry %d",
		r.child, r.key, root.Phase, slotOf(root), root.GivenEntry)
	merged := fmt.Sprintf("These Dispatch children of %s merged during the wait: %s (pull request %s#%d).", r.key, r.child, liveRepo, r.childPR)
	prompt := r.imp.takeTask(merged)
	for _, unsaid := range []string{"merge the default branch", "full test round"} {
		if strings.Contains(prompt.Message, unsaid) {
			t.Fatalf("the implementer was prompted %q, want no %q in it: the return asks for no forward merge", prompt.Message, unsaid)
		}
	}
	r.note("read back: the implementer's connection was sent its start, which it took — %s", prompt.Message)
}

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
