//go:build testhooks

package workflow_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	apidelivery "github.com/cybermonklabs/legion/dispatch/internal/api/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/cievents/cieventstest"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/poolguard"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

const (
	partsFirstPull = apitest.SettlementPull - 1
	partsFirstHead = "00112233445566778899aabbccddeeff00112233"
	partsLastPull  = apitest.SettlementPull + 1
	partsLastHead  = "89abcdef0123456789abcdef0123456789abcdef"
	partsChecks    = 30
)

type taskPartsRig struct {
	testserver.TaskSettlementFixture
	document string
	callers  *store.LeaseCallers
	settles  int
	limit    int
}

func newTaskPartsRig(t *testing.T, tasks ...map[string]any) *taskPartsRig {
	t.Helper()
	rig := &taskPartsRig{TaskSettlementFixture: testserver.NewTaskSettlementFixture(t, tasks...)}
	for pull, head := range map[int]string{partsFirstPull: partsFirstHead, partsLastPull: partsLastHead} {
		rig.ServeTaskPullIdentity(apitest.SettlementRepo, pull)
		apitest.WriteHead(t, rig.Database, apitest.SettlementRepo, pull, head, "open", rig.Issue.Key)
		apitest.VerifyFixturePullRepository(t, rig.Database, apitest.SettlementRepo, pull)
	}
	rig.upload(t, partsChecks)
	callers, err := rig.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	rig.callers = callers
	return rig
}

func (r *taskPartsRig) upload(t *testing.T, checks int) {
	t.Helper()
	var blocks strings.Builder
	for n := 1; n <= checks; n++ {
		blocks.WriteString(apitest.CheckStatesBlock(taskPartsCheck(n), apitest.CiCheckOrdinary, "The server keeps the rule "+taskPartsCheck(n)+" names.") + "\n")
	}
	r.document = apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+r.Issue.Key, "verification.md", blocks.String()).Artifact.ID
	testserver.AwaitSettledDocuments(t, r.Database)
}

func taskPartsCheck(n int) string { return fmt.Sprintf("n%03d", n) }

