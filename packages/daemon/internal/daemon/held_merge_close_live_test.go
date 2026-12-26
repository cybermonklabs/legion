//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
	heldMergeCloseBase       = "main"
	heldMergeCloseHead       = "hmc-root"
	heldMergeCloseArchitect  = "ses_architect"
	heldMergeCloseRank       = "U"
	heldMergeCloseWait       = time.Minute
	heldMergeClosePoll       = 50 * time.Millisecond
	heldMergeCloseEchoRounds = 10
)

type heldMergeCloseLive struct {
	liveIssueProof
	architect                                             *liveSession
	entry, closes, waits, echoes, refused, alone, running *heldMergeChild
	folded                                                *heldMergeChild
	at                                                    string
}

type heldMergeChild struct {
	key         string
	number      int
	head, merge string
	check       string
	seq         int64
}

func (c *heldMergeChild) verification() string {
	return "verification-" + c.key
}

//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its subtests watch liveSettle's 3 s for what must not happen.
func TestHeldMergeCloseLive(t *testing.T) {
	r := newHeldMergeCloseLive(t, false)
	r.awaitBootFact()
	r.run("a-the-done-stands-the-held-merged-child-in-verifying", r.doneStandsItInVerifying)
	r.run("b-a-child-whose-check-passes-closes-on-its-checks", r.passingCheckClosesIt)
	r.run("c-a-check-with-no-pass-keeps-it-in-verifying-and-close-wait-md-names-it", r.checkWithNoPassKeepsItWaiting)
	r.run("e-the-echoes-of-the-daemons-status-writes-leave-it-in-verifying", r.echoesLeaveItInVerifying)
	r.run("g-a-refused-first-status-write-still-leaves-dispatch-at-testing", r.refusedWriteStillLeavesItAtTesting)
	r.run("d-a-merge-with-no-done-leaves-the-held-child-held", r.mergeAloneLeavesItHeld)
	r.run("f-the-done-on-a-merged-running-child-is-set-back", r.doneOnARunningChildIsSetBack)
}

//nolint:paralleltest // The live proof owns the fixture's NATS stream and daemon log.
func TestCommittedFoldLeavesTheChecksAndTheParentLive(t *testing.T) {
	r := newHeldMergeCloseLive(t, true)
	r.run("g-the-committed-fold-leaves-the-checks-and-the-parents-session-in-place", r.foldLeavesTheChecksAndParent)
}

func newHeldMergeCloseLive(t *testing.T, nativeFold bool) *heldMergeCloseLive {
	t.Helper()
	r := &heldMergeCloseLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/held-merge-close.sh", heldMergeCloseBase,
		"the root whose children merge before their architect's done")}
	child := func(n int, scenario, check string) *heldMergeChild {
		return &heldMergeChild{key: fmt.Sprintf("%s-%d", r.cfg.Project, n), number: r.number + n - 1,
			head: "hmc-" + scenario + "-head", merge: "hmc-" + scenario + "-merge", check: check, seq: 1}
	}
	r.entry, r.closes, r.waits, r.echoes = child(2, "a", "c-entry"), child(3, "b", "c-passes"), child(4, "c", "c-no-pass"), child(5, "e", "c-echoes")
	r.alone, r.running, r.refused = child(6, "d", ""), child(7, "f", ""), child(8, "g", "c-refused")
	r.folded = child(9, "fold", "")
	project := r.cfg.Projects[r.cfg.Project]
	project.ProductionCheck = ""
	r.cfg.Projects[r.cfg.Project] = project
	r.serveGitHub(&liveGitHub{sha: heldMergeCloseHead})
	r.seed()
	if nativeFold {
		r.board.feed(r.folded.key, r.folded.seq)
		r.serveFoldWorkflows()
	}
	r.boot(nil)
	r.architect = r.register(claim.RoleArchitect, heldMergeCloseArchitect)
	r.architect.ready()
	r.note("the root's architect is registered and ready as session %s on the launch this boot made for the claim the fixture left mid-launch",
		r.architect.session)
	return r
}

