//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	heldMergeCloseBase      = "main"
	heldMergeCloseHead      = "hmc-root"
	heldMergeCloseArchitect = "ses_architect"
	heldMergeCloseRank      = "U"
	heldMergeCloseWait      = time.Minute
	heldMergeClosePoll      = 50 * time.Millisecond
	heldMergeCloseReason    = "Closed at its architect's request: the work landed in its merge."
	heldMergeCloseBlocked   = "Check c-tests has not passed at the merge commit."
)

type heldMergeCloseLive struct {
	liveIssueProof
	architect                            *liveSession
	entry, asked, refused, echoes, alone *heldMergeChild
	running                              *heldMergeChild
	at                                   string
}

type heldMergeChild struct {
	key         string
	number      int
	head, merge string
	seq         int64
}

//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its subtests watch liveSettle's 3 s for what must not happen.
func TestHeldMergeCloseLive(t *testing.T) {
	r := newHeldMergeCloseLive(t)
	r.run("a-the-done-takes-the-held-merged-child-out-at-done", r.doneTakesItOutAtDone)
	r.run("b-close-root-asks-one-verified-close-and-the-child-leaves-on-dispatchs-event", r.closeRootAsksDispatch)
	r.run("c-a-refused-close-is-asked-once-and-leaves-the-child-held", r.refusedCloseLeavesItHeld)
	r.run("e-dispatchs-echo-of-the-close-leaves-it-done", r.echoOfTheCloseLeavesItDone)
	r.run("d-a-merge-with-no-done-leaves-the-held-child-held", r.mergeAloneLeavesItHeld)
	r.run("f-the-done-on-a-merged-running-child-takes-it-out-too", r.doneOnARunningChildTakesItOut)
}

func newHeldMergeCloseLive(t *testing.T) *heldMergeCloseLive {
	t.Helper()
	r := &heldMergeCloseLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/held-merge-close.sh", heldMergeCloseBase,
		"the root whose children merge before their architect closes them")}
	child := func(n int, scenario string) *heldMergeChild {
		return &heldMergeChild{key: fmt.Sprintf("%s-%d", r.cfg.Project, n), number: r.number + n - 1,
			head: "hmc-" + scenario + "-head", merge: "hmc-" + scenario + "-merge", seq: 1}
	}
	r.entry, r.asked, r.refused = child(2, "a"), child(3, "b"), child(4, "c")
	r.echoes, r.alone, r.running = child(5, "e"), child(6, "d"), child(7, "f")
	project := r.cfg.Projects[r.cfg.Project]
	project.ProductionCheck = ""
	r.cfg.Projects[r.cfg.Project] = project
	r.serveGitHub(&liveGitHub{sha: heldMergeCloseHead})
	r.seed()
	r.boot(nil)
	r.architect = r.register(claim.RoleArchitect, heldMergeCloseArchitect)
	r.architect.ready()
	r.note("the root's architect is registered and ready as session %s on the launch this boot made for the claim the fixture left mid-launch",
		r.architect.session)
	r.awaitBootFact()
	return r
}