func (r *taskPartsRig) results(t *testing.T, head, verdict string, from, to int) {
	t.Helper()
	apitest.SeedExec(t, r.Database, "store results", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, $3::text,
			case when $3::text = 'fail' then 1 else 0 end, '{"kind":"user","id":"alice"}'::jsonb
		from document_blocks where artifact_id = $4::uuid and block_id between $5 and $6`,
		r.Issue.Key, head, verdict, r.document, taskPartsCheck(from), taskPartsCheck(to))
	apitest.SeedExec(t, r.Database, "owe a settle", `select check_states_owe($1)`, r.Issue.Key)
}

func (r *taskPartsRig) passAt(t *testing.T, heads ...string) {
	t.Helper()
	for _, head := range heads {
		r.results(t, head, "pass", 1, partsChecks)
	}
}

func (r *taskPartsRig) changeScope(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, r.Database, "owe the issue a new pull scope", `select check_scope_owe_issue($1)`, r.Issue.Key)
	if len(r.ScopeMarks(t)) == 0 {
		t.Fatal("precondition: the issue has no scope mark")
	}
}

func (r *taskPartsRig) settle(t *testing.T, between func(part int, stop func())) int {
	t.Helper()
	r.settles++
	leases, err := r.callers.For(fmt.Sprintf("settler %d", r.settles))
	if err != nil {
		t.Fatal(err)
	}
	settler := apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(r.Served), leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	if r.limit > 0 {
		*core.CheckStatesSchedulePartForTest(apidelivery.CheckStatesSettlerScheduleForTest(settler)) = r.limit
	}
	ctx, stop := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
	defer stop()
	parts := 0
	(*core.CheckStatesHooksAfterPartForTest(apidelivery.CheckStatesSettlerHooksForTest(settler))) = func(string) {
		if parts++; between != nil {
			between(parts, stop)
		}
	}
	apidelivery.CheckStatesSettlerSettleForTest(settler, ctx, r.Issue.Key)
	return parts
}

func (r *taskPartsRig) stopAfter(t *testing.T, parts int) {
	t.Helper()
	if ended := r.settle(t, func(part int, stop func()) {
		if part == parts {
			stop()
		}
	}); ended != parts {
		t.Fatalf("precondition: the settle committed %d parts before its last, want it stopped after %d", ended, parts)
	}
}

func (r *taskPartsRig) requireDecision(t *testing.T, when string, receipt report.Receipt, want string) {
	t.Helper()
	var decision, summary string
	if err := r.Database.Pool.QueryRow(t.Context(), `select task_decision, summary from workflow_run_reports where issue_key = $1 and id = $2`,
		r.Issue.Key, receipt.ID).Scan(&decision, &summary); err != nil {
		t.Fatal(err)
	}
	if decision != want {
		t.Errorf("%s the decision on %q is %q, want %q", when, summary, decision, want)
	}
}

func TestATestIsDecidedOnceEachHeadIsTold(t *testing.T) {
	t.Parallel()
	rig := newTaskPartsRig(t, map[string]any{"id": "test", "role": "tester"})
	_, send := rig.StartOn(t, "test", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	receipt := send()
	rig.passAt(t, partsFirstHead, apitest.TaskWorkflowHead, partsLastHead)

	rig.stopAfter(t, 2)
	rig.requireDecision(t, "after a settle that stopped behind the tested head", receipt, "waiting")
	rig.settle(t, nil)
	rig.requireDecision(t, "after the next settle", receipt, "pass")
}

func TestATaskAddedBetweenTwoPartsIsDecidedByTheNextSettle(t *testing.T) {
	t.Parallel()
	rig := newTaskPartsRig(t)
	rig.passAt(t, partsFirstHead, apitest.TaskWorkflowHead, partsLastHead)
	var receipt report.Receipt
	rig.settle(t, func(part int, _ func()) {
		if part == 1 {
			rig.SetPlan(t, map[string]any{"id": "test", "role": "tester"})
			_, send := rig.StartOn(t, "test", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
			receipt = send()
		}
	})
	if receipt.ID == "" {
		t.Fatal("the settle committed no part before its last")
	}
	rig.requireDecision(t, "after the settle that the task stopped", receipt, "waiting")
	rig.settle(t, nil)
	rig.requireDecision(t, "after the next settle", receipt, "pass")
}

func TestAReportBetweenTwoPartsFindsTheTestItNeedsStanding(t *testing.T) {
	t.Parallel()
	rig := newTaskPartsRig(t, map[string]any{"id": "test", "role": "tester"}, map[string]any{"id": "after", "role": "tester", "needs": []string{"test"}})
	const moreThanOnePart = 60
	rig.upload(t, moreThanOnePart)
	passAtBoth := func() {
		t.Helper()
		for _, head := range []string{apitest.TaskWorkflowHead, partsLastHead} {
			rig.results(t, head, "pass", 1, moreThanOnePart)
		}
	}
	passAtBoth()
	rig.settle(t, nil)
	_, sendTest := rig.StartOn(t, "test", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	rig.requireDecision(t, "before the results are sent again", sendTest(), "pass")
	_, sendAfter := rig.StartOn(t, "after", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	rig.settle(t, nil)
	if marks := rig.ScopeMarks(t); len(marks) != 0 {
		t.Fatalf("precondition: scope marks before the results are sent again = %v", marks)
	}

	passAtBoth()
	var receipt report.Receipt
	rig.settle(t, func(part int, _ func()) {
		if part == 1 {
			receipt = sendAfter()
			rig.requireDecision(t, "between two parts", receipt, "pass")
		}
	})
	if receipt.ID == "" {
		t.Fatal("the settle committed no part before its last")
	}
	rig.requireDecision(t, "after the last part", receipt, "pass")
	if notices := taskNoticeDeliveries(t, rig.TaskSettlementFixture); len(notices) != 0 {
		t.Errorf("notices about a test whose checks all still pass = %+v, want none", notices)
	}
}

func TestADependentReportBetweenPullScopePartsKeepsItsPass(t *testing.T) {
	t.Parallel()
	const repo, head = apitest.SettlementRepo, apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "test", "role": "tester"},
		map[string]any{"id": "after", "role": "reviewer", "needs": []string{"test"}})
	apitest.WriteHead(t, f.Database, repo, partsFirstPull, partsFirstHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, repo, partsFirstPull)
	settleTaskPullScope(t, f, nil)

	test, sendTest := f.StartOn(t, "test", repo, apitest.SettlementPull, head)
	sendTest()
	if a := apitest.TaskAttemptIn(t, f.Workflow(t), test); !a.PassStands || a.CheckSerial == 0 {
		t.Fatalf("before scope settlement the test has decision %s, serial %d and standing %t; want a settled pass", a.Decision, a.CheckSerial, a.PassStands)
	}
	after, sendAfter := f.StartOn(t, "after", repo, apitest.SettlementPull, head)

	apitest.SeedExec(t, f.Database, "rename the other pull's branch", `
		update pull_request_heads set head_ref = 'other' where issue_key = $1 and repo = $2 and number = $3`,
		f.Issue.Key, repo, partsFirstPull)
	*core.CheckStatesSchedulePartForTest(apidelivery.CheckStatesSettlerScheduleForTest(f.Settler)) = 1
	var receipt report.Receipt
	*core.CheckStatesHooksAfterPartForTest(apidelivery.CheckStatesSettlerHooksForTest(f.Settler)) = func(issue string) {
		if issue != f.Issue.Key || receipt.ID != "" {
			t.Fatalf("unexpected intermediate publication for %s, receipt %s", issue, receipt.ID)
		}
		if marks := f.ScopeMarks(t); len(marks) != 0 {
			t.Fatalf("the first part left scope marks %v, want none", marks)
		}
		var split bool
		if err := f.Database.Pool.QueryRow(t.Context(), `
			select count(*) = 2
				and bool_or(head_sha = $3 and verification_serial is not null)
				and bool_or(head_sha = $4 and verification_serial is null)
			from check_state_sets where issue_key = $1 and repo = $2`,
			issue, repo, partsFirstHead, head).Scan(&split); err != nil || !split {
			t.Fatalf("the first head was stamped and the tested head was unstamped = %t, error = %v", split, err)
		}
		if a := apitest.TaskAttemptIn(t, f.Workflow(t), test); a.PassStands {
			t.Fatal("the tester's pass counted before the part for its head")
		}
		receipt = sendAfter()
		if a := apitest.TaskAttemptIn(t, f.Workflow(t), after); a.PassStands {
			t.Fatal("the dependent's pass counted before the part for its input's head")
		}
	}
	settleTaskPullScope(t, f, nil)
	if receipt.ID == "" {
		t.Fatal("no report was sent between publication parts")
	}
	view := f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, view, after); a.Report == nil || a.Report.ID != receipt.ID || a.Decision != report.TaskPass ||
		!a.PassStands || apitest.TaskSlotIn(t, view, "after").Ready {
		t.Fatalf("after the last part the dependent decision = %s, standing = %t; want its original receipt to pass without another attempt",
			a.Decision, a.PassStands)
	}
}

func TestATestThatNeedsATestOnALaterHeadStaysDecided(t *testing.T) {
	t.Parallel()
	rig := newTaskPartsRig(t, map[string]any{"id": "base", "role": "tester"}, map[string]any{"id": "test", "role": "tester", "needs": []string{"base"}})
	rig.passAt(t, partsFirstHead, apitest.TaskWorkflowHead, partsLastHead)
	rig.settle(t, nil)
	_, sendBase := rig.StartOn(t, "base", apitest.SettlementRepo, partsLastPull, partsLastHead)
	base := sendBase()
	_, sendTest := rig.StartOn(t, "test", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	test := sendTest()

	change := func() {
		t.Helper()
		rig.changeScope(t)
		rig.passAt(t, apitest.TaskWorkflowHead, partsLastHead)
	}
	requireBoth := func(when string) {
		t.Helper()
		rig.requireDecision(t, when, base, "pass")
		rig.requireDecision(t, when, test, "pass")
	}
	requireBoth("before the scope changes")
	change()
	if rig.settle(t, nil) == 0 {
		t.Fatal("the settle committed no part before its last")
	}
	requireBoth("after a settle in parts")
	change()
	rig.stopAfter(t, 1)
	rig.settle(t, nil)
	requireBoth("after a settle that stopped and the next one")
}

func TestAReviewDecidedByASettleInPartsRunsAChangedCheckAgain(t *testing.T) {
	t.Parallel()
	rig := newTaskPartsRig(t, map[string]any{"id": "build", "role": "implementer", "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"build"}})
	rig.reportTheBuild(t)
	ci := cieventstest.New(t, rig.Database.Pool)
	run := cieventstest.Run{Repo: apitest.SettlementRepo, SHA: apitest.TaskWorkflowHead, Name: "build", ID: 9501, SuiteID: 9500, Status: "in_progress"}
	ci.Runs(run)
	reviewed, send := rig.StartOn(t, "review", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	receipt := send()
	rig.requireDecision(t, "while CI runs", receipt, "waiting")

	run.Status, run.Conclusion = "", "success"
	ci.Runs(run)
	rig.passAt(t, partsFirstHead, apitest.TaskWorkflowHead)
	if rig.settle(t, func(part int, _ func()) {
		rig.requireDecision(t, fmt.Sprintf("after part %d", part), receipt, "waiting")
	}) == 0 {
		t.Fatal("the settle committed no part before its last")
	}
	rig.requireDecision(t, "after the last part", receipt, "pass")
	if slot := apitest.TaskSlotIn(t, rig.Workflow(t), "review"); slot.Ready {
		t.Fatalf("precondition: the review is ready again before a check changed: %+v", slot)
	}

	rig.upload(t, partsChecks+1)
	rig.settle(t, nil)
	workflow := rig.Workflow(t)
	if slot := apitest.TaskSlotIn(t, workflow, "review"); !slot.Ready {
		t.Errorf("with a new check that no one ran the review %+v is not ready again; its pass was stored at check serial %d",
			slot, apitest.TaskAttemptIn(t, workflow, reviewed).CheckSerial)
	}
}

func TestAReviewReportedBetweenPullScopePartsRunsALaterCheckOnce(t *testing.T) {
	t.Parallel()
	const repo, head = apitest.SettlementRepo, apitest.TaskWorkflowHead
	const verification = "Review the change before merging.\n"
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
	apitest.WriteHead(t, f.Database, repo, partsFirstPull, partsFirstHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, repo, partsFirstPull)
	testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md", verification)
	f.ReportJoin(t, f.Take(t, "join", f.Team), head, head)
	settleTaskPullScope(t, f, nil)
	review, send := f.StartOn(t, "review", repo, apitest.SettlementPull, head)

	apitest.SeedExec(t, f.Database, "owe the issue a new pull scope", `select check_scope_owe_issue($1)`, f.Issue.Key)
	*core.CheckStatesSchedulePartForTest(apidelivery.CheckStatesSettlerScheduleForTest(f.Settler)) = 1
	var receipt report.Receipt
	hook := core.CheckStatesHooksAfterPartForTest(apidelivery.CheckStatesSettlerHooksForTest(f.Settler))
	*hook = func(issue string) {
		if issue != f.Issue.Key || receipt.ID != "" {
			t.Fatalf("unexpected intermediate publication for %s, receipt %s", issue, receipt.ID)
		}
		if marks := f.ScopeMarks(t); len(marks) != 0 {
			t.Fatalf("the first part left scope marks %v, want none", marks)
		}
		var unstamped bool
		if err := f.Database.Pool.QueryRow(t.Context(), `
			select verification_serial is null from check_state_sets
			where issue_key = $1 and repo = $2 and head_sha = $3`, issue, repo, head).Scan(&unstamped); err != nil || !unstamped {
			t.Fatalf("reviewed head is unstamped = %t, error = %v", unstamped, err)
		}
		receipt = send()
	}
	settleTaskPullScope(t, f, nil)
	*hook = nil
	settled := f.Workflow(t)
	a := apitest.TaskAttemptIn(t, settled, review)
	if receipt.ID == "" || a.Report == nil || a.Report.ID != receipt.ID || !a.PassStands || apitest.TaskSlotIn(t, settled, "review").Ready {
		t.Fatalf("after the last part the review decision = %s, standing = %t; want the report submitted between parts to pass without another attempt",
			a.Decision, a.PassStands)
	}

	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
		verification+"\n"+apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the change."))
	testserver.AwaitSettledDocuments(t, f.Database)
	settleTaskPullScope(t, f, nil)
	workflow := f.Workflow(t)
	a = apitest.TaskAttemptIn(t, workflow, review)
	if a.Decision != report.TaskWaiting || a.PassStands || !apitest.TaskSlotIn(t, workflow, "review").Ready {
		t.Fatalf("after adding a manual check, review decision = %s, serial = %d, standing = %t; want the reviewer ready to run the new check",
			a.Decision, a.CheckSerial, a.PassStands)
	}
	next := f.Take(t, "review", f.Team)
	if next == review {
		t.Fatal("taking the owed review reused the finished attempt")
	}
	apitest.SeedExec(t, f.Database, "owe the same pull scope again", `select check_scope_owe_issue($1)`, f.Issue.Key)
	settleTaskPullScope(t, f, nil)
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), "review"); slot.Attempt != next || slot.Ready {
		t.Fatalf("republishing the same scope left the review %+v, want one new attempt %s without another rerun", slot, next)
	}
}

func (r *taskPartsRig) reportTheBuild(t *testing.T) {
	t.Helper()
	build, author := r.Take(t, "build", r.Team), r.Worker(t, "session-build")
	r.ReportFor(t, build, r.ConfirmAt(t, build, author, apitest.TaskWorkflowHead), author, report.Facts{
		Summary: "The build is ready", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
}

func TestALostPassIsNoticedOnceAcrossAStoppedSettle(t *testing.T) {
	t.Parallel()
	rig := newTaskPartsRig(t,
		map[string]any{"id": "test", "role": "tester"}, map[string]any{"id": "after", "role": "reviewer", "needs": []string{"test"}},
		map[string]any{"id": "other", "role": "tester"}, map[string]any{"id": "after-other", "role": "reviewer", "needs": []string{"other"}})
	tested, sendTest := rig.StartOn(t, "test", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	_, sendOther := rig.StartOn(t, "other", apitest.SettlementRepo, partsLastPull, partsLastHead)
	rig.passAt(t, apitest.TaskWorkflowHead, partsLastHead)
	rig.settle(t, nil)
	receipt, other := sendTest(), sendOther()
	rig.requireDecision(t, "before the change", receipt, "pass")
	rig.requireDecision(t, "before the change", other, "pass")
	dependent, _ := rig.StartOn(t, "after", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	rig.StartOn(t, "after-other", apitest.SettlementRepo, partsLastPull, partsLastHead)
	if notices := taskNoticeDeliveries(t, rig.TaskSettlementFixture); len(notices) != 0 {
		t.Fatalf("precondition: notices before a pass was lost = %+v", notices)
	}

	rig.results(t, apitest.TaskWorkflowHead, "fail", 1, partsChecks)
	rig.passAt(t, partsLastHead)
	before := apitest.LastEventID(t, rig.Database)
	rig.stopAfter(t, 1)
	rig.settle(t, nil)

	notices := taskNoticeDeliveries(t, rig.TaskSettlementFixture)
	if len(notices) != 1 || notices[0].Target != "session:session-after" {
		t.Fatalf("notices of the lost pass = %+v, want one, to the agent that uses it", notices)
	}
	for _, part := range []string{dependent, tested, "lost standing", receipt.ID} {
		if !strings.Contains(notices[0].Body, part) {
			t.Errorf("the notice is %q, want it to name %q", notices[0].Body, part)
		}
	}
	rig.requireDecision(t, "at the end", other, "pass")
	if other := apitest.TaskSlotIn(t, rig.Workflow(t), "other"); !apitest.TaskAttemptIn(t, rig.Workflow(t), other.Attempt).PassStands {
		t.Error("the pass of the head that kept its verdicts no longer stands")
	}
	var most int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select coalesce(max(written), 0) from (select count(*) as written from events where id > $1 group by xmin) transactions`, before).Scan(&most); err != nil {
		t.Fatal(err)
	}
	if most > 50 {
		t.Errorf("one transaction wrote %d events, its notices included, want at most 50", most)
	}
}

