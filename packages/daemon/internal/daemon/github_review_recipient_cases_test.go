package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestAReviewReachesTheRoleOfItsBranchsLaunchNotTheRoleItsNameSuggests names the branch after the
// reviewer role of another issue, whose holder is live, and expects the review at the holder of the
// role the launch assignment records for the branch, once across a replay.
func TestAReviewReachesTheRoleOfItsBranchsLaunchNotTheRoleItsNameSuggests(t *testing.T) {
	t.Parallel()
	r := newReviewCaseRig(t)
	named := mustClaimToken(t, "LEGION-211", claim.RoleReviewer)
	branch := string(named)
	worker, session := r.branchLaunch(branch)
	architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
	r.hold(worker, session)
	r.hold(named, "ses-named-reviewer")
	r.hold(architect, "ses-tree-architect")
	if strings.Contains(branch, string(worker)) || strings.Contains(branch, custodyTestIssue) {
		t.Fatalf("premise: the branch %q must name neither the assigned role %s nor its issue", branch, worker)
	}

	review := reviewCaseReview(7, 900, 701, branch)
	r.submit(custodyTestIssue, 4321, review)
	r.deliver(custodyTestIssue, 4321)
	r.deliver(custodyTestIssue, 4321)

	r.wantSends("after the review and its replay", reviewCaseSend{target: session, role: string(worker), text: review.Body})
	if looked := r.lookedUp(named); looked != 0 {
		t.Fatalf("the daemon asked Envoy %d times for the holder of %s, the role the branch's name suggests", looked, named)
	}
	if pending := r.pending(); pending != 0 {
		t.Fatalf("%d review notices stay queued after delivery, want none", pending)
	}
}

// TestAReviewReachesTheSessionThatHoldsItsBranchsRoleNow sends one review while the launch's own
// session holds the branch role and another after the role moved to a second live session. Each
// reaches the session that holds the branch role when it is sent, through that role, once across a
// replay: the earlier holder and the tree architect get nothing after the move.
func TestAReviewReachesTheSessionThatHoldsItsBranchsRoleNow(t *testing.T) {
	t.Parallel()
	r := newReviewCaseRig(t)
	const branch = "moved-holder-branch"
	worker, session := r.branchLaunch(branch)
	architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
	r.hold(worker, session)
	r.hold(architect, "ses-tree-architect")

	before := reviewCaseReview(7, 900, 711, branch)
	r.submit(custodyTestIssue, 4331, before)
	r.deliver(custodyTestIssue, 4331)
	toLaunch := reviewCaseSend{target: session, role: string(worker), text: before.Body}
	r.wantSends("while the launch's session holds the branch role", toLaunch)

	const moved = "ses-new-branch-holder"
	r.hold(worker, moved)
	after := reviewCaseReview(7, 900, 712, branch)
	r.submit(custodyTestIssue, 4332, after)
	r.deliver(custodyTestIssue, 4332)
	toHolder := reviewCaseSend{target: moved, role: string(worker), text: after.Body}
	r.wantSends("after the branch role moved to another live session", toLaunch, toHolder)

	for _, event := range []int64{4331, 4332} {
		r.deliver(custodyTestIssue, event)
	}
	r.wantSends("after each review's replay", toLaunch, toHolder)
	if pending := r.pending(); pending != 0 {
		t.Fatalf("%d review notices stay queued after delivery, want none", pending)
	}
}