func (r *heldMergeCloseLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.seedGatedRoot(heldMergeCloseHead)
	for _, c := range []*heldMergeChild{r.entry, r.asked, r.refused, r.echoes, r.alone} {
		r.board.place(c.key, "todo", r.key, true)
		r.write("the held child "+c.key+" and its plan", func(tx pgx.Tx) error {
			child := r.child(c, phase.Held, "todo")
			if err := recordtest.WriteIssue(ctx, tx, r.records, child); err != nil {
				return err
			}
			if err := r.seedPlan(ctx, tx, c, record.TaskStopped, record.TaskPlace{}); err != nil {
				return err
			}
			_, err := seedIssueAt(ctx, tx, r.records, child, phase.Held)
			return err
		})
	}
	running := r.running
	r.board.place(running.key, "in_progress", r.key, true)
	r.write("the running child "+running.key+", its plan and its slot", func(tx pgx.Tx) error {
		child := r.child(running, phase.Implementing, "in_progress")
		if err := recordtest.WriteIssue(ctx, tx, r.records, child); err != nil {
			return err
		}
		if err := r.seedPlan(ctx, tx, running, record.TaskWaiting, record.TaskPlace{}); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, r.records, child, phase.Implementing); err != nil {
			return err
		}
		return r.admit(ctx, tx, running.key)
	})
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: r.childToken(running, claim.RoleImplementer), Project: r.project, Tree: r.key, Issue: running.key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the unfinished launch of %s's implementer: %v", running.key, err)
	}
	for _, c := range r.children() {
		for _, role := range claim.Roles {
			writePrompt(t, r.cfg, r.childToken(c, role))
		}
	}
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer and its architect mid-launch",
		r.key, r.number, heldMergeCloseHead, r.base)
	r.note("seeded: %s, %s, %s, %s and %s held from admitted for their stopped task at todo under %s, and %s implementing under it with a slot, task a running at step 1",
		r.entry.key, r.asked.key, r.refused.key, r.echoes.key, r.alone.key, r.key, running.key)
}

func (r *heldMergeCloseLive) children() []*heldMergeChild {
	return []*heldMergeChild{r.entry, r.asked, r.refused, r.echoes, r.alone, r.running}
}

func (r *heldMergeCloseLive) child(c *heldMergeChild, ph phase.Phase, status string) record.Issue {
	parent := r.key
	issue := record.Issue{
		Key: c.key, Repo: liveRepo, DefaultBranch: r.base, GitHubRepo: liveRepo, Tree: r.key, Parent: &parent, Project: r.cfg.Project,
		Title: c.key, Phase: ph, Generation: 1, Status: status, DispatchStatus: status, Rank: heldMergeCloseRank, LastDispatchSeq: c.seq,
		HandedOver: true,
	}
	if ph == phase.Held {
		issue.Hold = &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
	}
	return issue
}

func (r *heldMergeCloseLive) seedPlan(ctx context.Context, tx pgx.Tx, c *heldMergeChild, state record.TaskState, place record.TaskPlace) error {
	version := record.PlanVersion{Issue: c.key, Generation: 1, Version: 1, ArtifactID: "plan-" + c.key, Source: record.PlanSourceOwner,
		GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now()}
	task := record.PlanTask{Issue: c.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: state, Place: place}
	steps := []record.PlanStep{
		{Issue: c.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation,
			Agent: claim.RoleAgentName(claim.RoleImplementer)},
		{Issue: c.key, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: planwords.TypeReview,
			Agent: claim.RoleAgentName(claim.RoleReviewer)},
	}
	if err := r.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
		return err
	}
	stored, err := r.records.Plan(ctx, tx, c.key, 1)
	if err != nil {
		return err
	}
	planned, ok := stored.TaskOf("a")
	if !ok {
		return fmt.Errorf("the plan of %s holds no task a", c.key)
	}
	_, err = r.records.AssignTaskBranch(ctx, tx, planned.ID)
	return err
}

func (r *heldMergeCloseLive) childToken(c *heldMergeChild, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, c.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *heldMergeCloseLive) awaitBootFact() {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's boot fact applied", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = 'daemon' and event_id like $1)", "boot:"+r.cfg.Project+":%").Scan(&applied); err != nil {
			r.t.Fatalf("read the processed event of the boot's fact: %v", err)
		}
		return applied
	})
	r.note("read back: the daemon applied its boot fact")
}

func (r *heldMergeCloseLive) run(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.at = t, ""
		started := time.Now()
		defer func() {
			r.t = parent
			if t.Failed() {
				at := r.at
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		if !t.Failed() {
			fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
		}
	})
}

