//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestATesterFailureOnDeliveredWorkRecordsADefectAndKeepsItDeliveredLive runs one composed story on
// real Dispatch, its GitHub intake and the daemon: a tester passes the work on its own pull request,
// the work is merged into the protected branch, that pass still stands, and a second tester whose
// joined pull request fails only on the delivered work records one defect, returns nothing and lets
// the reviewer that needs both testers start.
func TestATesterFailureOnDeliveredWorkRecordsADefectAndKeepsItDeliveredLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), "nested-join") {
		t.Skip("select the composed workflow case or run scripts/e2e/composed-workflows.sh")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" && os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR") == "" {
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", t.TempDir())
	}
	const name = "tester-delivered-defect"
	f := newComposedOutsideWithGitHub(t, name, stepReaderGitHub)
	issue := f.issue(f.home, "Tester evidence on delivered work", "backlog", "")
	listener := f.deliveryListener()
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()

	branch := claim.IssueBranch(issue.Key)
	own := f.openDeliveryPull(listener, issue.Key, branch, "main")
	joinedBranch := branch + "-joined"
	if status, answer := dispatchAnswerWith(t, f.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/git/refs",
		map[string]string{"ref": "refs/heads/" + joinedBranch, "sha": own.head}, func(*http.Request) {}); status != http.StatusCreated {
		t.Fatalf("branch the joined work from %s: HTTP %d %s", own.head, status, answer)
	}
	joinedHead := f.gitHome.Commit(t, joinedBranch, map[string]string{"joined.txt": "joined work\n"}, "Join the work")
	joined := f.openDeliveryPullAt(listener, issue.Key, joinedBranch, "main", joinedHead)
	f.waitForPullOfIssue(own, issue.Key)
	f.waitForPullOfIssue(joined, issue.Key)

	f.home.approve(f.home.uploadDocument(issue.Key, "verification.md", `:::check{#proof when="before_merge" surface="cli" run="check the change" negative_control="Break the change and require a failure."}
The change works.
:::
`))
	work := composedOutsideTask("a")
	work["repository"], work["pull_request"], work["merges"] = composedSourceRepo, own.number, true
	ownCheck := composedCheckingTask("t1", "a")
	joinedCheck := composedCheckingTask("t2", "a")
	joinedCheck["repository"], joinedCheck["pull_request"] = composedSourceRepo, joined.number
	next := composedTaskAs("d", "reviewer", "t1", "t2")
	f.ownerPlan("delivered-defect-plan", issue.Key, f.document(issue.Key, "a", "t1", "t2", "d"), 1, work, ownCheck, joinedCheck, next)
	f.admitWithApprovedSpec(f.home, issue)

	read := func(label string) dispatch.WorkflowSnapshot {
		t.Helper()
		var view dispatch.WorkflowSnapshot
		answer := f.call(label, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
		if err := json.Unmarshal(answer, &view); err != nil || view.Issue != issue.Key {
			t.Fatalf("UNKNOWN: Dispatch did not serve %s's workflow: %s (%v)", issue.Key, answer, err)
		}
		return view
	}
	attempt := func(view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
		t.Helper()
		for _, a := range view.Attempts {
			if a.ID == id {
				return a
			}
		}
		t.Fatalf("UNKNOWN: Dispatch did not enumerate attempt %s on %s", id, issue.Key)
		return dispatch.WorkflowAttempt{}
	}
	recordProof := func(head, verdict string) {
		t.Helper()
		var recorded struct {
			Result struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		dispatchCallAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", map[string]string{
			"check": "proof", "verdict": verdict, "commit": head, "surface": "cli", "run": "check the change at " + head,
			"observed": "The check reported " + verdict + ".", "negative_control": "Break the change and require a failure.",
		}, &recorded, asPerson)
		if recorded.Result.ID == "" {
			t.Fatalf("Dispatch named no result for the %s proof at %s", verdict, head)
		}
	}

	implementer := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(implementer, issue.Key, f.workflow("work-start", issue.Key).slot(t, "a"))
	produced := f.report(implementer, report.Facts{Summary: "Work on its own pull request", Commit: own.head, Body: `{}`, PullRequest: own.result()})
	recordProof(own.head, "pass")

	first := f.worker(f.home, issue.Key, claim.RoleTester)
	second := f.worker(f.home, issue.Key, claim.RoleTester, first.start.Claim)
	started := f.workflow("testers-started", issue.Key)
	ownTester, joinedTester := first, second
	if first.start.Attempt != started.slot(t, "t1").Attempt {
		ownTester, joinedTester = second, first
	}
	f.assertStart(ownTester, issue.Key, started.slot(t, "t1"))
	f.assertStart(joinedTester, issue.Key, started.slot(t, "t2"))
	launched := read("testers-placed")
	for _, placed := range []struct {
		tester composedWorker
		head   string
		pull   int
	}{{ownTester, own.head, 0}, {joinedTester, joinedHead, joined.number}} {
		got := attempt(launched, placed.tester.start.Attempt)
		var where report.Placement
		if len(got.Launches) == 1 && got.Launches[0].Placement != nil {
			where = *got.Launches[0].Placement
		}
		if len(got.Launches) != 1 || got.Launches[0].Session != placed.tester.start.Session || where.Revision != placed.head ||
			where.PullRequest != placed.pull || !slices.Equal(got.Inputs, []dispatch.WorkflowInput{{Attempt: produced.Run, Attests: true}}) {
			t.Fatalf("tester %s was not launched at %s on pull #%d attesting %s: placement %+v, %d launches, inputs %+v",
				placed.tester.start.Task, placed.head, placed.pull, produced.Run, where, len(got.Launches), got.Inputs)
		}
	}

	ownPass := f.report(ownTester, report.Facts{Summary: "The work passes on its own pull request", Verdict: "pass", Commit: own.head, Body: `{}`})
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		got := attempt(read("own-pass"), ownPass.Run)
		return got.PassStands && got.Decision == string(report.TaskPass)
	}) {
		t.Fatalf("the own-pull tester's pass %s did not stand before the merge: %+v", ownPass.ID, attempt(read("own-pass-unsettled"), ownPass.Run))
	}
	joinedReport := f.report(joinedTester, report.Facts{Summary: "Joined work tested", Verdict: "pass", Commit: joinedHead, Body: `{}`})
	held := read("joined-waits")
	if got := attempt(held, joinedReport.Run); got.Decision != string(report.TaskWaiting) || len(held.Defects) != 0 ||
		slices.ContainsFunc(held.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "d" && (slot.Ready || slot.Attempt != "") }) {
		t.Fatalf("before the joined proof, the joined report must wait and hold the reviewer: %+v, defects %+v", got, held.Defects)
	}

	landed := f.landDeliveryPull(listener, "own-protected", own, true)
	conn, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		var settled bool
		if err := conn.QueryRow(t.Context(), `select not exists (select from check_states_owed where issue_key = $1 and due_at <= now())`,
			issue.Key).Scan(&settled); err != nil {
			t.Fatal(err)
		}
		return settled && attempt(read("delivered"), produced.Run).Delivered
	}) {
		t.Fatalf("the protected merge %s did not deliver attempt %s: %+v", landed.Merge, produced.Run, attempt(read("undelivered"), produced.Run))
	}
	if got := attempt(read("own-pass-after-merge"), ownPass.Run); !got.PassStands || got.Decision != string(report.TaskPass) ||
		got.Report == nil || got.Report.ID != ownPass.ID {
		t.Fatalf("after the protected merge the own-pull tester's pass %s stands=%t decision=%q, want its pass to stand: %+v",
			ownPass.ID, got.PassStands, got.Decision, got)
	}

	recordProof(joinedHead, "fail")
	var settled dispatch.WorkflowSnapshot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		settled = read("joined-decided")
		return attempt(settled, joinedReport.Run).Decision != string(report.TaskWaiting)
	}) {
		t.Fatalf("the joined report %s stayed waiting after its proof failed: %+v", joinedReport.ID, attempt(settled, joinedReport.Run))
	}
	if !slices.Equal(settled.Defects, []dispatch.WorkflowDefect{{Attempt: produced.Run, Receipt: joinedReport.ID}}) {
		t.Fatalf("the failure on delivered work recorded defects %+v, want one for attempt %s from receipt %s", settled.Defects, produced.Run, joinedReport.ID)
	}
	delivered := attempt(settled, produced.Run)
	slot := slices.IndexFunc(settled.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "a" })
	if !delivered.Delivered || !delivered.Current || slot < 0 || settled.Tasks[slot].Attempt != produced.Run || len(settled.FailureRounds) != 0 ||
		slices.ContainsFunc(settled.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.Task == "a" && a.ID != produced.Run }) {
		t.Fatalf("the failure on delivered work did not leave attempt %s delivered and in place with no round: %+v, rounds %+v", produced.Run, delivered, settled.FailureRounds)
	}
	if got := attempt(settled, joinedReport.Run); got.Decision != string(report.TaskPass) || !got.PassStands ||
		got.TestedCommit != joinedHead || !slices.Equal(got.ChecksNotPassed, []string{"proof"}) {
		t.Fatalf("the joined report %s was decided %q (stands %t) at %q naming %v, want a standing pass at %s that names proof",
			joinedReport.ID, got.Decision, got.PassStands, got.TestedCommit, got.ChecksNotPassed, joinedHead)
	}
	architect := f.home.architects[issue.Key].session
	var told int
	if err := conn.QueryRow(t.Context(), `select count(*) from comments c
		join comment_mentions m on m.comment_id = c.id and m.target = 'session:' || $2
		where c.issue_key = $1 and strpos(c.body, $3) > 0 and strpos(c.body, $4) > 0 and strpos(c.body, '`+"`a`"+`') > 0`,
		issue.Key, architect, joinedReport.ID, produced.Run).Scan(&told); err != nil {
		t.Fatal(err)
	}
	if architect == "" || told != 1 {
		t.Fatalf("the architect %q holds %d messages naming defect %s of attempt %s on `a`, want one", architect, told, joinedReport.ID, produced.Run)
	}

	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	f.assertStart(reviewer, issue.Key, f.workflow("reviewer-start", issue.Key).slot(t, "d"))
	if starts := f.implementerLaunches(issue.Key); len(starts) != 1 {
		t.Fatalf("the failure on delivered work started %d implementer processes, want only the original one", len(starts))
	}
	f.finish([]composedWorkerStart{implementer.start, ownTester.start, joinedTester.start, reviewer.start},
		[]report.Receipt{produced, ownPass, joinedReport})
}