// TestAReviewFirstSentToAnOldBranchHolderReachesTheNewHolderOnce pins a review to the launch's own
// session, which holds the branch role when the daemon looks, and moves the role to a second live
// session before Envoy stores the send. Envoy refuses the send: with holder_moved where the role
// moves while Envoy stores it, and as a send to a session that no longer holds the role where it
// moved before Envoy read the holder. Either way the daemon resolves the earlier send at the old
// holder and then sends the review once to the new holder through the branch role under a new key;
// a replay sends nothing more, and the tree architect gets nothing.
func TestAReviewFirstSentToAnOldBranchHolderReachesTheNewHolderOnce(t *testing.T) {
	t.Parallel()
	for _, whileStored := range []bool{true, false} {
		t.Run(fmt.Sprintf("while-stored=%t", whileStored), func(t *testing.T) {
			t.Parallel()
			r := newReviewCaseRig(t)
			const branch = "moved-during-send-branch"
			worker, session := r.branchLaunch(branch)
			architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
			r.hold(worker, session)
			r.hold(architect, "ses-tree-architect")
			const moved = "ses-new-branch-holder"
			r.moveOnSend(session, reviewCaseMove{role: worker, to: moved, whileStored: whileStored})

			review := reviewCaseReview(7, 900, 721, branch)
			r.submit(custodyTestIssue, 4341, review)
			r.deliver(custodyTestIssue, 4341)
			r.deliver(custodyTestIssue, 4341)

			r.wantSends("after the review and its replay", reviewCaseSend{target: moved, role: string(worker), text: review.Body})
			refused, resolved := r.unstored()
			if len(refused) != 1 || refused[0].target != session || refused[0].role != string(worker) {
				t.Fatalf("premise: sends Envoy refused = %+v, want the first send to the old holder %s", refused, session)
			}
			if sent := r.sent(); len(resolved) != 1 || resolved[0] != (reviewCaseResolution{target: session, key: refused[0].key}) ||
				sent[0].key == refused[0].key {
				t.Fatalf("resolutions = %+v and the new holder's key %q; want the old holder's send resolved once under its key %q and a new key",
					resolved, sent[0].key, refused[0].key)
			}
			if pending := r.pending(); pending != 0 {
				t.Fatalf("%d review notices stay queued after delivery, want none", pending)
			}
		})
	}
}

