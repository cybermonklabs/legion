//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed rig owns the scratch services and evidence directory.
func TestNativeParallelProtectedDeliveryClosesAfterBothProductionChecks(t *testing.T) {
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	isLoopback := func(host string) bool {
		return host == "localhost" || net.ParseIP(host).IsLoopback()
	}
	db, err := pgx.ParseConfig(dsn)
	if dsn == "" || err != nil || !isLoopback(db.Host) {
		t.Fatal("LEGION_TEST_PG_DSN must name an isolated test PostgreSQL server on loopback")
	}
	for _, fallback := range db.Fallbacks {
		if !isLoopback(fallback.Host) {
			t.Fatal("LEGION_TEST_PG_DSN has a fallback outside loopback")
		}
	}
	t.Setenv("BROKER_TEST_DATABASE_URL", dsn)
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", t.TempDir())
	}
	for _, order := range []struct {
		name  string
		first int
	}{
		{name: "left-first", first: 0},
		{name: "right-first", first: 1},
	} {
		t.Run(order.name, func(t *testing.T) {
			nativeParallelProtectedDelivery(t, order.name, order.first)
		})
	}
}

type nativeParallelChange struct {
	id           string
	pull         composedPull
	producer     dispatch.WorkflowAttempt
	merger       composedWorker
	mergeSlot    dispatch.WorkflowTaskSlot
	landed       composedFinalization
	tester       composedWorker
	checkSlot    dispatch.WorkflowTaskSlot
	checkReceipt report.Receipt
}

