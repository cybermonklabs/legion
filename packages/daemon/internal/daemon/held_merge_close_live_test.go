//go:build e2e

// The Dispatch stand-in does not echo writes. The driver relays each write it took
// in issue sequence order so a later echo cannot hide an earlier transition.
//
// The project disables production checks so the child's Verification document
// alone decides whether it closes; no production-check agent runs in this rig.
package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Bound echo rounds so a daemon that writes in response to its own writes cannot
// keep a scenario from finishing.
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
	entry, closes, waits, echoes, refused *heldMergeChild
	at                                    string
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

func TestHeldMergeCloseLive(t *testing.T) {
	// Not parallel: the broker's stream and the daemon log belong to this proof.
	r := newHeldMergeCloseLive(t)
	r.run("a-the-merge-stands-the-held-child-in-verifying", r.mergeStandsItInVerifying)
	r.run("b-a-child-whose-check-passes-closes-on-its-checks", r.passingCheckClosesIt)
	r.run("c-a-check-with-no-pass-keeps-it-in-verifying-and-close-wait-md-names-it", r.checkWithNoPassKeepsItWaiting)
	r.run("e-the-echoes-of-the-daemons-status-writes-leave-it-in-verifying", r.echoesLeaveItInVerifying)
	r.run("g-a-refused-first-status-write-still-leaves-dispatch-at-testing", r.refusedWriteStillLeavesItAtTesting)
}

func newHeldMergeCloseLive(t *testing.T) *heldMergeCloseLive {
	t.Helper()
	r := &heldMergeCloseLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/held-merge-close.sh", heldMergeCloseBase,
		"the root whose held children merge their own pull requests")}
	child := func(n int, scenario, check string) *heldMergeChild {
		return &heldMergeChild{key: fmt.Sprintf("%s-%d", r.cfg.Project, n), number: r.number + n - 1,
			head: "hmc-" + scenario + "-head", merge: "hmc-" + scenario + "-merge", check: check, seq: 1}
	}
	r.entry, r.closes, r.waits, r.echoes = child(2, "a", "c-entry"), child(3, "b", "c-passes"), child(4, "c", "c-no-pass"), child(5, "e", "c-echoes")
	r.refused = child(6, "g", "c-refused")
	project := r.cfg.Projects[r.cfg.Project]
	project.ProductionCheck = ""
	r.cfg.Projects[r.cfg.Project] = project
	// Only the root's pull request exists at boot. The children's pull requests
	// arrive through GitHub's events; a read for one from the stand-in is unexpected.
	r.serveGitHub(&liveGitHub{sha: heldMergeCloseHead})
	r.seed()
	r.boot(nil)
	architect := r.register(claim.RoleArchitect, heldMergeCloseArchitect)
	architect.ready()
	r.awaitBootFact()
	return r
}

func (r *heldMergeCloseLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.seedGatedRoot(heldMergeCloseHead)
	children := []*heldMergeChild{r.entry, r.closes, r.waits, r.echoes, r.refused}
	for _, c := range children {
		r.board.place(c.key, "todo", r.key, true)
		r.write("the held child "+c.key+" and its plan", func(tx pgx.Tx) error {
			child := r.child(c)
			if err := recordtest.WriteIssue(ctx, tx, r.records, child); err != nil {
				return err
			}
			if err := r.seedPlan(ctx, tx, c); err != nil {
				return err
			}
			_, err := seedIssueAt(ctx, tx, r.records, child, phase.Held)
			return err
		})
	}
	// Give each role a prompt so an unexpected relaunch can reach the assertion
	// instead of failing on missing fixture files.
	for _, c := range children {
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
	r.note("seeded: %s, %s, %s, %s and %s held from admitted for their stopped tasks at todo under %s",
		r.entry.key, r.closes.key, r.waits.key, r.echoes.key, r.refused.key, r.key)
	r.note("seeded: the board answers the results read of %s, %s, %s and %s with one check of no result, and of %s with one check that passes",
		r.entry.key, r.waits.key, r.echoes.key, r.refused.key, r.closes.key)
}

func (r *heldMergeCloseLive) child(c *heldMergeChild) record.Issue {
	parent := r.key
	return record.Issue{
		Key: c.key, Repo: liveRepo, DefaultBranch: r.base, GitHubRepo: liveRepo, Tree: r.key, Parent: &parent, Project: r.cfg.Project,
		Title: c.key, Phase: phase.Held, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: heldMergeCloseRank,
		LastDispatchSeq: c.seq, HandedOver: true, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped},
	}
}