func TestChangesThatNoEventTellsTakeNoPassFromATaskForAMoment(t *testing.T) {
	t.Parallel()
	rig := newTaskPartsRig(t,
		map[string]any{"id": "test", "role": "tester"}, map[string]any{"id": "after", "role": "reviewer", "needs": []string{"test"}})
	tested, sendTest := rig.StartOn(t, "test", apitest.SettlementRepo, partsLastPull, partsLastHead)
	rig.passAt(t, partsFirstHead, apitest.TaskWorkflowHead, partsLastHead)
	rig.settle(t, nil)
	rig.requireDecision(t, "before the change", sendTest(), "pass")
	rig.StartOn(t, "after", apitest.SettlementRepo, partsLastPull, partsLastHead)

	apitest.SeedExec(t, rig.Database, "store the log of an earlier CI run", `
		update check_states set ci_log_url = 'https://ci.example/an-earlier-run' where issue_key = $1`, rig.Issue.Key)
	apitest.SeedExec(t, rig.Database, "owe a settle", `select check_states_owe($1)`, rig.Issue.Key)
	requireStands := func(when string) {
		t.Helper()
		if !apitest.TaskAttemptIn(t, rig.Workflow(t), tested).PassStands {
			t.Errorf("%s the tester's pass does not stand, though no verdict changed", when)
		}
	}
	rig.limit = 1
	rig.settle(t, func(part int, _ func()) { requireStands(fmt.Sprintf("after part %d", part)) })
	requireStands("after the settle")
	var earlier int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from check_states where issue_key = $1 and ci_log_url is not null`, rig.Issue.Key).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	if earlier != 0 {
		t.Errorf("%d check states still name the earlier CI run, want none", earlier)
	}
	if notices := taskNoticeDeliveries(t, rig.TaskSettlementFixture); len(notices) != 0 {
		t.Errorf("notices about a pass that stood all the time = %+v, want none", notices)
	}
}

func TestThePassOfAProtectedDeliveryOutlivesAStoppedSettle(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before func(t *testing.T, rig *taskPartsRig)
		stands bool
	}{
		{"nothing changes before the merge", func(*testing.T, *taskPartsRig) {}, true},
		{"another head changes before the merge", func(t *testing.T, rig *taskPartsRig) {
			rig.results(t, partsLastHead, "pass", 1, 5)
			rig.settle(t, nil)
		}, true},
		{"a check that passes is added, and another head changes", func(t *testing.T, rig *taskPartsRig) {
			rig.upload(t, partsChecks+1)
			rig.results(t, apitest.TaskWorkflowHead, "pass", partsChecks+1, partsChecks+1)
			rig.settle(t, nil)
			rig.results(t, partsLastHead, "pass", 1, 5)
			rig.settle(t, nil)
		}, true},
		{"the pull scope changes, and the settle stops before the tested head", func(t *testing.T, rig *taskPartsRig) {
			rig.changeScope(t)
			rig.passAt(t, partsFirstHead, apitest.TaskWorkflowHead)
			rig.stopAfter(t, 1)
		}, true},
		{"its own head fails before the merge", func(t *testing.T, rig *taskPartsRig) {
			rig.results(t, apitest.TaskWorkflowHead, "fail", 1, partsChecks)
			rig.settle(t, nil)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskPartsRig(t, map[string]any{"id": "build", "role": "implementer", "merges": true},
				map[string]any{"id": "test", "role": "tester", "attests": []string{"build"}},
				map[string]any{"id": "other", "role": "implementer", "merges": false})
			apitest.SeedExec(t, rig.Database, "record the protected branch", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
			branch := "legion/" + rig.Issue.Key
			apitest.SeedExec(t, rig.Database, "attribute the tested pull to this issue", `
				update pull_request_heads set attribution_complete = true, head_ref = $3 where repo = $1 and number = $2`,
				apitest.SettlementRepo, apitest.SettlementPull, branch)
			apitest.VerifyFixturePullRepository(t, rig.Database, apitest.SettlementRepo, apitest.SettlementPull)
			rig.reportTheBuild(t)
			tested, send := rig.StartOn(t, "test", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
			rig.passAt(t, apitest.TaskWorkflowHead)
			rig.settle(t, nil)
			send()
			wantStanding := func(when string, want bool) {
				t.Helper()
				if attempt := apitest.TaskAttemptIn(t, rig.Workflow(t), tested); attempt.PassStands != want {
					t.Errorf("%s the tester's pass stands = %v, want %v: decision %q at check serial %d", when, attempt.PassStands, want, attempt.Decision, attempt.CheckSerial)
				}
			}
			wantStanding("before the merge", true)
			row.before(t, rig)

			now := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: branch,
				BaseRef: "main", IssueKey: &rig.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
				State: "merged", MergeCommitSHA: strings.Repeat("c", 40), MergedAt: &now, EventAt: &now, CheckedAt: &now,
				VerifiedHeadRepository: apitest.SettlementRepo,
			})); err != nil {
				t.Fatal(err)
			}
			wantStanding("after the merge", row.stands)
			rig.passAt(t, partsFirstHead, partsLastHead)
			rig.stopAfter(t, 1)
			wantStanding("after the settle that stopped", row.stands)
			rig.settle(t, nil)
			wantStanding("after the next settle", row.stands)
		})
	}
}