func nativeParallelProtectedDelivery(t *testing.T, name string, firstIndex int) {
	t.Helper()
	github := &nativeParallelGitHub{pulls: make(map[string]composedPull), merged: make(map[string]bool)}
	f := newComposedOutsideWithGitHub(t, "native-parallel-"+name, github.serve)
	f.gitHome.Identify(nativeParallelRepositoryID)
	github.repo = f.gitHome
	issue := f.issue(f.home, "Two independent protected deliveries", "backlog", "")
	listener := f.deliveryListener()
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	base := f.gitHome.Head(t, "main")
	initialBase := base
	changes := []*nativeParallelChange{{id: "left"}, {id: "right"}}
	var tasks []map[string]any
	var taskIDs []string
	for _, change := range changes {
		change.pull = f.openDeliveryPull(listener, issue.Key, claim.TaskBranch(issue.Key, change.id), "main")
		github.add(change.pull)
		work := composedOutsideTask(change.id)
		work["merges"], work["repository"], work["pull_request"] = true, composedSourceRepo, change.pull.number
		work["agent"] = change.id + "-implementer"
		review := composedTaskAs("review-"+change.id, "reviewer")
		review["attests"], review["agent"] = []string{change.id}, change.id+"-reviewer"
		tasks = append(tasks, work, review)
		taskIDs = append(taskIDs, change.id, "review-"+change.id)
	}
	const prerequisite, unrelated = "unrelated-prerequisite", "unrelated"
	independent := composedOutsideTask(unrelated, prerequisite)
	independent["merges"] = false
	tasks = append(tasks, composedOutsideTask(prerequisite), independent)
	taskIDs = append(taskIDs, prerequisite, unrelated)
	planID := uuid.NewString()
	plan := composedPlanBody("owner", f.document(issue.Key, taskIDs...), 1, tasks...)
	plan["production_check_role"] = "tester"
	f.selectPlan("select-two-merges", issue.Key, planID, plan)
	f.admitWithApprovedSpec(f.home, issue)
	if selected := nativeParallelSnapshot(f, "selected", issue.Key).Plan; selected == nil || selected.ID != planID ||
		selected.ProductionCheckRole != "tester" || len(selected.Tasks) != len(taskIDs) || slices.ContainsFunc(selected.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.Role == "tester"
	}) {
		t.Fatalf("want two implementer and reviewer pairs, unrelated work and post-merge testing only: %+v", selected)
	}

	var starts []composedWorkerStart
	var receipts []report.Receipt
	start := func(role claim.Role) composedWorker {
		t.Helper()
		var used []claim.Token
		for _, worker := range starts {
			used = append(used, worker.Claim)
		}
		worker := f.worker(f.home, issue.Key, role, used...)
		starts = append(starts, worker.start)
		return worker
	}
	remember := func(receipt report.Receipt) report.Receipt {
		t.Helper()
		if receipt.ID == "" {
			t.Fatal("Dispatch returned an empty report receipt")
		}
		receipts = append(receipts, receipt)
		return receipt
	}

	implementers := map[string]composedWorker{}
	for range len(changes) + 1 {
		worker := start(claim.RoleImplementer)
		snapshot := nativeParallelSnapshot(f, "implementer-"+worker.start.Attempt, issue.Key)
		attempt := nativeParallelAttempt(t, snapshot, worker.start.Attempt)
		implementers[attempt.Task] = worker
	}
	preparation, found := implementers[prerequisite]
	if !found {
		t.Fatalf("the scheduler did not start the unrelated prerequisite %s", prerequisite)
	}
	for _, change := range changes {
		worker, found := implementers[change.id]
		if !found {
			t.Fatalf("the scheduler did not start implementation %s", change.id)
		}
		pull := change.pull
		nativeParallelAssertPlacement(t, nativeParallelSnapshot(f, "implement-"+change.id, issue.Key), worker, pull.number, pull.head)
		receipt := remember(f.report(worker, report.Facts{Summary: "Published " + change.id, Commit: pull.head, Body: "{}", PullRequest: pull.result()}))
		change.producer = nativeParallelAttempt(t, nativeParallelSnapshot(f, "producer-"+change.id, issue.Key), worker.start.Attempt)
		if change.producer.Report == nil || change.producer.Report.ID != receipt.ID ||
			!receipt.ForLaunch(issue.Key, worker.start.Attempt, worker.start.Launch, worker.start.Session) {
			t.Fatalf("the producer's standing report does not match its worker's receipt: %+v, want %+v", change.producer.Report, receipt)
		}
	}
	beforeReviews := nativeParallelSnapshot(f, "before-review-passes", issue.Key)
	if slices.ContainsFunc(beforeReviews.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Serves != nil && (slot.Role == "merger" || slot.Role == "tester")
	}) {
		t.Fatalf("a generated merger or production check escaped before review: %+v", beforeReviews.Tasks)
	}
	for range changes {
		worker := start(claim.RoleReviewer)
		snapshot := nativeParallelSnapshot(f, "reviewer-"+worker.start.Attempt, issue.Key)
		attempt := nativeParallelAttempt(t, snapshot, worker.start.Attempt)
		i := slices.IndexFunc(changes, func(change *nativeParallelChange) bool { return attempt.Task == "review-"+change.id })
		if i < 0 {
			t.Fatalf("unassigned reviewer started: %+v", attempt)
		}
		change := changes[i]
		nativeParallelAssertPlacement(t, snapshot, worker, change.pull.number, change.pull.head)
		if !slices.Equal(attempt.Inputs, []dispatch.WorkflowInput{{Attempt: change.producer.ID, Attests: true}}) {
			t.Fatalf("the review attested a different producer: %+v", attempt.Inputs)
		}
		producer := change.producer.Report
		for _, want := range []string{
			fmt.Sprintf("Assigned pull request: %s#%d.", composedSourceRepo, change.pull.number),
			fmt.Sprintf("Use %s at revision %s.", composedSourceRepo, change.pull.head),
			fmt.Sprintf("Input report %s (attempt %s, launch %d).", producer.ID, producer.Run, producer.Launch),
		} {
			if !slices.Contains(worker.start.ReviewEvidence, want) {
				t.Fatalf("review worker %s did not receive %q: %q", worker.start.Attempt, want, worker.start.ReviewEvidence)
			}
		}
		accepted := remember(f.report(worker, report.Facts{Summary: "Reviewed " + change.id, Commit: change.pull.head, Verdict: "pass", Body: "{}"}))
		standing := nativeParallelAttempt(t, nativeParallelSnapshot(f, "reviewed-"+change.id, issue.Key), accepted.Run)
		if !standing.PassStands || standing.Report == nil || standing.Report.ID != accepted.ID ||
			!slices.Equal(standing.Independent, []string{change.producer.TaskKey}) {
			t.Fatalf("independent review for %s did not stand: %+v", change.id, standing)
		}
	}
	for range changes {
		worker := start(claim.RoleMerger)
		snapshot := nativeParallelSnapshot(f, "merger-"+worker.start.Attempt, issue.Key)
		attempt := nativeParallelAttempt(t, snapshot, worker.start.Attempt)
		i := slices.IndexFunc(changes, func(change *nativeParallelChange) bool {
			return slices.Contains(attempt.Inputs, dispatch.WorkflowInput{Attempt: change.producer.ID})
		})
		if i < 0 || changes[i].merger.start.Attempt != "" {
			t.Fatalf("merger was not assigned to one original producer: %+v", attempt)
		}
		change := changes[i]
		change.mergeSlot = nativeParallelDuty(t, snapshot, "merger", change.producer.TaskKey)
		if change.mergeSlot.Attempt != worker.start.Attempt {
			t.Fatalf("merger received the wrong generated slot: %+v", change.mergeSlot)
		}
		bound := nativeParallelAssertPlacement(t, snapshot, worker, change.pull.number, change.pull.head)
		pullID, ok := change.pull.object["id"].(float64)
		if !ok || pullID <= 0 {
			t.Fatalf("the fixture's pull request %d has no provider ID", change.pull.number)
		}
		if !slices.ContainsFunc(bound.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == worker.start.Launch && launch.Session == worker.start.Session &&
				launch.Placement != nil && launch.Placement.RepositoryID == nativeParallelRepositoryID &&
				launch.Placement.PullID == int64(pullID)
		}) {
			t.Fatalf("merger %s launch %d did not bind provider IDs %d/%d of the original pull",
				worker.start.Attempt, worker.start.Launch, nativeParallelRepositoryID, int64(pullID))
		}
		change.merger = worker
	}

	closePosts := func() []proxyRecord {
		var posts []proxyRecord
		for _, call := range f.proxy.since(t, 0) {
			if call.Method == http.MethodPost && call.Route == "/api/v2/issues/"+issue.Key+"/close" {
				posts = append(posts, call)
			}
		}
		return posts
	}
	assertOpen := func(label, pending string) {
		t.Helper()
		state := f.readClose(label, issue.Key)
		posts := closePosts()
		composedCapture(t, f.name+"-"+label+"-close-posts.json", posts)
		if state.State != "open" || state.Disposition != nil || slices.ContainsFunc(posts, func(call proxyRecord) bool {
			return call.Status/100 == 2
		}) || slices.ContainsFunc(scratchEventsOf(t, f.board.base, issue.Key), func(event scratchEvent) bool {
			return event.Type == "issue.closed"
		}) {
			t.Fatalf("%s: Dispatch accepted a close before both production passes stood: state=%+v requests=%+v", label, state, posts)
		}
		if pending != "" && !slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == "CLOSE_CHECK_PENDING" && blocker.Count == 1 && slices.Equal(blocker.Keys, []string{pending})
		}) {
			t.Fatalf("%s: Dispatch did not name the one still-pending production check %s: %+v", label, pending, state)
		}
		if pending != "" && slices.ContainsFunc(posts, func(call proxyRecord) bool {
			return call.Code == "CLOSE_CHECK_PENDING"
		}) {
			t.Fatalf("%s: the scheduler posted close while the production check %s was still pending: %+v", label, pending, posts)
		}
	}
	first, second := changes[firstIndex], changes[1-firstIndex]
	remedy := f.home.architectToken(issue.Key)
	remedySession := f.home.architects[issue.Key].session
	var verification, earlierC1, laterC1 string
	const currentC1 = `:::check{#c1 when="before_merge" surface="cli" run="Verify the current protected pull head."}`
	earlierC1Block := fmt.Sprintf(
		`:::check{#c1 when="before_merge" surface="cli" run="Verify the first protected pull head." branches=%q}`,
		first.pull.branch)
	assertMergeRefused := func(change *nativeParallelChange, label string) {
		t.Helper()
		pull := change.pull
		status, answer := nativeParallelMergeRequest(f, pull)
		if status != http.StatusMethodNotAllowed || !strings.Contains(string(answer), "Required approval is missing") ||
			f.gitHome.Head(t, "main") != base {
			t.Fatalf("%s %s changed the protected ref or was refused for the wrong reason: HTTP %d %s", change.id, label, status, answer)
		}
		composedCapture(t, f.name+"-"+change.id+"-"+label+".json", map[string]any{
			"pull": pull.number, "head": pull.head, "base": base, "status": status, "response": json.RawMessage(answer),
		})
	}
	for _, change := range []*nativeParallelChange{first, second} {
		assertMergeRefused(change, "merge-refusal")
		github.approve(change.pull, composedPersonReview(initialBase, "APPROVED", int64(800+change.pull.number)))
		assertMergeRefused(change, "stale-approval-refusal")
	}
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/collaborators/fixture-writer/permission",
		map[string]any{"permission": "write", "user": map[string]string{"login": "fixture-writer"}})
	for index, change := range []*nativeParallelChange{first, second} {
		pull := change.pull
		approval := composedPersonReview(pull.head, "APPROVED", int64(900+pull.number))
		github.approve(pull, approval)
		f.postComposedGitHubReview(listener, pull, "submitted", approval)
		status, answer := dispatchAnswerWith(t, f.home.github, http.MethodGet, pull.path()+"/reviews", nil, func(*http.Request) {})
		var observed []githubReviewAnswer
		err := json.Unmarshal(answer, &observed)
		at := slices.IndexFunc(observed, func(review githubReviewAnswer) bool {
			return review.ID == approval.ID && review.State == "APPROVED" && review.CommitID == pull.head &&
				review.User.Login == approval.User.Login
		})
		if status != http.StatusOK || err != nil || at < 0 {
			t.Fatalf("GitHub did not return the exact approving review for %s: HTTP %d %s (%v)", change.id, status, answer, err)
		}
		composedCapture(t, f.name+"-"+change.id+"-github-approval.json", observed[at])
		if index == 0 {
			assertMergeRefused(second, "sibling-approval-refusal")
		}
		change.landed = nativeParallelLand(f, listener, pull, base, change.id)
		base = change.landed.Merge
		if index == 0 {
			merged := pull.result()
			merged.MergeCommit = base
			mergeReceipt := remember(f.submitWorkerReport(change.merger, composedWorkerReportInput{Replay: true,
				Facts: report.Facts{Summary: "Merged " + change.id, Commit: pull.head, PullRequest: merged}}))
			if mergeReceipt.PullRequest == nil || mergeReceipt.PullRequest.Repository != composedSourceRepo ||
				mergeReceipt.PullRequest.Number != pull.number || mergeReceipt.PullRequest.MergeCommit != base {
				t.Fatalf("the merger did not report the observed protected merge: %+v", mergeReceipt)
			}
		}
		change.tester = start(claim.RoleTester)
		snapshot := nativeParallelSnapshot(f, "production-start-"+change.id, issue.Key)
		change.checkSlot = nativeParallelDuty(t, snapshot, "tester", change.producer.TaskKey)
		if change.checkSlot.Attempt != change.tester.start.Attempt || *change.checkSlot.MergeOccurrence != *change.mergeSlot.MergeOccurrence {
			t.Fatalf("production started under a different merge occurrence: merger=%+v production=%+v", change.mergeSlot, change.checkSlot)
		}
		check := nativeParallelAssertPlacement(t, snapshot, change.tester, pull.number, base)
		if check.Definition.Type != "production" || !slices.Equal(check.Inputs, []dispatch.WorkflowInput{{Attempt: change.producer.ID}}) ||
			check.Report != nil || check.PassStands || !nativeParallelAttempt(t, snapshot, change.producer.ID).Delivered {
			t.Fatalf("production launch is not pending on its delivered producer: %+v", check)
		}
		if index == 0 {
			if nativeParallelAttempt(t, snapshot, second.producer.ID).Delivered || nativeParallelProductionCount(snapshot) != 1 {
				t.Fatalf("the first merge delivered or created production work for its open sibling: %+v", snapshot.Tasks)
			}
			if held := f.workflow("before-unrelated-prerequisite", issue.Key).slot(t, unrelated); held.Ready || held.Attempt != "" {
				t.Fatalf("the unrelated task started before its own prerequisite: %+v", held)
			}
			prepared := remember(f.report(preparation, report.Facts{Summary: "Prepared unrelated work", Commit: initialBase, Body: "{}"}))
			if prepared.PullRequest != nil {
				t.Fatalf("the unmarked prerequisite acquired a pull request: %+v", prepared)
			}
			worker := start(claim.RoleImplementer)
			f.assertStart(worker, issue.Key, f.workflow("independent-start", issue.Key).slot(t, unrelated))
			unrelatedAttempt := nativeParallelAttempt(t, nativeParallelSnapshot(f, "unrelated-inputs", issue.Key), worker.start.Attempt)
			if !slices.Equal(unrelatedAttempt.Inputs, []dispatch.WorkflowInput{{Attempt: prepared.Run}}) {
				t.Fatalf("the unrelated task did not start with only its own prerequisite: %+v", unrelatedAttempt.Inputs)
			}
			if pending := nativeParallelAttempt(t, nativeParallelSnapshot(f, "production-still-pending", issue.Key), check.ID); pending.Report != nil || pending.PassStands {
				t.Fatalf("the unrelated task started after production settled: %+v", pending)
			}
			completed := remember(f.report(worker, report.Facts{Summary: "Completed unrelated work", Commit: base, Body: "{}"}))
			if completed.PullRequest != nil {
				t.Fatalf("the explicitly nonmerging task acquired a pull request: %+v", completed)
			}
		} else {
			nativeParallelReplayFinalization(f, issue.Key, change.landed)
			assertOpen("both-merges-first-pass-only", change.checkSlot.Key)
			if revised := f.home.writeDocument(issue.Key, "verification.md",
				currentC1+"\nVerify the current protected pull head before Close.\n:::\n"); revised != verification {
				t.Fatalf("later Verification version changed artifact: got %s, want %s", revised, verification)
			}
			f.home.approve(verification)
			nativeParallelRequireC1(f, issue.Key, verification, "current-c1-pending", second, "")
		}
		change.checkReceipt = remember(f.submitWorkerReport(change.tester, composedWorkerReportInput{Replay: true,
			Facts: report.Facts{Summary: "Verified " + change.id + " on the protected base", Commit: base, Verdict: "pass", Body: "{}"}}))
		nativeParallelAssertStanding(f, issue.Key, change)
		if index == 0 {
			assertOpen("first-production-pass", "")
			verification = f.home.uploadDocument(issue.Key, "verification.md",
				earlierC1Block+"\nVerify the protected pull head before Close.\n:::\n")
			f.home.approve(verification)
			earlierC1 = nativeParallelRecordC1(f, issue.Key, first)
			nativeParallelRequireC1(f, issue.Key, verification, "earlier-c1-passed", first, earlierC1)
		}
	}
	if first.landed.Merge == second.landed.Merge || first.tester.start.Claim == second.tester.start.Claim ||
		first.tester.start.Session == second.tester.start.Session || first.checkReceipt.ID == second.checkReceipt.ID ||
		first.checkSlot.Key == second.checkSlot.Key || *first.checkSlot.MergeOccurrence == *second.checkSlot.MergeOccurrence {
		t.Fatalf("the two deliveries share a result or tester identity: %+v %+v", first.checkReceipt, second.checkReceipt)
	}
	pending := f.readClose("c1-still-pending", issue.Key)
	if pending.State != "open" || pending.Disposition != nil || pending.Revision == nil || !slices.ContainsFunc(pending.Blockers, func(blocker composedCloseBlocker) bool {
		return blocker.Rule == "CLOSE_CHECK_PENDING" && slices.Contains(blocker.Keys, "c1")
	}) {
		t.Fatalf("both production passes stood without a pending c1 at the other pull head: %+v", pending)
	}
	nativeParallelAwaitHeldClose(f, issue.Key, *pending.Revision, remedy, remedySession, closePosts)
	laterC1 = nativeParallelRecordC1(f, issue.Key, second)
	nativeParallelRequireC1(f, issue.Key, verification, "current-c1-passed", second, laterC1)
	var closed composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the scheduler to close after both production passes and the current c1 pass", func() bool {
		closed = f.readClose("automatic-close", issue.Key)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil ||
		closed.Request.Actor != actor || closed.Request.Outcome != "closed" || closed.Request.RequestID == "" ||
		closed.Request.Issue != issue.Key || closed.Request.ExpectedRevision == nil {
		t.Fatalf("Dispatch did not retain the daemon's verified close: %+v", closed)
	}
	closeEvent := f.verifiedCloseEvent(issue.Key, closed.Request.RequestID, actor)
	var sealed time.Time
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "one local end from the verified Close event", func() bool {
		local := nativeParallelLocalCloseRead(f, issue.Key, remedy, remedySession)
		if local.EndedRuns > 1 || local.TotalRuns != 1 {
			t.Fatalf("the verified Close changed the original local run population: %+v", local)
		}
		if local.Sealed == nil || local.Status != record.DoneStatus || local.EndedRuns != 1 || local.DoneRuns != 1 {
			return false
		}
		sealed = *local.Sealed
		composedCapture(t, f.name+"-c1-after-local-close.json", local)
		return true
	})
	nativeParallelReplayFinalization(f, issue.Key, second.landed)
	if after := f.readClose("after-replay", issue.Key); after.Request == nil || after.Request.RequestID != closed.Request.RequestID ||
		!after.Request.AnsweredAt.Equal(closed.Request.AnsweredAt) || f.verifiedCloseEvent(issue.Key, closed.Request.RequestID, actor) != closeEvent {
		t.Fatalf("delivery replay changed the close receipt or event: before=%+v after=%+v", closed, after)
	}
	if local := nativeParallelLocalCloseRead(f, issue.Key, remedy, remedySession); local.Sealed == nil ||
		!local.Sealed.Equal(sealed) || local.EndedRuns != 1 || local.DoneRuns != 1 || local.TotalRuns != 1 {
		t.Fatalf("replaying verified delivery changed the local seal or ended another run: %+v", local)
	}
	nativeParallelRequireC1(f, issue.Key, verification, "current-c1-after-close", second, laterC1)
	posts := closePosts()
	composedCapture(t, f.name+"-scheduler-close-posts.json", posts)
	var accepted, closedEvents int
	var closeSeq int64
	productionEvents := make(map[report.Wake][]int64)
	c1Events := make(map[string]int64)
	for _, call := range posts {
		if call.Status/100 == 2 {
			accepted++
		}
	}
	for _, event := range scratchEventsOf(t, f.board.base, issue.Key) {
		if event.Type == "issue.closed" {
			closedEvents++
			closeSeq = event.Seq
		}
		if event.Type == "result.recorded" {
			var result struct {
				ID     string `json:"result_id"`
				Commit string `json:"commit_sha"`
			}
			if err := json.Unmarshal(event.Payload, &result); err != nil {
				t.Fatal(err)
			}
			if result.ID == earlierC1 || result.ID == laterC1 {
				head := first.landed.Head
				if result.ID == laterC1 {
					head = second.landed.Head
				}
				if result.Commit != head || c1Events[result.ID] != 0 {
					t.Fatalf("c1 receipt %s was recorded twice or at a different pull head: %+v", result.ID, result)
				}
				c1Events[result.ID] = event.Seq
			}
		}
		if event.Type == report.Event {
			var wake report.Wake
			if err := json.Unmarshal(event.Payload, &wake); err != nil {
				t.Fatal(err)
			}
			productionEvents[wake] = append(productionEvents[wake], event.Seq)
		}
	}
	if accepted != 1 || closedEvents != 1 {
		t.Fatalf("want one accepted scheduler close and one issue.closed event after replay, got %d and %d: %+v", accepted, closedEvents, posts)
	}
	firstC1, secondC1 := c1Events[earlierC1], c1Events[laterC1]
	if firstC1 <= 0 || firstC1 >= secondC1 || secondC1 > *closed.Request.ExpectedRevision || secondC1 >= closeSeq {
		t.Fatalf("the verified Close did not follow both exact c1 results in their submitted order: events %v, Close %+v", c1Events, closed.Request)
	}
	final := nativeParallelSnapshot(f, "final-workflow", issue.Key)
	if final.Open || final.Status != "done" || nativeParallelProductionCount(final) != 2 {
		t.Fatalf("closed issue did not preserve exactly two production duties: %+v", final)
	}
	outsideMerger := nativeParallelAttempt(t, final, second.merger.start.Attempt)
	if outsideMerger.Report != nil {
		t.Fatalf("the outside merge acquired a merger report before verified close: %+v", outsideMerger.Report)
	}
	composedCapture(t, f.name+"-outside-merge.json", map[string]any{
		"change": second.id, "merge": second.landed.Merge, "merger_attempt": outsideMerger.ID,
		"close_request": closed.Request.RequestID,
	})
	for _, change := range changes {
		nativeParallelAssertStanding(f, issue.Key, change)
		receipt := change.checkReceipt
		sequences := productionEvents[report.Wake{Run: receipt.Run, Receipt: receipt.ID}]
		if len(sequences) != 1 || sequences[0] <= 0 || sequences[0] > *closed.Request.ExpectedRevision || sequences[0] >= closeSeq {
			t.Fatalf("close at revision %d (event sequence %d) did not follow exactly one production result %s: sequences %v",
				*closed.Request.ExpectedRevision, closeSeq, receipt.ID, sequences)
		}
	}
	f.finish(starts, receipts)
}