func (r *heldMergeCloseLive) seedPlan(ctx context.Context, tx pgx.Tx, c *heldMergeChild) error {
	version := record.PlanVersion{Issue: c.key, Generation: 1, Version: 1, ArtifactID: "plan-" + c.key, Source: record.PlanSourceOwner,
		GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now()}
	task := record.PlanTask{Issue: c.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskStopped}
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

// A merge cannot advance the issue until boot has read the running issues' links.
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

// Read the wait before echoing status writes to distinguish the original transition
// from a transition that happened only on its own echo.
func (r *heldMergeCloseLive) mergeStandsItInVerifying() {
	c := r.entry
	r.openWhileHeld("a-held-before-merge", c)
	mergedAt := r.merge(c)
	got := r.issue(c.key)
	if got.Phase != phase.Verifying || got.Generation != 1 {
		r.fails("a-verifying", "after its own pull request merged %s, want verifying at generation 1", describeChild(c, got))
	}
	if got.CloseWait == nil || got.CloseWait.Since == nil || !got.CloseWait.Since.Equal(mergedAt) {
		r.fails("a-close-wait", "%s: close wait = %+v, want it to start at the merge (%s)", c.key, got.CloseWait, mergedAt.Format(time.RFC3339))
	}
	r.note("read back after its merge: %s, waiting since %s", describeChild(c, got), got.CloseWait.Since.UTC().Format(time.RFC3339))
	testwait.Eventually(r.t, "testing written after the child's counted read", func() bool { return r.board.wrote(c.key, "testing") })
	r.echo(c)
}

func (r *heldMergeCloseLive) passingCheckClosesIt() {
	c := r.closes
	r.openWhileHeld("b-held-before-merge", c)
	r.merge(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying && got.Phase != phase.Done {
		r.fails("b-moved", "after its own pull request merged %s, want verifying, or done once its checks closed it", describeChild(c, got))
	}
	var got api.Issue
	var written []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got, written = r.issue(c.key), r.board.statusWritesOf(c.key)
		return got.Phase == phase.Done && got.Status == record.DoneStatus &&
			readIssue(r.t, r.st.Pool(), c.key).ClosedOnChecksAt != nil && len(written) == 1 && written[0] == record.DoneStatus
	}) {
		r.fails("b-closed-on-its-checks", "within %s after its own pull request merged, %s and the board took its status writes %v; want done at the status done, the daemon's done the last write",
			heldMergeCloseWait, describeChild(c, got), written)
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

// A missing result belongs in the close-wait document; the board status alone cannot
// show which check still holds the close.
func (r *heldMergeCloseLive) checkWithNoPassKeepsItWaiting() {
	c := r.waits
	r.openWhileHeld("c-held-before-merge", c)
	r.merge(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("c-verifying", "after its own pull request merged %s, want verifying", describeChild(c, got))
	}
	named := "`" + c.check + "`"
	var uploads []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		uploads = r.board.closeWaitsOf(c.key)
		return len(uploads) > 0 && strings.Contains(uploads[len(uploads)-1], named)
	}) {
		r.fails("c-close-wait-md-names-the-check", "within %s after the merge, the daemon uploaded %d close-wait.md documents for %s, the latest %q; want one that names %s",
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

// Feed back every daemon write so the test can catch a re-entry on its own echo,
// even if the board's final status looks correct.
func (r *heldMergeCloseLive) echoesLeaveItInVerifying() {
	c := r.echoes
	r.openWhileHeld("e-held-before-merge", c)
	r.merge(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("e-verifying", "after its own pull request merged %s, want verifying", describeChild(c, got))
	}
	testwait.Eventually(r.t, "testing written after the child's counted read", func() bool { return r.board.wrote(c.key, "testing") })
	if echoed := r.echo(c); len(echoed) == 0 {
		r.fails("e-status-written", "the daemon posted no status for %s after its counted read, want testing", c.key)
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

// Require the stand-in to observe the fence refusal; a final status of testing
// alone does not prove the retry ran.
func (r *heldMergeCloseLive) refusedWriteStillLeavesItAtTesting() {
	c := r.refused
	r.openWhileHeld("g-held-before-merge", c)
	r.board.refuseNextStatusWrite(c.key)
	r.note("armed the board to refuse the next status write of %s once, 409 ISSUE_CHANGED", c.key)
	r.merge(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("g-verifying", "after its own pull request merged %s, want verifying", describeChild(c, got))
	}
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool { return r.board.statusWriteRefused(c.key) }) {
		r.fails("g-refusal-made", "within %s after its merge, the daemon posted no status write of %s for the board to refuse", heldMergeCloseWait, c.key)
	}
	r.note("read back: the board refused the daemon's first status write of %s after the merge, 409 ISSUE_CHANGED", c.key)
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

func (r *heldMergeCloseLive) openWhileHeld(assertion string, c *heldMergeChild) {
	r.t.Helper()
	r.publishPull(c, "opened")
	r.awaitPullRequest(c, record.PullRequestOpen)
	got := r.issue(c.key)
	if got.Phase != phase.Held || got.HeldFrom != string(phase.Admitted) || got.HoldReason != string(record.HoldTaskStopped) ||
		got.Status != "todo" || got.Generation != 1 {
		r.fails(assertion, "after opening its pull request %s, want held from admitted for its stopped task at status todo and generation 1", describeChild(c, got))
	}
	r.note("read back before its merge: %s", describeChild(c, got))
}

func (r *heldMergeCloseLive) merge(c *heldMergeChild) time.Time {
	r.t.Helper()
	mergedAt := r.publishPull(c, "closed")
	r.awaitPullRequest(c, record.PullRequestMerged)
	return mergedAt
}

func (r *heldMergeCloseLive) publishPull(c *heldMergeChild, action string) time.Time {
	r.t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	event := livePullRequestEvent{action: action, number: c.number, issue: c.key, head: c.head, base: r.base, title: c.key, updated: now}
	if action == "closed" {
		event.merge, event.mergedAt = c.merge, now
	}
	eventID := r.publishPullRequest(event, fmt.Sprintf("pr-%d-%s", c.number, action))
	r.processed("github", eventID, fmt.Sprintf("GitHub's %s envelope of %s's pull request #%d", action, c.key, c.number))
	r.note("drove GitHub's %s envelope of %s's pull request #%d, %s into %s at %s", action, c.key, c.number,
		claim.IssueBranch(c.key), r.base, c.head)
	return event.mergedAt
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

// Wait for the outbox before reading writes; otherwise an empty list could mean
// either that the daemon is done writing or that it has not sent the first write.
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
			r.publishStatusEcho(c, status)
			echoed = append(echoed, status)
		}
	}
	r.t.Fatalf("the daemon's status writes of %s did not settle in %d rounds of echoes: it wrote %v", c.key, heldMergeCloseEchoRounds, r.board.statusWritesOf(c.key))
	return echoed
}

func (r *heldMergeCloseLive) publishStatusEcho(c *heldMergeChild, status string) {
	r.t.Helper()
	c.seq++
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	session := dispatch.DaemonSession(c.key)
	eventID := r.publishDispatch("notifications.dispatch.issue."+c.key+"."+kind, map[string]any{
		"issue_key": c.key, "project": r.cfg.Project, "seq": c.seq, "type": kind,
		"actor": map[string]string{"kind": "session", "id": session}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": c.key, "status": status, "title": c.key, "parent": r.key, "rank": heldMergeCloseRank,
			"labels": liveDispatchLabels(true), "last_seq": c.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
			"changed": []string{"status"},
		},
	})
	r.processed("dispatch", eventID, fmt.Sprintf("Dispatch's %s event of %s at %s", kind, c.key, status))
	r.note("drove Dispatch's %s envelope of %s: %s under %s, daemon session %s, sequence %d", kind, c.key, status, r.key, session, c.seq)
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