// TestAManagedChildsReviewWithNoBranchHolderFollowsTheCurrentArchitectAssignment gives a managed
// child a local architect other than the tree's and sends three reviews of the child's pull request
// with no branch holder. Each reaches the current holder of the role of the architect of the tree the
// child is in: while the daemon runs no architect of the child, even though a session holds the
// child's architect role in Envoy; while the daemon runs the child's own architect on a live session;
// and at the tree's new holder after the child's architect stops and the tree's architect role moves.
// The daemon never asks Envoy who holds the child's architect role.
func TestAManagedChildsReviewWithNoBranchHolderFollowsTheCurrentArchitectAssignment(t *testing.T) {
	t.Parallel()
	r := newReviewCaseRig(t)
	const child = "LEGION-210"
	root := custodyTestIssue
	putOutboxIssue(t, r.st.Pool(), r.runtime.records, record.Issue{Key: child, Repo: reviewCaseRepo, DefaultBranch: "main",
		GitHubRepo: reviewCaseRepo, Project: "LEGION", Tree: root, Parent: &root, Title: "Managed child",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	rootArchitect := mustClaimToken(t, root, claim.RoleArchitect)
	childArchitect := mustClaimToken(t, child, claim.RoleArchitect)
	r.snapshot(reviewCaseIssue(child, 8, 901))
	r.hold(childArchitect, "ses-local-architect")
	r.hold(rootArchitect, "ses-tree-architect")

	unassigned := reviewCaseReview(8, 901, 801, "managed-child-branch")
	r.submit(child, 5101, unassigned)
	r.deliver(child, 5101)
	toTree := reviewCaseSend{target: "ses-tree-architect", role: string(rootArchitect), text: unassigned.Body, fallback: true}
	r.wantSends("while the daemon runs no architect of the child", toTree)

	machine := r.runArchitect(childArchitect, child, "ses-child-architect")
	r.hold(childArchitect, "ses-child-architect")
	assigned := reviewCaseReview(8, 901, 802, "managed-child-branch")
	r.submit(child, 5102, assigned)
	r.deliver(child, 5102)
	toTreeAgain := reviewCaseSend{target: "ses-tree-architect", role: string(rootArchitect), text: assigned.Body, fallback: true}
	r.wantSends("while the daemon runs the child's own architect", toTree, toTreeAgain)

	r.endSession(childArchitect, machine, "ses-child-architect")
	r.hold(childArchitect, "ses-local-architect")
	r.hold(rootArchitect, "ses-moved-tree-architect")
	moved := reviewCaseReview(8, 901, 803, "managed-child-branch")
	r.submit(child, 5103, moved)
	r.deliver(child, 5103)
	toMoved := reviewCaseSend{target: "ses-moved-tree-architect", role: string(rootArchitect), text: moved.Body, fallback: true}
	r.wantSends("after the child's architect stopped and the tree's role moved", toTree, toTreeAgain, toMoved)

	for _, event := range []int64{5101, 5102, 5103} {
		r.deliver(child, event)
	}
	r.wantSends("after each review's replay", toTree, toTreeAgain, toMoved)
	if pending := r.pending(); pending != 0 {
		t.Fatalf("%d review notices stay queued after delivery, want none", pending)
	}
	if looked := r.lookedUp(childArchitect); looked != 0 {
		t.Fatalf("the daemon asked Envoy %d times for the holder of %s, the child's local architect", looked, childArchitect)
	}
}

// TestAReviewNobodyHoldsNeverReachesTheController holds the project controller's role live while
// neither the branch role nor the tree architect's role has a holder. The review waits for the tree
// architect and reaches it once it holds its role; the controller is never looked up or told, and no
// controller notice is queued.
func TestAReviewNobodyHoldsNeverReachesTheController(t *testing.T) {
	t.Parallel()
	r := newReviewCaseRig(t)
	architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(t, r.issues.sup, t.Context(), supervise.Claim{Token: architect, Project: r.issues.project,
		Tree: custodyTestIssue, Issue: custodyTestIssue, Role: claim.RoleArchitect, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	controller := claim.ControllerToken(r.issues.project)
	r.hold(controller, "ses-controller")
	r.snapshot(reviewCaseIssue(custodyTestIssue, 7, 900))

	review := reviewCaseReview(7, 900, 901, "unheld-branch")
	r.submit(custodyTestIssue, 6101, review)
	r.deliver(custodyTestIssue, 6101)
	r.deliver(custodyTestIssue, 6101)
	r.wantSends("while no session holds the tree architect's role")
	if pending := r.pending(); pending != 1 {
		t.Fatalf("%d review notices are queued while nobody holds the tree architect's role, want the one review owed", pending)
	}
	r.wantNoController(controller)

	r.hold(architect, "ses-tree-architect")
	r.drain()
	r.deliver(custodyTestIssue, 6101)
	r.wantSends("after the tree architect holds its role and the review's replay",
		reviewCaseSend{target: "ses-tree-architect", role: string(architect), text: review.Body, fallback: true})
	if pending := r.pending(); pending != 0 {
		t.Fatalf("%d review notices stay queued after delivery, want none", pending)
	}
	r.wantNoController(controller)
}

// TestAReviewForAnInactiveArchitectStartsItOnceAndReachesItInItsFirstTurn sends a review with no
// branch holder while the tree architect's session has ended. The first attempt queues one start of
// the architect; further attempts and replays queue no other. Once the started architect holds its
// role and is in its first turn, the review reaches it once.
func TestAReviewForAnInactiveArchitectStartsItOnceAndReachesItInItsFirstTurn(t *testing.T) {
	t.Parallel()
	r := newReviewCaseRig(t)
	architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
	machine := r.runArchitect(architect, custodyTestIssue, "ses-tree-architect")
	r.endSession(architect, machine, "ses-tree-architect")
	r.snapshot(reviewCaseIssue(custodyTestIssue, 7, 900))

	review := reviewCaseReview(7, 900, 951, "inactive-branch")
	r.submit(custodyTestIssue, 7101, review)
	r.deliver(custodyTestIssue, 7101)
	starts := architectStartsOf(t, r.st.Pool(), custodyTestIssue)
	want := workflow.SessionWakeRow(*readIssue(t, r.st.Pool(), custodyTestIssue), pods.WakeRoleMessage, string(architect))
	if len(starts) != 1 || starts[0].WakeKind != want.WakeKind || starts[0].WakeDetail != want.WakeDetail || starts[0].Task != want.Task {
		t.Fatalf("starts of the inactive architect after the review's first attempt = %+v, want one start of a role message's kind naming %s",
			starts, architect)
	}
	for range 2 {
		r.deliver(custodyTestIssue, 7101)
	}
	if again := architectStartsOf(t, r.st.Pool(), custodyTestIssue); len(again) != 1 {
		t.Fatalf("starts of the inactive architect after two more attempts and replays = %+v, want the first alone", again)
	}
	r.wantSends("before the started architect holds its role")
	if pending := r.pending(); pending != 1 {
		t.Fatalf("%d review notices are queued before the start, want the one review owed", pending)
	}

	r.start(architect, machine, "ses-tree-architect")
	if err := machine.Handle(t.Context(), supervise.StreamTurnStart{Claim: architect}); err != nil {
		t.Fatalf("start the architect's first turn: %v", err)
	}
	machine.Wait()
	if state := machine.View().State; state != supervise.StateWorking {
		t.Fatalf("premise: the started architect is %s, want it in its first turn", state)
	}
	r.hold(architect, "ses-tree-architect")
	r.drain()
	r.deliver(custodyTestIssue, 7101)
	r.wantSends("in the started architect's first turn and after the review's replay",
		reviewCaseSend{target: "ses-tree-architect", role: string(architect), text: review.Body, fallback: true})
	if again := architectStartsOf(t, r.st.Pool(), custodyTestIssue); len(again) != 1 {
		t.Fatalf("starts of the architect after delivery = %+v, want the first alone", again)
	}
	if pending := r.pending(); pending != 0 {
		t.Fatalf("%d review notices stay queued after delivery, want none", pending)
	}
}

const (
	reviewCaseRepo = "acme/widgets"
	reviewCaseHead = "cccccccccccccccccccccccccccccccccccccccc"
)

type reviewCaseSend struct {
	target, role, text, key string
	fallback                bool
}

type reviewCaseMove struct {
	role        claim.Token
	to          string
	whileStored bool
}

type reviewCaseResolution struct{ target, key string }

type reviewCaseRig struct {
	t       *testing.T
	st      *store.Store
	issues  *issueRig
	epoch   uint64
	runtime *workflowRuntime
	queue   *taskIssueQueue

	mu         sync.Mutex
	snapshots  map[string]dispatch.WorkflowSnapshot
	reviews    map[int64]wireevents.GitHubReviewSubmitted
	eventIssue map[int64]string
	holders    map[string]string
	lookups    map[string]int
	moves      map[string]reviewCaseMove
	stored     map[reviewCaseResolution]bool
	sends      []reviewCaseSend
	refused    []reviewCaseSend
	resolved   []reviewCaseResolution
}

func newReviewCaseRig(t *testing.T) *reviewCaseRig {
	t.Helper()
	st := taskCustodyTestStore(t)
	issues := newIssueRig(t)
	issues.sup.store, issues.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(t.Context(), issues.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	r := &reviewCaseRig{t: t, st: st, issues: issues, epoch: life.Epoch, snapshots: map[string]dispatch.WorkflowSnapshot{},
		reviews: map[int64]wireevents.GitHubReviewSubmitted{}, eventIssue: map[int64]string{},
		holders: map[string]string{}, lookups: map[string]int{}, moves: map[string]reviewCaseMove{},
		stored: map[reviewCaseResolution]bool{}}
	server := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
	publisher := notify.New(server.URL, "")
	r.runtime = &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
		projectID: issues.project, dispatchProject: "LEGION", log: quietLogger()}
	r.runtime.outbox = &outbox{pool: st.Pool(), records: r.runtime.records, dispatch: client, notices: publisher,
		reviewSender: publisher.SendReview, resolveReviewSend: publisher.ResolveReviewSend, supervisor: issues.sup,
		project: issues.project, dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(r.runtime, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	r.queue = queue
	return r
}

func (r *reviewCaseRig) serve(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	path := req.URL.Path
	if key, ok := strings.CutPrefix(path, "/api/v2/issues/"); ok {
		if issue, ok := strings.CutSuffix(key, "/workflow"); ok {
			r.mu.Lock()
			snapshot, found := r.snapshots[issue]
			r.mu.Unlock()
			if !found {
				r.t.Errorf("unexpected workflow read of %s", issue)
				http.NotFound(w, req)
				return
			}
			_ = json.NewEncoder(w).Encode(snapshot)
			return
		}
		if issue, ok := strings.CutSuffix(key, "/events"); ok {
			id, err := strconv.ParseInt(req.URL.Query().Get("ids"), 10, 64)
			r.mu.Lock()
			review, found := r.reviews[id]
			owner := r.eventIssue[id]
			r.mu.Unlock()
			if err != nil || !found || owner != issue {
				_, _ = io.WriteString(w, `{"items":[]}`)
				return
			}
			review.ScopedRead = true
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"id": id, "seq": 1, "issue_key": issue,
				"type": wireevents.GitHubReviewSubmittedEvent, "payload": review,
				"actor": map[string]string{"kind": "system", "id": wireevents.GitHubReviewIntakeActor}}}})
			return
		}
	}
	if role, ok := strings.CutPrefix(path, "/v1/roles/"); ok {
		r.mu.Lock()
		r.lookups[role]++
		session := r.holders[role]
		r.mu.Unlock()
		if session == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"the role is unclaimed","reason":"unclaimed"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"holder": session, "holder_state": "live"})
		return
	}
	if path == listenerwire.ResolveReviewSendPath {
		var got listenerwire.ResolveReviewSendRequest
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			r.t.Errorf("decode the review send resolution: %v", err)
		}
		asked := reviewCaseResolution{target: got.TargetSession, key: got.IdempotencyKey}
		r.mu.Lock()
		r.resolved = append(r.resolved, asked)
		accepted := r.stored[asked]
		r.mu.Unlock()
		_ = json.NewEncoder(w).Encode(listenerwire.ResolveReviewSendResponse{Accepted: &accepted})
		return
	}
	if path != listenerwire.ReviewSendPath {
		r.t.Errorf("unexpected request %s %s", req.Method, req.URL)
		http.NotFound(w, req)
		return
	}
	var got listenerwire.SendRequest
	if err := json.NewDecoder(req.Body).Decode(&got); err != nil || got.IdempotencyKey == "" || got.Role == "" || !got.ConnectedOnly ||
		got.Handoff == nil || *got.Handoff {
		r.t.Errorf("review send = %+v, %v; want a connected, live-only send through a role under a key", got, err)
	}
	sent := reviewCaseSend{target: got.TargetSession, role: got.Role, text: got.Message, key: got.IdempotencyKey}
	if got.Payload != nil {
		var notice record.Notice
		if err := json.Unmarshal([]byte(*got.Payload), &notice); err != nil {
			r.t.Error(err)
		}
		sent.text, sent.fallback = notice.Reason, true
	}
	r.mu.Lock()
	move, moving := r.moves[got.TargetSession]
	if moving {
		delete(r.moves, got.TargetSession)
		r.holders[string(move.role)] = move.to
	}
	if r.holders[got.Role] != got.TargetSession {
		r.refused = append(r.refused, sent)
		r.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		if moving && move.whileStored {
			_ = json.NewEncoder(w).Encode(listenerwire.EdgeRefusal{Error: "the role's holder changed before the review was stored",
				Reason: listenerwire.ReviewSendHolderMoved})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf(
			"the session no longer holds role %s, and a send that asks for a running session keeps nothing", got.Role)})
		return
	}
	r.sends = append(r.sends, sent)
	r.stored[reviewCaseResolution{target: got.TargetSession, key: got.IdempotencyKey}] = true
	r.mu.Unlock()
	_ = json.NewEncoder(w).Encode(listenerwire.ReviewSendResponse{Recipient: got.TargetSession, EventID: "evt-" + got.IdempotencyKey,
		IdempotencyKey: got.IdempotencyKey})
}