func nativeParallelRecordC1(f *composedOutside, issue string, change *nativeParallelChange) string {
	t := f.t
	t.Helper()
	status, body := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
		"check": "c1", "verdict": "pass", "commit": change.landed.Head,
		"observed":         "The exact protected pull head passes its check.",
		"negative_control": "A pass at the other pull head does not satisfy this subject.",
	}, asPerson)
	var answer struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &answer); status != http.StatusCreated || err != nil || answer.Result.ID == "" {
		t.Fatalf("record c1 for pull %d at %s: HTTP %d %s (%v)", change.landed.Number, change.landed.Head, status, body, err)
	}
	composedCapture(t, f.name+"-"+change.id+"-c1-result.json", json.RawMessage(body))
	return answer.Result.ID
}

func nativeParallelRequireC1(f *composedOutside, issue, verification, label string, change *nativeParallelChange, pass string) {
	t := f.t
	t.Helper()
	body := f.call(label, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, http.StatusOK)
	var results dispatch.IssueResults
	if err := json.Unmarshal(body, &results); err != nil || results.Issue != issue || results.VerificationArtifactID != verification {
		t.Fatalf("%s did not read the current Verification results of %s: %s (%v)", label, issue, body, err)
	}
	index := slices.IndexFunc(results.Checks, func(check dispatch.CheckBlock) bool { return check.BlockID == "c1" })
	if index < 0 || results.Checks[index].When != dispatch.CheckBeforeMerge {
		t.Fatalf("%s: no current before-merge c1 in %+v", label, results.Checks)
	}
	check := results.Checks[index].PassStands
	pull := change.landed
	if len(check.Subjects) != 1 {
		t.Fatalf("%s: c1 should have one effective protected pull head: %+v", label, check.Subjects)
	}
	subject := check.Subjects[0]
	basis := subject.Basis
	if basis.Kind != dispatch.CheckBasisPullRequest || !basis.Merged || basis.PullRequest == nil ||
		*basis.PullRequest != pull.Number || (basis.Repo != "" && !strings.EqualFold(basis.Repo, pull.Repository)) || basis.Commit != pull.Head {
		t.Fatalf("%s: c1 does not use pull %d at its exact head %s: %+v", label, pull.Number, pull.Head, check)
	}
	if pass == "" {
		if check.Answer == dispatch.PassStandsYes || subject.Answer != dispatch.PassStandsNo ||
			subject.Reason != dispatch.PassStandsReasonNoResult || len(subject.Results) != 0 {
			t.Fatalf("%s: c1 borrowed a result from a different head: %+v", label, check)
		}
	} else if check.Answer != dispatch.PassStandsYes || subject.Answer != dispatch.PassStandsYes ||
		!slices.Equal(subject.Results, []string{pass}) {
		t.Fatalf("%s: c1 did not retain result %s for pull %d: %+v", label, pass, pull.Number, check)
	}
}