func (r *heldMergeCloseLive) serveFoldWorkflows() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := issueOfDispatchPath(req.URL.Path)
		if req.Method != http.MethodGet || key == "" || req.URL.Path != "/api/v2/issues/"+key+"/workflow" {
			r.board.ServeHTTP(w, req)
			return
		}
		r.board.mu.Lock()
		issue, present := r.board.issues[key]
		revision := r.board.lastSeq(key)
		r.board.mu.Unlock()
		if !present {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		err := json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
			Issue: key, Project: r.cfg.Project, Revision: revision, Status: issue.status,
			Open: issue.status != record.DoneStatus, Labeled: issue.handed,
			Plan: &dispatch.WorkflowPlan{ID: "plan-" + key, Generation: 1, Source: "owner"},
		})
		if err != nil && !clientGone(req, err) {
			r.t.Errorf("write the workflow snapshot of %s: %v", key, err)
		}
	}))
	r.t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
}

func (r *heldMergeCloseLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.seedGatedRoot(heldMergeCloseHead)
	for _, c := range []*heldMergeChild{r.entry, r.closes, r.waits, r.echoes, r.refused, r.alone, r.folded} {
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
	r.board.verify(r.entry.key, r.entry.verification(), r.afterMerge(r.entry, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.closes.key, r.closes.verification(), r.afterMerge(r.closes, dispatch.PassStandsYes, ""))
	r.board.verify(r.waits.key, r.waits.verification(), r.afterMerge(r.waits, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.echoes.key, r.echoes.verification(), r.afterMerge(r.echoes, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.refused.key, r.refused.verification(), r.afterMerge(r.refused, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer and its architect mid-launch",
		r.key, r.number, heldMergeCloseHead, r.base)
	r.note("seeded: %s, %s, %s, %s, %s and %s held from admitted for their stopped task at todo under %s, and %s implementing under it with a slot, task a running at step 1",
		r.entry.key, r.closes.key, r.waits.key, r.echoes.key, r.refused.key, r.alone.key, r.key, running.key)
	r.note("seeded: the board answers the results read of %s, %s, %s and %s with one check of no result, and of %s with one check that passes",
		r.entry.key, r.waits.key, r.echoes.key, r.refused.key, r.closes.key)
}

func (r *heldMergeCloseLive) children() []*heldMergeChild {
	return []*heldMergeChild{r.entry, r.closes, r.waits, r.echoes, r.refused, r.alone, r.running, r.folded}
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

func (r *heldMergeCloseLive) afterMerge(c *heldMergeChild, answer, reason string) dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: c.check, ArtifactID: c.verification(), When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: r.base, MergeCommit: c.merge}},
		PassStands:   dispatch.PassStands{Answer: answer, Reason: reason}}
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

func (r *heldMergeCloseLive) doneStandsItInVerifying() {
	c := r.entry
	r.opensAndMerges(c)
	r.stillHeld("a-held-before-the-done", c)
	r.architectsDone(c)
	got := r.issue(c.key)
	if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
		r.fails("a-verifying", "after its architect's done %s, want verifying at status testing and generation 1", describeChild(c, got))
	}
	if got.CloseWait == nil || got.CloseWait.Since == nil {
		r.fails("a-close-wait", "after its architect's done %s stands in verifying with the stored wait %+v, want its wait, waiting since its merge",
			c.key, got.CloseWait)
	}
	r.note("read back: in the move the done made, %s and its stored wait waits since %s", describeChild(c, got),
		got.CloseWait.Since.UTC().Format(time.RFC3339))
	r.echo(c)
}

func (r *heldMergeCloseLive) passingCheckClosesIt() {
	c := r.closes
	r.opensAndMerges(c)
	r.stillHeld("b-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying && got.Phase != phase.Done {
		r.fails("b-moved", "after its architect's done %s, want verifying, or done once its checks closed it", describeChild(c, got))
	}
	var got api.Issue
	var written []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got, written = r.issue(c.key), r.board.statusWritesOf(c.key)
		return got.Phase == phase.Done && got.Status == record.DoneStatus && len(written) > 0 && written[len(written)-1] == record.DoneStatus
	}) {
		r.fails("b-closed-on-its-checks", "%s within %s of its architect's done, and the board took the status writes %v of it; want done at the status done, the daemon's done the last write",
			describeChild(c, got), heldMergeCloseWait, written)
	}
	r.note("read back: its checks closed it: %s, and the board took the daemon's status writes %v of it", describeChild(c, got), written)
	r.echo(c)
	r.staysFor("b-done-after-the-echoes", c, func(got api.Issue) string {
		if got.Phase == phase.Done && got.Status == record.DoneStatus && got.Generation == 1 {
			return ""
		}
		return describeChild(c, got) + ", want done at the status done and generation 1"
	})
	r.note("read back over %s after the echoes: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

func (r *heldMergeCloseLive) checkWithNoPassKeepsItWaiting() {
	c := r.waits
	r.opensAndMerges(c)
	r.stillHeld("c-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("c-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	named := "`" + c.check + "`"
	var uploads []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		uploads = r.board.closeWaitsOf(c.key)
		return len(uploads) > 0 && strings.Contains(uploads[len(uploads)-1], named)
	}) {
		r.fails("c-close-wait-md-names-the-check", "within %s of its architect's done the daemon uploaded %d close-wait.md of %s, the last %q; want one that names %s",
			heldMergeCloseWait, len(uploads), c.key, lastOf(uploads), named)
	}
	r.note("read back: the close-wait.md the daemon uploaded names %s:\n%s", named, uploads[len(uploads)-1])
	waiting := func(got api.Issue) string {
		if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
			return describeChild(c, got) + ", want verifying at status testing and generation 1"
		}
		if r.board.wrote(c.key, record.DoneStatus) {
			return fmt.Sprintf("the board took the status writes %v of %s, want no done while its check has no pass", r.board.statusWritesOf(c.key), c.key)
		}
		return ""
	}
	if why := waiting(r.issue(c.key)); why != "" {
		r.fails("c-stays-in-verifying", "%s", why)
	}
	r.staysFor("c-stays-in-verifying", c, waiting)
	r.note("read back over %s: %s, no done written", liveSettle, describeChild(c, r.issue(c.key)))
	r.echo(c)
}