func (r *heldMergeCloseLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.at = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// doneTakesItOutAtDone holds the move: the architect's own done in Dispatch on a held merged child
// takes that child out of the workflow at done, and the daemon writes no status of its own, since
// Dispatch committed the status already.
func (r *heldMergeCloseLive) doneTakesItOutAtDone() {
	c := r.entry
	r.opensAndMerges(c)
	r.stillHeld("a-held-before-the-done", c)
	r.architectsDone(c)
	got := r.issue(c.key)
	if why := r.leftAtDone(c)(got); why != "" {
		r.fails("a-done", "after its architect's done %s", why)
	}
	r.noStatusWrite("a-no-write", c)
	r.note("read back: Dispatch's close took %s out of the workflow and the daemon wrote no status of it: %s", c.key, describeChild(c, got))
	r.staysFor("a-done-stands", c, r.leftAtDone(c))
	r.note("read back over %s: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

// closeRootAsksDispatch holds the close the daemon itself asks for: close_root queues one close
// request, Dispatch's verified close commits done, and the child leaves the workflow on Dispatch's
// issue.closed event, not on the answer of the request.
func (r *heldMergeCloseLive) closeRootAsksDispatch() {
	c := r.asked
	r.opensAndMerges(c)
	r.stillHeld("b-held-before-the-close", c)
	r.closeRoot(c, heldMergeCloseReason)
	var asks []dispatch.CloseRequest
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		asks = r.board.closeRequestsOf(c.key)
		return len(asks) == 1
	}) {
		r.fails("b-one-close-request", "within %s of its architect's close_root the board took %d close requests of %s, want one",
			heldMergeCloseWait, len(asks), c.key)
	}
	if shown := r.board.statusOf(c.key); shown != record.DoneStatus {
		r.fails("b-dispatch-closed-it", "after the close request Dispatch shows %s at %s, want done: the verified close commits the status",
			c.key, shown)
	}
	r.note("read back: close_root asked Dispatch's verified close once (request %s at revision %d), and Dispatch committed done",
		asks[0].RequestID, asks[0].ExpectedRevision)
	waits := func(got api.Issue) string { return heldAsSeeded(c, got) }
	if why := waits(r.issue(c.key)); why != "" {
		r.fails("b-waits-for-the-event", "after Dispatch's answer, before its event, %s", why)
	}
	r.staysFor("b-waits-for-the-event", c, waits)
	r.note("read back over %s: %s stands where it was until Dispatch's event: %s",
		liveSettle, c.key, describeChild(c, r.issue(c.key)))
	r.echoClose(c)
	if why := r.leftAtDone(c)(r.issue(c.key)); why != "" {
		r.fails("b-leaves-on-the-event", "after Dispatch's issue.closed event %s", why)
	}
	r.staysFor("b-leaves-on-the-event", c, r.leftAtDone(c))
	r.note("read back over %s after Dispatch's event: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

// refusedCloseLeavesItHeld holds the refusal: Dispatch refuses the close its own basis blocks, the
// daemon asks no second time, and the child stays where it was.
func (r *heldMergeCloseLive) refusedCloseLeavesItHeld() {
	c := r.refused
	r.opensAndMerges(c)
	r.stillHeld("c-held-before-the-close", c)
	r.board.refuseNextCloseRequest(c.key, http.StatusConflict, "CLOSE_CHECK_PENDING", heldMergeCloseBlocked)
	r.note("armed the board to refuse the next close request of %s once, 409 CLOSE_CHECK_PENDING — %s", c.key, heldMergeCloseBlocked)
	r.closeRoot(c, heldMergeCloseReason)
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool { return len(r.board.closeRequestsOf(c.key)) == 1 }) {
		r.fails("c-refusal-made", "within %s of its architect's close_root the board took %d close requests of %s, want the one it refused",
			heldMergeCloseWait, len(r.board.closeRequestsOf(c.key)), c.key)
	}
	r.note("read back: the board refused the daemon's close request of %s, 409 CLOSE_CHECK_PENDING", c.key)
	r.statusRowsRan(c)
	held := func(got api.Issue) string {
		if why := heldAsSeeded(c, got); why != "" {
			return why
		}
		if asks := r.board.closeRequestsOf(c.key); len(asks) != 1 {
			return fmt.Sprintf("the board took %d close requests of %s, want the refused one alone: the daemon does not ask again", len(asks), c.key)
		}
		if written := r.board.statusWritesOf(c.key); len(written) > 0 {
			return fmt.Sprintf("the board took the status writes %v of %s, want none", written, c.key)
		}
		return ""
	}
	if why := held(r.issue(c.key)); why != "" {
		r.fails("c-stays-held", "after the refusal %s", why)
	}
	r.staysFor("c-stays-held", c, held)
	r.note("read back over %s after the refusal: %s, one close request and no status write", liveSettle, describeChild(c, r.issue(c.key)))
}

// echoOfTheCloseLeavesItDone holds that nothing else changes: Dispatch's echo of the close, under
// the daemon's own session, moves the closed child nowhere and starts no new generation.
func (r *heldMergeCloseLive) echoOfTheCloseLeavesItDone() {
	c := r.echoes
	r.opensAndMerges(c)
	r.stillHeld("e-held-before-the-done", c)
	r.architectsDone(c)
	if why := r.leftAtDone(c)(r.issue(c.key)); why != "" {
		r.fails("e-done", "after its architect's done %s", why)
	}
	r.noStatusWrite("e-no-write", c)
	r.echoClose(c)
	if why := r.leftAtDone(c)(r.issue(c.key)); why != "" {
		r.fails("e-done-after-the-echo", "after Dispatch's echo of the close %s", why)
	}
	r.staysFor("e-done-after-the-echo", c, r.leftAtDone(c))
	if shown := r.board.statusOf(c.key); shown != record.DoneStatus {
		r.fails("e-dispatch-shows-done", "after the echo Dispatch shows %s at %s, want done", c.key, shown)
	}
	r.note("read back over %s after the echo: %s, Dispatch shows %s", liveSettle, describeChild(c, r.issue(c.key)), r.board.statusOf(c.key))
}

// mergeAloneLeavesItHeld holds that a merge with no close moves such a child nowhere.
func (r *heldMergeCloseLive) mergeAloneLeavesItHeld() {
	c := r.alone
	r.opensAndMerges(c)
	held := func(got api.Issue) string {
		if why := heldAsSeeded(c, got); why != "" {
			return why
		}
		if written := r.board.statusWritesOf(c.key); len(written) > 0 {
			return fmt.Sprintf("the board took the status writes %v of %s, want none", written, c.key)
		}
		return ""
	}
	if why := held(r.issue(c.key)); why != "" {
		r.fails("d-stays-held", "after its merge %s", why)
	}
	r.staysFor("d-stays-held", c, held)
	r.note("read back over %s after its merge: %s, and the board took no status write of it", liveSettle, describeChild(c, r.issue(c.key)))
}

// doneOnARunningChildTakesItOut holds that the done on a merged child whose task runs takes it out
// of the workflow too, with its slot released and no status written back.
func (r *heldMergeCloseLive) doneOnARunningChildTakesItOut() {
	c := r.running
	implementing := func(got api.Issue) string {
		if got.Phase != phase.Implementing || got.Status != "in_progress" || got.Generation != 1 {
			return describeChild(c, got) + ", want implementing at status in_progress and generation 1"
		}
		return ""
	}
	r.opensAndMerges(c)
	if why := implementing(r.issue(c.key)); why != "" {
		r.fails("f-implementing-before-the-done", "after its merge %s", why)
	}
	r.architectsDone(c)
	var got api.Issue
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got = r.issue(c.key)
		return got.Phase == phase.Done && got.Status == record.DoneStatus && got.Generation == 1 && got.Slot == nil
	}) {
		r.fails("f-out-at-done", "within %s of its architect's done %s, want done at status done and generation 1 with no slot",
			heldMergeCloseWait, describeChild(c, got))
	}
	r.noStatusWrite("f-no-set-back", c)
	r.note("read back: the done took the running child %s out of the workflow with its slot released, and the daemon wrote nothing back: %s",
		c.key, describeChild(c, got))
	r.echoClose(c)
	r.staysFor("f-stays-done-after-the-echo", c, r.leftAtDone(c))
	r.note("read back over %s after the echo: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

// leftAtDone reads a child that left the workflow on Dispatch's close, with no status write of the
// daemon's own.
func (r *heldMergeCloseLive) leftAtDone(c *heldMergeChild) func(api.Issue) string {
	return func(got api.Issue) string {
		if got.Phase != phase.Done || got.Status != record.DoneStatus || got.Generation != 1 {
			return describeChild(c, got) + ", want done at status done and generation 1"
		}
		if written := r.board.statusWritesOf(c.key); len(written) > 0 {
			return fmt.Sprintf("the board took the status writes %v of %s, want none: Dispatch commits the close itself", written, c.key)
		}
		return ""
	}
}

func (r *heldMergeCloseLive) noStatusWrite(assertion string, c *heldMergeChild) {
	r.t.Helper()
	r.statusRowsRan(c)
	if written := r.board.statusWritesOf(c.key); len(written) > 0 {
		r.fails(assertion, "the board took the status writes %v of %s, want none: the daemon writes no status of a close Dispatch commits", written, c.key)
	}
}

func (r *heldMergeCloseLive) opensAndMerges(c *heldMergeChild) {
	r.t.Helper()
	r.publishPull(c, "opened")
	r.awaitPullRequest(c, record.PullRequestOpen)
	r.publishPull(c, "closed")
	r.awaitPullRequest(c, record.PullRequestMerged)
}

func (r *heldMergeCloseLive) publishPull(c *heldMergeChild, action string) {
	r.t.Helper()
	now := time.Now().UTC()
	event := livePullRequestEvent{action: action, number: c.number, issue: c.key, head: c.head, base: r.base, title: c.key, updated: now}
	if action == "closed" {
		event.merge, event.mergedAt = c.merge, now
	}
	eventID := r.publishPullRequest(event, fmt.Sprintf("pr-%d-%s", c.number, action))
	r.processed("github", eventID, fmt.Sprintf("GitHub's %s envelope of %s's pull request #%d", action, c.key, c.number))
	r.note("drove GitHub's %s envelope of %s's pull request #%d, %s into %s at %s", action, c.key, c.number,
		claim.IssueBranch(c.key), r.base, c.head)
}

func (r *heldMergeCloseLive) awaitPullRequest(c *heldMergeChild, state record.PullRequestState) {
	r.t.Helper()
	var got api.Issue
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got = r.issue(c.key)
		return got.PullRequest != nil && got.PullRequest.Number == c.number && got.PullRequest.State == string(state)
	}) {
		r.t.Fatalf("GET /legion/v1/state shows %s's pull request as %+v within %s, want #%d %s", c.key, got.PullRequest, heldMergeCloseWait, c.number, state)
	}
	r.note("read back: %s's pull request #%d recorded %s", c.key, c.number, state)
}