type nativeParallelLocalClose struct {
	Status     string     `json:"status"`
	Sealed     *time.Time `json:"sealed"`
	TotalRuns  int        `json:"total_runs"`
	EndedRuns  int        `json:"ended_runs"`
	DoneRuns   int        `json:"done_runs"`
	RemedyLive bool       `json:"remedy_live"`
}

func nativeParallelLocalCloseRead(f *composedOutside, issue string, remedy claim.Token, session string) nativeParallelLocalClose {
	t := f.t
	t.Helper()
	var local nativeParallelLocalClose
	if err := f.home.pool.QueryRow(t.Context(), `
		select i.status, i.closed_on_checks_at,
			(select count(*) from flow_runs where issue = i.key and project = i.project),
			(select count(*) from flow_runs where issue = i.key and project = i.project and ended_at is not null),
			(select count(*) from flow_runs where issue = i.key and project = i.project and ended_at is not null and ended_by = 'done'),
			exists (select 1 from claims where issue = i.key and token = $2 and session = $3
				and locator is not null and not over and process_ended_generation is distinct from generation
				and state in ('ready', 'working', 'idle'))
		from issues i where i.key = $1`, issue, string(remedy), session).Scan(
		&local.Status, &local.Sealed, &local.TotalRuns, &local.EndedRuns, &local.DoneRuns, &local.RemedyLive); err != nil {
		t.Fatalf("read local close and original remedy of %s: %v", issue, err)
	}
	return local
}