func (r *reviewCaseRig) hold(role claim.Token, session string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if session == "" {
		delete(r.holders, string(role))
		return
	}
	r.holders[string(role)] = session
}

func (r *reviewCaseRig) moveOnSend(from string, move reviewCaseMove) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moves[from] = move
}

func (r *reviewCaseRig) snapshot(snapshot dispatch.WorkflowSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshots[snapshot.Issue] = snapshot
}

func (r *reviewCaseRig) submit(issue string, event int64, review wireevents.GitHubReviewSubmitted) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reviews[event], r.eventIssue[event] = review, issue
}

func (r *reviewCaseRig) lookedUp(role claim.Token) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lookups[string(role)]
}

func (r *reviewCaseRig) sent() []reviewCaseSend {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sends)
}

func (r *reviewCaseRig) unstored() ([]reviewCaseSend, []reviewCaseResolution) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.refused), slices.Clone(r.resolved)
}

func reviewCaseIssue(issue string, number int, pull int64) dispatch.WorkflowSnapshot {
	return dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 1, Status: "in_progress", Open: true, Labeled: true,
		Repository: new(reviewCaseRepo), PullRequests: []dispatch.WorkflowPull{{Repository: reviewCaseRepo, Number: number,
			RepositoryID: 800, PullID: pull, Head: reviewCaseHead, State: "open"}}}
}