func (r *heldMergeCloseLive) echoesLeaveItInVerifying() {
	c := r.echoes
	r.opensAndMerges(c)
	r.stillHeld("e-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("e-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	if echoed := r.echo(c); len(echoed) == 0 {
		r.fails("e-status-written", "the daemon posted no status for %s after its architect's done, want the move's testing", c.key)
	}
	verifying := func(got api.Issue) string {
		if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
			return describeChild(c, got) + ", want verifying at status testing and generation 1"
		}
		if shown := r.board.statusOf(c.key); shown != "testing" {
			return fmt.Sprintf("Dispatch shows %s at %s, want testing", c.key, shown)
		}
		return ""
	}
	if why := verifying(r.issue(c.key)); why != "" {
		r.fails("e-verifying-after-the-echoes", "after Dispatch's echoes of the daemon's status writes %v, %s", r.board.statusWritesOf(c.key), why)
	}
	r.staysFor("e-verifying-after-the-echoes", c, verifying)
	r.note("read back over %s after the echoes: %s, Dispatch shows %s", liveSettle, describeChild(c, r.issue(c.key)), r.board.statusOf(c.key))
}

func (r *heldMergeCloseLive) refusedWriteStillLeavesItAtTesting() {
	c := r.refused
	r.opensAndMerges(c)
	r.stillHeld("g-held-before-the-done", c)
	r.board.refuseNextStatusWrite(c.key)
	r.note("armed the board to refuse the next status write of %s once, 409 ISSUE_CHANGED", c.key)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("g-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool { return r.board.statusWriteRefused(c.key) }) {
		r.fails("g-refusal-made", "within %s of its architect's done the daemon posted no status write of %s for the board to refuse", heldMergeCloseWait, c.key)
	}
	r.note("read back: the board refused the daemon's first status write of %s after the done, 409 ISSUE_CHANGED", c.key)
	r.echo(c)
	if shown := r.board.statusOf(c.key); shown != "testing" {
		r.fails("g-dispatch-shows-testing", "after the daemon's retry and Dispatch's echoes of the status writes %v the board took, Dispatch shows %s at %s, want testing, the status of its move into verifying",
			r.board.statusWritesOf(c.key), c.key, shown)
	}
	if got := r.issue(c.key); got.Phase != phase.Verifying || got.Generation != 1 {
		r.fails("g-verifying-after-the-echoes", "after the daemon's retry and Dispatch's echoes %s, want verifying at generation 1", describeChild(c, got))
	}
	r.note("read back after the retry and the echoes: %s, and Dispatch shows %s at %s", describeChild(c, r.issue(c.key)), c.key, r.board.statusOf(c.key))
}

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