func nativeParallelAwaitHeldClose(f *composedOutside, issue string, revision int64, remedy claim.Token, session string, posts func() []proxyRecord) {
	t := f.t
	t.Helper()
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the original automatic Close row to settle behind c1", func() bool {
		if calls := posts(); len(calls) != 0 {
			composedCapture(t, f.name+"-c1-premature-close-posts.json", calls)
			t.Fatalf("the daemon sent Close while the current protected head lacked an exact c1 pass: %+v", calls)
		}
		var decided, pending bool
		err := f.home.pool.QueryRow(t.Context(), `
			select exists (select 1 from processed_events where source = 'automatic-close'
				and split_part(event_id, '/', 1) = $1 and split_part(event_id, '/', 3)::bigint >= $2),
			exists (select 1 from outbox where issue = $1 and kind = $3 and payload->>'kind' = $4)`,
			issue, revision, record.OutboxKindDispatchStatus, record.CloseStatusRow).Scan(&decided, &pending)
		if err != nil {
			t.Fatal(err)
		}
		return decided && !pending
	})
	local := nativeParallelLocalCloseRead(f, issue, remedy, session)
	composedCapture(t, f.name+"-c1-while-held-local.json", local)
	composedCapture(t, f.name+"-c1-while-held-close-posts.json", posts())
	if local.Status == record.DoneStatus || local.Sealed != nil || local.TotalRuns != 1 || local.EndedRuns != 0 ||
		!local.RemedyLive || len(posts()) != 0 {
		t.Fatalf("missing c1 retired or sealed the original local run or remedy: %+v, Close POSTs %+v", local, posts())
	}
}