func reviewCaseReview(number int, pull, id int64, branch string) wireevents.GitHubReviewSubmitted {
	return wireevents.GitHubReviewSubmitted{Repo: reviewCaseRepo, Number: number, RepositoryID: 800, PullID: pull, Branch: branch,
		ReviewID: id, Author: "octocat", State: "COMMENTED", Body: fmt.Sprintf("Review %d asks for one more case.", id),
		ReviewedCommit: reviewCaseHead, WebhookHead: reviewCaseHead, CurrentHead: reviewCaseHead,
		SubmittedAt: time.Date(2026, 9, 3, 12, 3, 0, 0, time.UTC), DeliveryID: fmt.Sprintf("review-%d", id)}
}

func (r *reviewCaseRig) branchLaunch(branch string) (claim.Token, string) {
	r.t.Helper()
	t, ctx := r.t, r.t.Context()
	worker, machine, _ := readyExecutionWorker(t, r.issues, r.epoch, "review-branch-worker")
	session := machine.Claim().Session
	take, err := r.st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	launch, err := r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
		take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskLaunchBranch(ctx, launch, branch); err != nil {
		t.Fatal(err)
	}
	if err := r.st.BindTaskProcess(ctx, launch, machine.Claim().Generation); err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskSession(ctx, launch, session); err != nil {
		t.Fatal(err)
	}
	snapshot := reviewCaseIssue(custodyTestIssue, 7, 900)
	snapshot.PullRequests = nil
	snapshot.PlanTask = &dispatch.WorkflowTaskSlot{Key: "@plan", Attempt: "team-plan", TeamRun: take.TeamRun}
	snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: "build", Key: "build", Role: "implementer", TeamRun: take.TeamRun, Attempt: custodyTestAttempt}}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Task: "build", TaskKey: "build", Current: true,
		TeamProject: "LEGION", TeamIssue: custodyTestIssue, TeamRun: take.TeamRun,
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Type: "implementation"},
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: session, BindingID: launch.BindingID,
			Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: reviewCaseRepo}}}},
		{ID: "team-plan", TaskKey: "@plan", TeamProject: "LEGION", TeamRun: take.TeamRun, Current: true}}
	r.snapshot(snapshot)
	return worker, session
}