func (r *heldMergeCloseLive) doneOnARunningChildIsSetBack() {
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
	before := len(r.board.statusWritesOf(c.key))
	r.architectsDone(c)
	var written []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		written = r.board.statusWritesOf(c.key)
		return len(written) > before
	}) || written[before] != "in_progress" {
		r.fails("f-set-back", "within %s of its architect's done the board took the status writes %v of %s, %d of them before the done; want in_progress written back first",
			heldMergeCloseWait, written, c.key, before)
	}
	r.note("read back: the daemon wrote %s's earlier status back over the done: the status writes %v", c.key, written[before:])
	if why := implementing(r.issue(c.key)); why != "" {
		r.fails("f-stays-in-its-phase", "after the set-back %s", why)
	}
	r.echo(c)
	r.staysFor("f-stays-in-its-phase-after-the-echoes", c, implementing)
	r.note("read back over %s after the echoes: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

func (r *heldMergeCloseLive) foldLeavesTheChecksAndParent() {
	c := r.folded
	ctx := r.t.Context()
	checks := []record.WaitCheck{
		{ID: "ci-build", When: "after_merge", Answer: "no", Reason: "no_result"},
		{ID: "check-production", When: "after_merge", Answer: "no", Reason: "no_result"},
	}
	var defect int64
	r.write("the child's independent unfinished checks and open defect", func(tx pgx.Tx) error {
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: c.key, Repo: liveRepo, Number: c.number, Branch: claim.IssueBranch(c.key),
			HeadSHA: c.head, MergeSHA: c.merge, Base: r.base, State: record.PullRequestMerged,
		}); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, c.key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the child before folding: %v", err)
		}
		issue.CloseWait, err = json.Marshal(record.StoredWait{Entered: time.Now(), Checks: checks})
		if err != nil {
			return err
		}
		if err := recordtest.WriteIssue(ctx, tx, r.records, *issue); err != nil {
			return err
		}
		defect, err = r.records.PutDefect(ctx, tx, record.Defect{
			Issue: c.key, Generation: issue.Generation, Kind: record.DefectKindCheck,
			Check: checks[0].ID, Result: "the-earlier-failed-build", Text: "An earlier build did not pass.", ReportedAt: time.Now(),
		})
		return err
	})
	architect := &liveClaimant{liveSession: r.architect}
	architect.startTurn("")
	beforeSlot := r.issue(r.key).Slot
	beforeClaim, found, err := r.st.ClaimOfProject(ctx, r.project, architect.token)
	if err != nil || !found || beforeClaim.Session != architect.session || beforeClaim.State != supervise.StateWorking ||
		beforeClaim.LastTurnStart.IsZero() || beforeSlot == nil {
		r.fails("g-working-parent-before-fold", "parent slot %+v, claim found %t, state %s, session %q, turn started %t, error %v",
			beforeSlot, found, beforeClaim.State, beforeClaim.Session, !beforeClaim.LastTurnStart.IsZero(), err)
	}
	actor := map[string]any{"kind": "session", "id": architect.session, "proven": true}
	r.board.place(c.key, record.DoneStatus, r.key, true)
	r.publishIssue(c, record.DoneStatus, actor, map[string]any{
		"disposition": "cancelled", "folded_into": r.key, "reason": "The parent carries the remaining checks.",
		"actor": actor, "request_id": nil,
	})
	var folded api.Issue
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		folded = r.issue(c.key)
		return folded.Phase == phase.Done && folded.Status == record.DoneStatus && folded.Slot == nil && folded.Generation == 1
	}) {
		r.fails("g-native-fold", "%s with slot %v after the committed cancellation", describeChild(c, folded), folded.Slot)
	}
	r.statusRowsRan(c)
	if written := r.board.statusWritesOf(c.key); len(written) != 0 {
		r.fails("g-no-corrective-status", "the board took writes %v, want none", written)
	}
	r.write("the recorded cancellation, retained defects and task", func(tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, c.key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the child after folding: %v", err)
		}
		var wait record.StoredWait
		if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
			return err
		}
		if wait.Closed == nil || wait.ClosedAtSeq != c.seq || !slices.Equal(wait.Checks, checks) || issue.ClosedOnChecksAt != nil {
			return fmt.Errorf("close wait is %+v, want the two unfinished checks unchanged at fold sequence %d", wait, c.seq)
		}
		open, err := r.records.OpenDefects(ctx, tx, c.key)
		if err != nil || len(open) != 1 || open[0].ID != defect {
			return fmt.Errorf("open defects %+v, %v, want the earlier unfinished defect %d", open, err, defect)
		}
		plan, err := r.records.Plan(ctx, tx, c.key, issue.Generation)
		if err != nil || plan == nil {
			return fmt.Errorf("read folded child's plan: %v", err)
		}
		task, ok := plan.TaskOf("a")
		if !ok || task.State != record.TaskLeft {
			return fmt.Errorf("the folded task is %+v, want left", task)
		}
		return nil
	})
	afterSlot := r.issue(r.key).Slot
	retained, found, err := r.st.ClaimOfProject(ctx, r.project, architect.token)
	if err != nil || !found || retained.Session != beforeClaim.Session || retained.Generation != beforeClaim.Generation ||
		retained.State != supervise.StateWorking || !retained.LastTurnStart.Equal(beforeClaim.LastTurnStart) {
		r.fails("g-parent-keeps-its-turn", "claim found %t, state %s, session %q, generation %d, turn start %s, error %v",
			found, retained.State, retained.Session, retained.Generation, retained.LastTurnStart, err)
	}
	if afterSlot == nil || afterSlot.Index != beforeSlot.Index || !afterSlot.AdmittedAt.Equal(beforeSlot.AdmittedAt) {
		r.fails("g-parent-keeps-its-slot", "parent slot %+v, want the original slot %+v", afterSlot, beforeSlot)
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

func (r *heldMergeCloseLive) architectsDone(c *heldMergeChild) {
	r.t.Helper()
	r.board.place(c.key, record.DoneStatus, r.key, true)
	r.publishIssue(c, record.DoneStatus, map[string]any{"kind": "session", "id": r.architect.session}, nil)
}

func (r *heldMergeCloseLive) echo(c *heldMergeChild) []string {
	r.t.Helper()
	var echoed []string
	for range heldMergeCloseEchoRounds {
		r.statusRowsRan(c)
		written := r.board.statusWritesOf(c.key)
		if len(written) == len(echoed) {
			r.note("drove Dispatch's echoes of the daemon's status writes %v of %s, under its session %s", echoed, c.key, dispatch.DaemonSession(c.key))
			return echoed
		}
		for _, status := range written[len(echoed):] {
			r.publishIssue(c, status, map[string]any{"kind": "session", "id": dispatch.DaemonSession(c.key)}, nil)
			echoed = append(echoed, status)
		}
	}
	r.t.Fatalf("the daemon's status writes of %s did not settle in %d rounds of echoes: it wrote %v", c.key, heldMergeCloseEchoRounds, r.board.statusWritesOf(c.key))
	return echoed
}

func (r *heldMergeCloseLive) publishIssue(c *heldMergeChild, status string, actor, closeMark map[string]any) {
	r.t.Helper()
	c.seq++
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	payload := map[string]any{
		"key": c.key, "status": status, "title": c.key, "parent": r.key, "rank": heldMergeCloseRank,
		"labels": liveDispatchLabels(true), "last_seq": c.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		"changed": []string{"status"},
	}
	if closeMark != nil {
		payload["close"] = closeMark
		r.board.sequence(c.key, heldMergeCloseRank, c.seq)
	}
	eventID := r.publishDispatch("notifications.dispatch.issue."+c.key+"."+kind, map[string]any{
		"issue_key": c.key, "project": r.cfg.Project, "seq": c.seq, "type": kind,
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": payload,
	})
	if closeMark == nil {
		r.processed("dispatch", eventID, fmt.Sprintf("Dispatch's %s event of %s at %s", kind, c.key, status))
	}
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

func lastOf(texts []string) string {
	if len(texts) == 0 {
		return ""
	}
	return texts[len(texts)-1]
}