func nativeParallelSnapshot(f *composedOutside, label, issue string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	body := f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal(body, &snapshot); err != nil || snapshot.Issue != issue || snapshot.Tasks == nil || snapshot.Attempts == nil {
		f.t.Fatalf("read the complete workflow for %s: %s (%v)", issue, body, err)
	}
	return snapshot
}

func nativeParallelAttempt(t *testing.T, snapshot dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
	t.Helper()
	if attempt, ok := taskAttemptOf(snapshot, id); ok {
		return attempt
	}
	t.Fatalf("Dispatch did not enumerate attempt %s for %s", id, snapshot.Issue)
	return dispatch.WorkflowAttempt{}
}

func nativeParallelDuty(t *testing.T, snapshot dispatch.WorkflowSnapshot, role, serves string) dispatch.WorkflowTaskSlot {
	t.Helper()
	var duties []dispatch.WorkflowTaskSlot
	for _, slot := range snapshot.Tasks {
		if slot.Role == role && slot.Serves != nil && *slot.Serves == serves {
			duties = append(duties, slot)
		}
	}
	if len(duties) != 1 || duties[0].MergeOccurrence == nil || *duties[0].MergeOccurrence == "" {
		t.Fatalf("want one %s duty for %s, got %+v", role, serves, duties)
	}
	return duties[0]
}

