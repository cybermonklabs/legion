//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestParentWaitsTemplate(t *testing.T) {
	t.Parallel()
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
	parentWaitsEntry      = 1
)

type parentWaitsLive struct {
	liveIssueProof
	child   string
	childPR int
	imp     *liveClaimant
	arch    *liveSession
	seq     int64
	waiter  string
	waiting string
}

// TestParentWaitsOnTheOlderWireLive keeps the phase-era scenario on the older wire: Dispatch serves the
// root a plan whose tasks name no role, as it serves an imported plan. Under R20 and R31 a conversion
// invents no wait from a missing role and keeps a wait that already stands. The architect's release
// of a child that no task binds leaves the implementing root in its slot, with its implementer still
// working its turn, and a second root that already waits on its open child keeps that wait.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share.
func TestParentWaitsOnTheOlderWireLive(t *testing.T) {
	r := newParentWaitsLive(t)
	r.step("step1-a-root-in-implementing-on-a-positional-plan-holds-a-slot-and-its-implementer-is-registered", func() {
		r.servedPositionalPlan()
		r.rootHoldsASlot()
	})
	r.step("step2-a-released-child-leaves-the-root-implementing-in-its-slot", r.releaseKeepsTheRoot)
	r.step("step3-a-wait-that-stood-before-the-conversion-still-stands", r.standingWaitKept)
}

func newParentWaitsLive(t *testing.T) *parentWaitsLive {
	t.Helper()
	r := &parentWaitsLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/parent-waits.sh", parentWaitsBase, "the parent whose child goes first")}
	r.child, r.childPR, r.seq = r.cfg.Project+"-2", r.number+1, 1
	r.serveGitHub(&liveGitHub{sha: parentWaitsHead})
	r.seed()
	r.board.place(r.child, "backlog", r.key, false)
	r.note("seeded: %s on the Dispatch stand-in alone, backlog under %s, unlabelled", r.child, r.key)
	r.waiter, r.waiting = r.cfg.Project+"-3", r.cfg.Project+"-4"
	r.seedStandingWait()
	recordOutboxWrites(t, r.st.Pool())
	r.boot(nil)
	return r
}

func (r *parentWaitsLive) seedStandingWait() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.board.show(r.waiter, "in_progress")
	r.board.place(r.waiting, "in_progress", r.waiter, true)
	since := time.Now().UTC().Truncate(time.Microsecond)
	r.write("the root that waits on its open child", func(tx pgx.Tx) error {
		for key, parent := range map[string]string{r.waiter: "", r.waiting: r.waiter} {
			if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: r.cfg.Project, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(parent)}); err != nil {
				return err
			}
		}
		waiter := record.Issue{
			Key: r.waiter, Repo: liveRepo, DefaultBranch: parentWaitsBase, GitHubRepo: liveRepo, Tree: r.waiter, Project: r.cfg.Project,
			Title: "the parent that waits on its child", Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V",
			LastDispatchSeq: 1, HandedOver: true, ReleasedForWaitAt: &since,
		}
		waiter.SetChildrenWait(&record.ChildrenWait{Start: phase.Implementing,
			Task:   "Continue " + r.waiter + ". Issue: " + r.waiter + ". Phase: implementing.",
			Reason: "The admission pass stopped the implementing phase while its Dispatch child was open.",
			Since:  since, Children: []string{r.waiting}})
		_, err := seedIssueAt(ctx, tx, r.records, waiter, phase.AwaitingChildren)
		return err
	})
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.waiter, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.waiter, err)
	}
	r.note("seeded: %s in awaiting_children since %s on its open child %s, released from its slot for the wait, as the earlier daemon left it",
		r.waiter, since.Format(time.RFC3339), r.waiting)
}

func (r *parentWaitsLive) servedPositionalPlan() {
	t := r.t
	t.Helper()
	answer, err := http.Get(r.board.url + "/api/v2/issues/" + r.key + "/workflow")
	if err != nil {
		t.Fatalf("read the workflow the Dispatch stand-in serves for %s: %v", r.key, err)
	}
	defer answer.Body.Close()
	var served dispatch.WorkflowSnapshot
	if err := json.NewDecoder(answer.Body).Decode(&served); err != nil || answer.StatusCode != http.StatusOK {
		t.Fatalf("the workflow of %s = %d (%v), want 200 with a snapshot", r.key, answer.StatusCode, err)
	}
	if served.Plan == nil || !served.PositionalPlan() {
		t.Fatalf("the stand-in serves %s the plan %+v, want a plan whose tasks name no role: this case runs on the older wire", r.key, served.Plan)
	}
	plan, _ := json.Marshal(served.Plan)
	r.note("read back: the Dispatch stand-in serves %s the positional plan %s at revision %d (PositionalPlan %t)",
		r.key, plan, served.Revision, served.PositionalPlan())
}