func (r *heldMergeCloseLive) stillHeld(assertion string, c *heldMergeChild) {
	r.t.Helper()
	if why := heldAsSeeded(c, r.issue(c.key)); why != "" {
		r.fails(assertion, "after its merge %s", why)
	}
	r.note("read back: its merge moved %s nowhere: %s", c.key, describeChild(c, r.issue(c.key)))
}

// architectsDone drives the architect's own done in Dispatch: Dispatch commits the status and the
// daemon reads it as an issue.closed event of the child.
func (r *heldMergeCloseLive) architectsDone(c *heldMergeChild) {
	r.t.Helper()
	r.board.place(c.key, record.DoneStatus, r.key, true)
	r.publishIssue(c, record.DoneStatus, map[string]string{"kind": "session", "id": r.architect.session})
}

// closeRoot drives the architect's POST /legion/v1/roots/close of the child over the daemon's own
// HTTP routes, with a grant its registered session buys.
func (r *heldMergeCloseLive) closeRoot(c *heldMergeChild, reason string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/roots/close",
		api.RootCloseRequest{GrantID: r.architect.grant(), Issue: c.key, Reason: reason}, false)
	if status != http.StatusOK {
		r.fails("close-root-taken", "POST /legion/v1/roots/close of %s by its architect = %d %s, want 200", c.key, status, body)
	}
	r.note("drove POST /legion/v1/roots/close of %s with a grant of %s's architect: %d", c.key, r.key, status)
}