func nativeParallelProductionCount(snapshot dispatch.WorkflowSnapshot) int {
	count := 0
	for _, slot := range snapshot.Tasks {
		if slot.Role == "tester" && slot.Serves != nil {
			count++
		}
	}
	return count
}

func nativeParallelAssertPlacement(t *testing.T, snapshot dispatch.WorkflowSnapshot, worker composedWorker, pull int, revision string) dispatch.WorkflowAttempt {
	t.Helper()
	attempt := nativeParallelAttempt(t, snapshot, worker.start.Attempt)
	if attempt.TaskKey != worker.start.Task || attempt.TeamIssue != worker.start.TeamIssue && attempt.TeamIssue != "" ||
		!slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == worker.start.Launch && launch.Session == worker.start.Session && launch.Placement != nil &&
				launch.Placement.Repository == composedSourceRepo && launch.Placement.PullRequest == pull && launch.Placement.Revision == revision
		}) {
		t.Fatalf("launch %+v was not bound to %s pull %d at %s: %+v", worker.start, composedSourceRepo, pull, revision, attempt)
	}
	return attempt
}

func nativeParallelAssertStanding(f *composedOutside, issue string, change *nativeParallelChange) {
	f.t.Helper()
	view := nativeParallelSnapshot(f, "production-standing-"+change.id, issue)
	check := nativeParallelAssertPlacement(f.t, view, change.tester, change.pull.number, change.landed.Merge)
	receipt := change.checkReceipt
	if !check.PassStands || check.Decision != "pass" || check.Report == nil || check.Report.ID != receipt.ID ||
		check.Report.Commit != change.landed.Merge || check.Report.Verdict != "pass" ||
		!check.Report.ForLaunch(issue, check.ID, change.tester.start.Launch, change.tester.start.Session) {
		f.t.Fatalf("production receipt %s did not stand at merge %s on its own tester: %+v", receipt.ID, change.landed.Merge, check)
	}
}

const nativeParallelRepositoryID int64 = 81

type nativeParallelGitHub struct {
	mu      sync.Mutex
	repo    *githubtest.GitRepo
	reviews githubReviews
	pulls   map[string]composedPull
	merged  map[string]bool
}

func (g *nativeParallelGitHub) add(pull composedPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[pull.path()] = pull
}

func (g *nativeParallelGitHub) approve(pull composedPull, approval githubReviewAnswer) {
	g.reviews.mu.Lock()
	defer g.reviews.mu.Unlock()
	if g.reviews.taken == nil {
		g.reviews.taken = make(map[string][]githubReviewAnswer)
	}
	g.reviews.taken[pull.path()] = append(g.reviews.taken[pull.path()], approval)
}