func (r *reviewCaseRig) runArchitect(token claim.Token, issue, session string) *supervise.Machine {
	r.t.Helper()
	machine, _, err := createPinnedForTest(r.t, r.issues.sup, r.t.Context(), supervise.Claim{Token: token, Project: r.issues.project,
		Tree: custodyTestIssue, Issue: issue, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		r.t.Fatal(err)
	}
	r.start(token, machine, session)
	return machine
}

func (r *reviewCaseRig) start(token claim.Token, machine *supervise.Machine, session string) {
	r.t.Helper()
	ctx := r.t.Context()
	r.issues.conns.Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		r.t.Fatalf("spawn %s: %v", token, err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session,
			SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
	machine.Wait()
	if held := machine.View(); held.Session != session || !holdsRole(held) || record.SessionEnded(held.State, held.Session) {
		r.t.Fatalf("premise: %s is %s on session %q, want it running on %s", token, held.State, held.Session, session)
	}
}

func (r *reviewCaseRig) endSession(token claim.Token, machine *supervise.Machine, session string) {
	r.t.Helper()
	exit := supervise.RequestExit{Claim: token, Generation: machine.Claim().Generation, Session: session, Reason: "the agent ended its session"}
	if err := machine.Handle(r.t.Context(), exit); err != nil {
		r.t.Fatalf("end the session of %s: %v", token, err)
	}
	machine.Wait()
	if held := machine.View(); held.State != supervise.StateQueued || held.Session != session || held.Locator != nil {
		r.t.Fatalf("premise: %s after its exit is %s on session %q with process %+v; want it queued on %s with no process",
			token, held.State, held.Session, held.Locator, session)
	}
}

func (r *reviewCaseRig) deliver(issue string, event int64) {
	r.t.Helper()
	hint := intake.IssueHint{Issue: issue, Revision: 1, Event: event, Kind: wireevents.GitHubReviewSubmittedEvent}
	if err := r.queue.reconcile(r.t.Context(), hint); err != nil {
		r.t.Fatalf("reconcile review event %d of %s: %v", event, issue, err)
	}
	r.drain()
}

func (r *reviewCaseRig) drain() {
	r.t.Helper()
	ctx := r.t.Context()
	rows, err := r.st.Pool().Query(ctx, `update outbox set next_at = now() where kind = $1 returning issue`, record.OutboxKindGitHubReviewNotice)
	if err != nil {
		r.t.Fatal(err)
	}
	var issues []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			r.t.Fatal(err)
		}
		issues = append(issues, issue)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(issues)
	for _, issue := range slices.Compact(issues) {
		r.runtime.outbox.drain(ctx, issue, []record.OutboxKind{record.OutboxKindGitHubReviewNotice})
	}
}

func (r *reviewCaseRig) pending() int {
	r.t.Helper()
	var pending int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1`,
		record.OutboxKindGitHubReviewNotice).Scan(&pending); err != nil {
		r.t.Fatal(err)
	}
	return pending
}

func (r *reviewCaseRig) wantSends(when string, want ...reviewCaseSend) {
	r.t.Helper()
	got := r.sent()
	matches := len(got) == len(want)
	for i := 0; matches && i < len(want); i++ {
		matches = got[i].target == want[i].target && got[i].role == want[i].role && got[i].fallback == want[i].fallback &&
			strings.Contains(got[i].text, want[i].text)
	}
	if !matches {
		r.t.Fatalf("review sends %s = %+v, want %+v", when, got, want)
	}
	for _, sent := range got {
		for _, part := range []string{"octocat", "COMMENTED", reviewCaseHead, reviewCaseRepo} {
			if !strings.Contains(sent.text, part) {
				r.t.Errorf("the notice to %s lacks %q: %s", sent.target, part, sent.text)
			}
		}
		if strings.Contains(sent.text, "superseded") {
			r.t.Errorf("the notice to %s marks the current head superseded: %s", sent.target, sent.text)
		}
	}
}

func (r *reviewCaseRig) wantNoController(controller claim.Token) {
	r.t.Helper()
	if looked := r.lookedUp(controller); looked != 0 {
		r.t.Fatalf("the daemon asked Envoy %d times for the holder of the controller's role %s", looked, controller)
	}
	for _, sent := range r.sent() {
		if sent.target == "ses-controller" || sent.role == string(controller) {
			r.t.Fatalf("the review reached the controller: %+v", sent)
		}
	}
	var notices int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1`,
		string(record.OutboxKindControllerNotice)).Scan(&notices); err != nil {
		r.t.Fatal(err)
	}
	if notices != 0 {
		r.t.Fatalf("%d controller notices are queued for a review, want none", notices)
	}
}