func (r *parentWaitsLive) seed() {
	r.t.Helper()
	r.seedGatedRoot(parentWaitsHead, parentWaitsEntry)
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer mid-launch serving run 1 on its entry %d of implementing, and its architect mid-launch",
		r.key, r.number, parentWaitsHead, parentWaitsBase, parentWaitsEntry)
}

func (r *parentWaitsLive) publishIssue(key, status, parent string, daemon bool) {
	r.t.Helper()
	actor := map[string]string{"kind": "user", "id": "operator"}
	if daemon {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)}
	}
	r.publishIssueBy(key, status, parent, actor)
}

func (r *parentWaitsLive) publishIssueBy(key, status, parent string, actor map[string]string) {
	r.t.Helper()
	r.board.place(key, status, parent, false)
	r.seq++
	payload := map[string]any{
		"key": key, "status": status, "title": key, "parent": parent, "rank": "M",
		"labels": liveDispatchLabels(false), "last_seq": r.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		"changed": []string{"status"},
	}
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": r.seq, "type": "issue.updated",
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": payload,
	})
	r.note("drove Dispatch's issue.updated envelope of %s: %s under %s, actor %s %s, sequence %d", key, status, parent, actor["kind"], actor["id"], r.seq)
}

func (r *parentWaitsLive) quoted(what string) api.State {
	t := r.t
	t.Helper()
	body := r.d.stateBody()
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

func (r *parentWaitsLive) releaseKeepsTheRoot() {
	t := r.t
	r.publishIssueBy(r.child, "todo", r.key, map[string]string{"kind": "session", "id": r.arch.session})
	r.waitForState(r.child+" recorded in the tree of "+r.key, func(state api.State) bool {
		child, recorded := state.Issues[r.child]
		return recorded && child.Tree == r.key
	})
	var broken string
	if testwait.Holds(time.Second, 100*time.Millisecond, func() bool {
		state := r.d.state()
		root := state.Issues[r.key]
		working := r.d.claim(r.imp.token)
		held := slices.ContainsFunc(state.Admission.Held, func(issue api.HeldIssue) bool { return issue.Issue == r.key })
		switch {
		case root.Phase != phase.Implementing || root.Slot == nil || !slices.Contains(state.Admission.Active, r.key):
			broken = fmt.Sprintf("%s is %s holding slot %s, admission.active %v; want it implementing in its slot: no task binds %s, so nothing waits on it",
				r.key, root.Phase, slotOf(root), state.Admission.Active, r.child)
		case held:
			broken = fmt.Sprintf("admission holds %s after the release of %s", r.key, r.child)
		case !claimHeldIn(working, supervise.StateWorking, nil):
			broken = fmt.Sprintf("the implementer's claim is %s (inTurn %v) after the release, want it still working the turn it began", working.State, working.InTurn)
		case outboxWrites(t, r.st.Pool(), r.key, record.OutboxKindPhaseEnded) != 0 ||
			len(writtenNotices(t, r.st.Pool(), r.key, workflow.AwaitingChildrenNoticeKind)) != 0:
			broken = fmt.Sprintf("the daemon queued a phase end or an %s notice for %s after the release of %s", workflow.AwaitingChildrenNoticeKind, r.key, r.child)
		}
		return broken != ""
	}) {
		r.quoted("the state when the root was moved")
		t.Fatal(broken)
	}
	r.quoted("1s after " + r.child + " was recorded")
	r.note("read back over 1s: %s implementing in its slot with its implementer working its turn, not held or blocked, and no phase end or %s notice queued",
		r.key, workflow.AwaitingChildrenNoticeKind)
}

func (r *parentWaitsLive) standingWaitKept() {
	t := r.t
	waiter := r.recorded(r.waiter)
	if waiter.Phase != phase.AwaitingChildren || !waiter.WaitsOnChildren() || !slices.Equal(waiter.ChildrenWait.Children, []string{r.waiting}) {
		t.Fatalf("%s stands at %s with wait %+v, want the awaiting_children wait on %s it had before the conversion",
			r.waiter, waiter.Phase, waiter.ChildrenWait, r.waiting)
	}
	r.note("read back: %s still in awaiting_children on %s since %s", r.waiter, r.waiting, waiter.ChildrenWait.Since.Format(time.RFC3339))
}

func (r *parentWaitsLive) recorded(key string) record.Issue {
	r.t.Helper()
	var issue *record.Issue
	r.write("a read of "+key, func(tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(context.Background(), tx, key)
		return err
	})
	if issue == nil {
		r.t.Fatalf("the store holds no record of %s", key)
	}
	return *issue
}