func (g *nativeParallelGitHub) serve(w http.ResponseWriter, req *http.Request) bool {
	const repository = "/repos/" + composedSourceRepo
	if req.Method == http.MethodGet && req.URL.Path == repository {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": nativeParallelRepositoryID, "full_name": composedSourceRepo, "default_branch": "main"})
		return true
	}
	if g.reviews.serve(w, req) {
		return true
	}
	path, mergedRoute := strings.CutSuffix(req.URL.Path, "/merge")
	if req.Method != http.MethodPut || !mergedRoute || !strings.HasPrefix(path, repository+"/pulls/") {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	answer := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}
	pull, found := g.pulls[path]
	var input struct {
		SHA    string `json:"sha"`
		Method string `json:"merge_method"`
	}
	if !found || pull.base != "main" || g.merged[path] {
		answer(http.StatusConflict, map[string]string{"message": "Expected an open pull to the protected base"})
		return true
	}
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.SHA != pull.head || input.Method != "merge" {
		answer(http.StatusConflict, map[string]string{"message": "Expected the exact assigned head and merge method"})
		return true
	}
	g.reviews.mu.Lock()
	approved := slices.ContainsFunc(g.reviews.taken[path], func(review githubReviewAnswer) bool {
		return review.User.Login == "fixture-writer" && review.State == "APPROVED" && review.CommitID == input.SHA
	})
	g.reviews.mu.Unlock()
	if !approved {
		answer(http.StatusMethodNotAllowed, map[string]string{"message": "Required approval is missing"})
		return true
	}
	out := httptest.NewRecorder()
	gitMerge := httptest.NewRequest(http.MethodPost, repository+"/merges", strings.NewReader(fmt.Sprintf(`{"base":"main","head":%q}`, input.SHA)))
	if !g.repo.Handler(out, gitMerge) || out.Code != http.StatusCreated {
		answer(http.StatusConflict, map[string]string{"message": "Protected ref write failed: " + out.Body.String()})
		return true
	}
	var result nativeParallelMergeAnswer
	if err := json.Unmarshal(out.Body.Bytes(), &result); err != nil || result.SHA == "" {
		answer(http.StatusBadGateway, map[string]string{"message": "Repository did not return the merge commit"})
		return true
	}
	g.merged[path] = true
	result.Merged = true
	answer(http.StatusOK, result)
	return true
}

type nativeParallelMergeAnswer struct {
	SHA     string `json:"sha"`
	Merged  bool   `json:"merged"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

func nativeParallelMergeRequest(f *composedOutside, pull composedPull) (int, []byte) {
	f.t.Helper()
	return dispatchAnswerWith(f.t, f.home.github, http.MethodPut, pull.path()+"/merge",
		map[string]string{"sha": pull.head, "merge_method": "merge"}, func(*http.Request) {})
}

func nativeParallelLand(f *composedOutside, listener *statesListener, pull composedPull, base, label string) composedFinalization {
	t := f.t
	t.Helper()
	status, raw := nativeParallelMergeRequest(f, pull)
	var merged nativeParallelMergeAnswer
	if err := json.Unmarshal(raw, &merged); err != nil || status != http.StatusOK || !merged.Merged || merged.SHA == "" ||
		len(merged.Parents) != 2 || merged.Parents[0].SHA != base || merged.Parents[1].SHA != pull.head || f.gitHome.Head(t, "main") != merged.SHA {
		t.Fatalf("protected route did not merge #%d at %s onto %s: HTTP %d %s (%v)", pull.number, pull.head, base, status, raw, err)
	}
	composedCapture(t, f.name+"-"+label+"-git-write.json", merged)
	object := maps.Clone(pull.object)
	originalBase, ok := object["base"].(map[string]any)
	if !ok {
		t.Fatalf("the original pull #%d has no base object: %+v", pull.number, object)
	}
	baseObject := maps.Clone(originalBase)
	baseObject["sha"] = base
	object["base"] = baseObject
	now := time.Now().UTC().Format(time.RFC3339Nano)
	object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, merged.SHA
	object["merged_at"], object["closed_at"], object["updated_at"] = now, now, now
	f.deliveryObservation(listener, "closed", pull, object)
	want := composedFinalization{Repository: composedSourceRepo, Number: pull.number, Head: pull.head, Merge: merged.SHA,
		State: "merged", Base: "main", Protected: true}
	var finalized scratchEvent
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "Dispatch's exact protected finalization of "+label, func() bool {
		for _, event := range scratchEventsOf(t, f.board.base, pull.issue) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var result composedFinalization
			if err := json.Unmarshal(event.Payload, &result); err != nil {
				t.Fatal(err)
			}
			if result == want && event.ID > 0 && event.Actor == (scratchActor{Kind: "system", ID: "pull-request-finalized"}) {
				finalized = event
				return true
			}
		}
		return false
	})
	composedCapture(t, f.name+"-"+label+"-finalization.json", finalized)
	want.Evidence = fmt.Sprint(finalized.ID)
	return want
}

func nativeParallelReplayFinalization(f *composedOutside, issue string, merge composedFinalization) {
	t := f.t
	t.Helper()
	js, err := jetstream.New(testnats.Connect(t, f.board.natsURL))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	subject := "notifications.dispatch.issue." + f.home.cfg.Project + "." + issue + ".pull_request.finalized"
	var event *jetstream.RawStreamMsg
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the durable finalization message for "+merge.Merge, func() bool {
		message, err := stream.GetLastMsgForSubject(t.Context(), subject)
		if err != nil {
			return false
		}
		var envelope struct {
			SourceEventID string `json:"source_event_id"`
		}
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.SourceEventID == merge.Evidence {
			event = message
		}
		return event != nil
	})
	ack, err := js.Publish(t.Context(), subject, event.Data)
	if err != nil || ack.Duplicate || ack.Sequence <= event.Sequence {
		t.Fatalf("replay did not reach the real daemon stream: %+v (%v)", ack, err)
	}
	dispatchHandled(t, js, f.home.cfg.Project, ack.Sequence)
	f.t.Logf("replayed protected finalization %s for %s through stream sequence %d", merge.Evidence, merge.Merge, ack.Sequence)
}