// echoClose drives Dispatch's event of the close under the daemon's own session, the event the
// daemon takes its own close from.
func (r *heldMergeCloseLive) echoClose(c *heldMergeChild) {
	r.t.Helper()
	r.publishIssue(c, record.DoneStatus, map[string]string{"kind": "session", "id": dispatch.DaemonSession(c.key)})
}

func (r *heldMergeCloseLive) publishIssue(c *heldMergeChild, status string, actor map[string]string) {
	r.t.Helper()
	c.seq++
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	eventID := r.publishDispatch("notifications.dispatch.issue."+c.key+"."+kind, map[string]any{
		"issue_key": c.key, "project": r.cfg.Project, "seq": c.seq, "type": kind,
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": c.key, "status": status, "title": c.key, "parent": r.key, "rank": heldMergeCloseRank,
			"labels": liveDispatchLabels(true), "last_seq": c.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
			"changed": []string{"status"},
		},
	})
	r.processed("dispatch", eventID, fmt.Sprintf("Dispatch's %s event of %s at %s", kind, c.key, status))
	r.note("drove Dispatch's %s envelope of %s: %s under %s, actor %s %s, sequence %d", kind, c.key, status, r.key, actor["kind"], actor["id"], c.seq)
}

func (r *heldMergeCloseLive) processed(source, eventID, what string) {
	r.t.Helper()
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = $1 and event_id = $2)", source, eventID).Scan(&taken); err != nil {
			r.t.Fatalf("read the processed event %s: %v", eventID, err)
		}
		return taken
	}) {
		r.t.Fatalf("the daemon did not apply %s (%s event %s) within %s", what, source, eventID, heldMergeCloseWait)
	}
}

func (r *heldMergeCloseLive) statusRowsRan(c *heldMergeChild) {
	r.t.Helper()
	var waiting int
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2",
			c.key, string(record.OutboxKindDispatchStatus)).Scan(&waiting); err != nil {
			r.t.Fatalf("read the status rows of %s: %v", c.key, err)
		}
		return waiting == 0
	}) {
		r.t.Fatalf("the daemon's outbox still holds %d status rows of %s after %s", waiting, c.key, heldMergeCloseWait)
	}
}

func (r *heldMergeCloseLive) staysFor(assertion string, c *heldMergeChild, stands func(api.Issue) string) {
	r.t.Helper()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if why := stands(r.issue(c.key)); why != "" {
			r.fails(assertion, "within %s: %s", liveSettle, why)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func heldAsSeeded(c *heldMergeChild, got api.Issue) string {
	if got.Phase == phase.Held && got.HeldFrom == string(phase.Admitted) && got.HoldReason == string(record.HoldTaskStopped) &&
		got.Status == "todo" && got.Generation == 1 {
		return ""
	}
	return describeChild(c, got) + ", want held from admitted for its stopped task at status todo and generation 1"
}

func describeChild(c *heldMergeChild, got api.Issue) string {
	held := ""
	if got.HeldFrom != "" || got.HoldReason != "" {
		held = fmt.Sprintf(" held from %s for %s,", got.HeldFrom, got.HoldReason)
	}
	return fmt.Sprintf("%s stands in %s,%s at status %s and generation %d", c.key, got.Phase, held, got.Status, got.Generation)
}
