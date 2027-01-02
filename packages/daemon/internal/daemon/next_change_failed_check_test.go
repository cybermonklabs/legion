package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAFailedCheckOfMergedWorkHoldsTheFixUntilTheOtherMergeEnds runs two independent
// implementations, p and q, each merged by its own merge task, against a scratch Dispatch and the
// daemon's controlled runtime. p's tester passes and p merges while q's implementer still runs; then
// the check at p's head fails, Dispatch records the defect of merged p and stores its notice for the
// issue architect's session, and q goes on to its own merge on the same attempt and session. The
// architect's fix, x, is held while q runs and starts once, after q's merge, with the defect still
// recorded.
func TestAFailedCheckOfMergedWorkHoldsTheFixUntilTheOtherMergeEnds(t *testing.T) {
	t.Parallel()
	proveFailedCheckOnMergedWork(t, failedCheckFix)
}

// TestACheckTaskOfMergedWorkPassesWithoutAMergeOrANextChange follows the same failure of merged p
// with a check task of p added by the architect: it runs at p's delivered head with no pull request,
// the passing check settles its same attempt, no merge task serves it, and no fix starts, before or
// after q's merge.
func TestACheckTaskOfMergedWorkPassesWithoutAMergeOrANextChange(t *testing.T) {
	t.Parallel()
	proveFailedCheckOnMergedWork(t, failedCheckRecheck)
}

// TestAWithdrawnFixOfMergedWorkNeverStarts has a reviewer of merged p fail it while q runs. The
// architect adds the fix and then withdraws it with a reason: the reason stays on the issue's task
// and the fix never starts, before or after q's merge.
func TestAWithdrawnFixOfMergedWorkNeverStarts(t *testing.T) {
	t.Parallel()
	proveFailedCheckOnMergedWork(t, failedCheckWithdraw)
}

const (
	failedCheckFix      = "the fix starts once after q merges"
	failedCheckRecheck  = "a check task passes at p's delivered head"
	failedCheckWithdraw = "the owner withdraws the fix with a reason"
)

var defectNoticeReport = regexp.MustCompile("fixes_defect is `([0-9a-f-]{36})`")

type failedCheckRig struct {
	r          *tasksRig
	client     *dispatch.HTTPClient
	listener   *idleRigListener
	sends      *dispatchSends
	provider   *pgx.Conn
	artifact   string
	form       string
	version    int
	block      string
	p, q       attestationTask
	pBranch    string
	qBranch    string
	pHead      string
	qHead      string
	pMerge     string
	pPull      int
	qPull      int
	passResult string
	pTested    report.Receipt
	began      time.Time
}

func proveFailedCheckOnMergedWork(t *testing.T, name string) {
	f := startFailedCheckRig(t)
	r, client := f.r, f.client
	architect := r.worker(claim.RoleArchitect)

	var failed report.Receipt
	var failResult string
	if name == failedCheckWithdraw {
		f.plan(fmt.Sprintf("\n:::plan_task{#p-audit role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview p's merged work.\n:::\n", f.block+"p"))
		audit := takeAttestationTask(r, client, "p-audit", claim.RoleReviewer, "", 0, f.pPull)
		t.Logf("p-audit attempt %s launch %d placed at %s pull %d", audit.start.Run, audit.start.Launch, audit.placement.Revision, audit.placement.PullRequest)
		failed = audit.submit(t, client, report.Facts{Summary: "p's merged work has a defect.", Verdict: "fail",
			Commit: audit.placement.Revision, Body: "{}", FailedTasks: []string{"p"}})
		audit.worker.endTurn()
	} else {
		r.person(http.MethodPost, "/api/v1/results/"+f.passResult+"/retract",
			map[string]string{"reason": "The check of p's head is run again after the merge."}, http.StatusCreated, nil)
		failResult = recordAttestationCheck(r, f.pHead, "fail")
		failed = f.pTested
	}
	f.logf("a failure of merged p is recorded by report %s", failed.ID)
	defect := dispatch.WorkflowDefect{Attempt: f.p.start.Run, Receipt: failed.ID}
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool { return slices.Contains(readTypedPlan(t, client, r.key).Defects, defect) }) {
		view := readTypedPlan(t, client, r.key)
		for _, set := range view.Checks {
			t.Logf("checks at %s: %+v", set.Head, set)
		}
		for _, pull := range view.PullRequests {
			t.Logf("pull %+v", pull)
		}
		t.Fatalf("Dispatch recorded defects %+v, want %+v; the failed report's attempt is %+v", view.Defects, defect, attestationAttempt(t, view, failed.Run))
	}
	notice := f.awaitDefectNotice(architect.session, "p", failed.ID)
	match := defectNoticeReport.FindStringSubmatch(notice)
	if match == nil || match[1] != failed.ID {
		t.Fatalf("the architect's notice names no fix report %s: %q", failed.ID, notice)
	}
	t.Logf("Dispatch recorded defect %+v and sent the architect session %s %q", defect, architect.session, notice)
	f.requireQRuns("when the architect holds the defect notice", false)

	if name == failedCheckRecheck {
		r.person(http.MethodPost, "/api/v1/results/"+failResult+"/retract",
			map[string]string{"reason": "The check ran before p's merged revision was ready."}, http.StatusCreated, nil)
		f.plan(fmt.Sprintf("\n:::plan_task{#p-recheck role=\"tester\" needs=%[1]q attests=%[1]q}\nCheck p's merged revision again.\n:::\n", f.block+"p"))
		recheck := takeAttestationTask(r, client, "p-recheck", claim.RoleTester, f.pHead, 0)
		passed := recheck.submit(t, client, report.Facts{Summary: "Checked p's delivered head again.", Commit: f.pHead, Body: "{}"})
		before := attestationAttempt(t, readTypedPlan(t, client, r.key), recheck.start.Run)
		t.Logf("p-recheck attempt %s reported %s at %s (p merged at %s) before the check: decision %q", recheck.start.Run, passed.ID, f.pHead, f.pMerge, before.Decision)
		recordAttestationCheck(r, f.pHead, "pass")
		awaitAttestationCheck(r, client, f.pHead, "yes", "")
		var settled dispatch.WorkflowAttempt
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the passing check to settle p-recheck", func() bool {
			settled = attestationAttempt(t, readTypedPlan(t, client, r.key), recheck.start.Run)
			return settled.Decision == "pass"
		})
		recheck.worker.endTurn()
		view := readTypedPlan(t, client, r.key)
		if slot := typedPlanSlot(t, view, "p-recheck"); slot.Attempt != recheck.start.Run || !settled.PassStands ||
			settled.Report == nil || settled.Report.ID != passed.ID || len(taskAttempts(view, "p-recheck")) != 1 {
			t.Fatalf("the pass did not settle p-recheck's own attempt %s: slot %+v, attempt %+v", recheck.start.Run, slot, settled)
		}
		if settled.Report.Facts.PullRequest != nil || recheck.placement.PullRequest != 0 {
			t.Fatalf("p-recheck carries a pull request: report %+v, placement %+v", settled.Report.Facts.PullRequest, recheck.placement)
		}
		f.requireNoMergeFor(view, "p-recheck", recheck.saved.Task)
		f.requireImplementers("after p-recheck passed")
		f.requireQRuns("after p-recheck passed", false)
		f.finishQ()
		view = readTypedPlan(t, client, r.key)
		f.requireNoMergeFor(view, "p-recheck", recheck.saved.Task)
		f.requireImplementers("after q merged")
		return
	}

	fixText := fmt.Sprintf("\n:::plan_task{#x role=\"implementer\" fixes_defect=%q merges=\"false\" workspace=\"worktree\"}\nFix the recorded defect of p.\n:::\n", match[1])
	withoutFix := f.form
	f.plan(fixText)
	f.requireNextChangeHeld("x")
	f.requireQRuns("after the fix was added", false)

	if name == failedCheckWithdraw {
		const reason = "The defect is outside this issue's change."
		f.version++
		doc := r.upload("plan.md", withoutFix, r.live(f.artifact).Token)
		status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: architect.grant(), Issue: r.key, ArtifactID: doc.id, Version: doc.version,
			Cancellations: []report.PlanTaskCancellation{{Task: "x", Reason: reason}},
		}, false)
		if status != http.StatusOK || doc.version != f.version {
			t.Fatalf("withdraw the fix in plan version %d = %d %s (document %+v)", f.version, status, body, doc)
		}
		f.form = withoutFix
		f.requireWithdrawn("while q runs", reason)
		f.requireImplementers("after the withdrawal while q runs")
		f.requireQRuns("after the withdrawal", false)
		f.finishQ()
		f.requireWithdrawn("after q merged", reason)
		f.requireImplementers("after q merged")
		return
	}

	qMerge, finalized := f.finishQ()
	fix := takeAttestationTask(r, client, "x", claim.RoleImplementer, "", 0)
	var granted int64
	if err := f.provider.QueryRow(t.Context(), `select (task->>'team_seq')::bigint from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, r.key, fix.start.Run).Scan(&granted); err != nil {
		t.Fatalf("read the grant sequence of fix attempt %s: %v", fix.start.Run, err)
	}
	view := readTypedPlan(t, client, r.key)
	t.Logf("fix x attempt %s launch %d in session %s at %s, granted at sequence %d; q's protected merge %s at sequence %d",
		fix.start.Run, fix.start.Launch, fix.saved.Session, fix.placement.Revision, granted, qMerge, finalized)
	if finalized <= 0 || granted < finalized {
		t.Fatalf("the fix was granted at sequence %d, before q's protected merge at sequence %d", granted, finalized)
	}
	if !slices.Contains(view.Defects, defect) || len(taskAttempts(view, "x")) != 1 {
		t.Fatalf("the fix started without the standing defect %+v or more than once: defects %+v, attempts %+v", defect, view.Defects, taskAttempts(view, "x"))
	}
	if got := f.implementerTasks(view); !slices.Equal(got, []string{"p", "q", "x"}) {
		t.Fatalf("implementer attempts %q, want p, q and one x", got)
	}
}

func startFailedCheckRig(t *testing.T) *failedCheckRig {
	t.Helper()
	began := time.Now()
	sends, sendsURL := startDispatchSends(t)
	account := filepath.Join(t.TempDir(), "dispatch-account")
	if err := os.WriteFile(account, []byte("failed-check-dispatch-account"), 0o600); err != nil {
		t.Fatal(err)
	}
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "failed-check-proof", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
	}, "ENVOY_URL="+sendsURL, "ENVOY_ACCOUNT_TOKEN_FILE="+account)
	f := &failedCheckRig{r: r, client: client, listener: listener, sends: sends, block: "dispatch://" + r.key + "/artifact/plan-md#b-", began: began}
	f.logf("the rig is up")
	base := r.repo.Head(t, "main")
	f.pBranch, f.qBranch = claim.IssueBranch(r.key)+".p", claim.IssueBranch(r.key)+".q"
	for _, branch := range []string{f.pBranch, f.qBranch} {
		r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, base)
	}
	f.pHead = r.repo.Commit(t, f.pBranch, map[string]string{"p.txt": "p\n"}, "Implement p")
	f.qHead = r.repo.Commit(t, f.qBranch, map[string]string{"q.txt": "q\n"}, "Implement q")
	f.provider, f.pPull = attestationPull(r, f.pBranch, f.pHead, base)
	_, f.qPull = attestationPull(r, f.qBranch, f.qHead, base)
	if _, err := f.provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	f.form = fmt.Sprintf(`:::plan_task{#p role="implementer" merges="true" workspace="worktree"}
Implement p.
:::

:::plan_task{#p-test role="tester" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Test p.
:::

:::plan_task{#q role="implementer" merges="true" workspace="worktree"}
Implement q.
:::
`, f.block+"p", failedCheckPullURL(f.pPull))
	approveAttestationCheck(r)
	f.artifact = r.document("plan.md", f.form)
	f.version = 1
	if status, body := r.registerPlan(f.artifact, 1); status != http.StatusOK {
		t.Fatalf("register the first plan = %d %s", status, body)
	}
	approveTypedPlan(r)

	f.p = takeAttestationTask(r, client, "p", claim.RoleImplementer, base, 0)
	f.q = takeAttestationTask(r, client, "q", claim.RoleImplementer, base, 0)
	t.Logf("p attempt %s session %s and q attempt %s session %s started at %s", f.p.start.Run, f.p.saved.Session, f.q.start.Run, f.q.saved.Session, base)
	f.p.submit(t, client, report.Facts{Summary: "Implemented p.", Commit: f.pHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: f.pPull}})
	f.p.worker.endTurn()
	tester := takeAttestationTask(r, client, "p-test", claim.RoleTester, f.pHead, f.pPull)
	f.pTested = tester.submit(t, client, report.Facts{Summary: "Tested p.", Commit: f.pHead, Body: "{}"})
	f.passResult = recordAttestationCheck(r, f.pHead, "pass")
	awaitAttestationCheck(r, client, f.pHead, "yes", "")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the passing check to settle p-test", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, r.key), f.pTested.Run).PassStands
	})
	tester.worker.endTurn()
	f.logf("p-test passed at p's head %s", f.pHead)
	merger := takeAttestationTask(r, client, fmt.Sprintf("generated/%s/1/%s", claim.RoleMerger, f.p.saved.Task), claim.RoleMerger, f.pHead, f.pPull)
	f.requireQRuns("while p's merge task works", false)
	f.pMerge, _ = finishFindingMerge(r, client, listener, merger, f.pBranch, f.pHead, f.pPull)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver p", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, r.key), f.p.start.Run).Delivered
	})
	f.requireQRuns("after p merged", false)
	f.logf("p merged at %s", f.pMerge)
	return f
}

func failedCheckPullURL(number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)
}

func (f *failedCheckRig) logf(format string, args ...any) {
	f.r.t.Helper()
	f.r.t.Logf("+%s: "+format, append([]any{time.Since(f.began).Round(time.Millisecond)}, args...)...)
}

func (f *failedCheckRig) awaitDefectNotice(session, task, receipt string) string {
	t := f.r.t
	t.Helper()
	var target, body string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to store its notice of the defect of "+task, func() bool {
		err := f.provider.QueryRow(t.Context(), `select i.target, c.body from delivery_intents i join comments c on c.id = i.post_id
			where c.issue_key = $1 and i.post_kind = 'comment' and position($2 in c.body) > 0 and position($3 in c.body) > 0
			order by c.created_at limit 1`, f.r.key, "defect in delivered task `"+task+"`", "`"+receipt+"`").Scan(&target, &body)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read Dispatch's notices: %v", err)
		}
		return err == nil
	})
	f.logf("Dispatch stored its notice for %s: %q", target, body)
	if target != "session:"+session {
		t.Fatalf("Dispatch addressed the defect notice to %q, want the architect's session %q: %q", target, session, body)
	}
	if sent, found := f.sends.find(task, receipt); found {
		f.logf("Dispatch sent the notice to session %s through Envoy", sent.Target)
		if sent.Target != session {
			t.Fatalf("Dispatch sent the defect notice to session %q, want the architect's session %q", sent.Target, session)
		}
	}
	return body
}

func (f *failedCheckRig) plan(more string) {
	f.r.t.Helper()
	f.version++
	f.form += more
	updateTypedPlan(f.r, f.artifact, f.version, f.form, http.StatusOK)
}

func (f *failedCheckRig) requireQRuns(when string, reported bool) {
	t := f.r.t
	t.Helper()
	view := readTypedPlan(t, f.client, f.r.key)
	q := attestationAttempt(t, view, f.q.start.Run)
	slot := typedPlanSlot(t, view, "q")
	live := slices.ContainsFunc(q.Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Number == f.q.start.Launch && !l.Retired && l.EndedAt == nil && l.Session == f.q.saved.Session
	})
	saved, found, err := f.r.st.LatestTaskLaunch(t.Context(), f.r.key, slot.Key, f.q.start.Run)
	process := f.r.d.claim(f.q.worker.token)
	t.Logf("%s: q attempt %s current %t report %t, launch %d live in Dispatch %t, saved launch %d ended %v, process %v",
		when, q.ID, q.Current, q.Report != nil, f.q.start.Launch, live, saved.Launch, saved.EndedAt, process.Locator)
	if slot.Attempt != f.q.start.Run || !q.Current || (q.Report != nil) != reported || !live || err != nil || !found ||
		saved.Launch != f.q.start.Launch || saved.EndedAt != nil || saved.ProcessLocator == nil ||
		process.Session != f.q.saved.Session || process.Locator == nil {
		t.Fatalf("%s q's run on attempt %s launch %d in session %s ended or moved: slot %+v, attempt %+v, saved %+v (%v), process %+v",
			when, f.q.start.Run, f.q.start.Launch, f.q.saved.Session, slot, q, saved, err, process)
	}
}

func (f *failedCheckRig) requireNextChangeHeld(id string) {
	t := f.r.t
	t.Helper()
	view := readTypedPlan(t, f.client, f.r.key)
	slot := typedPlanSlot(t, view, id)
	started := slices.ContainsFunc(f.r.rt.Calls(), func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleImplementer &&
			!slices.Contains([]claim.Token{f.p.worker.token, f.q.worker.token}, call.Spec.Claim)
	})
	ready := slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(taskAttempts(view, id)) != 0 || started
	t.Logf("next change %s: ready %t, launch-ready %t, attempt %q, another implementer started %t", id, slot.Ready, slot.LaunchReady, slot.Attempt, started)
	if ready {
		t.Fatalf("while q's run is the one unfinished current task the next change's %s is ready %t (slot %+v, another implementer started %t); want it held until q delivers",
			id, ready, slot, started)
	}
}

func (f *failedCheckRig) finishQ() (string, int64) {
	t, r := f.r.t, f.r
	t.Helper()
	f.plan(fmt.Sprintf("\n:::plan_task{#q-review role=\"reviewer\" needs=%[1]q attests=%[1]q pull_request=%[2]q}\nReview q.\n:::\n",
		f.block+"q", failedCheckPullURL(f.qPull)))
	if slices.ContainsFunc(readTypedPlan(t, f.client, r.key).Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "x" && !slot.Cancelled }) {
		f.requireNextChangeHeld("x")
	}
	reported := f.q.submit(t, f.client, report.Facts{Summary: "Implemented q.", Commit: f.qHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: f.qPull}})
	if reported.Run != f.q.start.Run || reported.Launch != f.q.start.Launch {
		t.Fatalf("q's report %+v is not of its original attempt %s launch %d", reported, f.q.start.Run, f.q.start.Launch)
	}
	f.requireQRuns("when q reported", true)
	f.q.worker.endTurn()
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool { return typedPlanSlot(t, readTypedPlan(t, f.client, r.key), "q-review").Attempt != "" }) {
		view := readTypedPlan(t, f.client, r.key)
		for _, slot := range view.Tasks {
			t.Logf("slot %+v", slot)
		}
		t.Fatalf("q-review was not granted after q reported: q %+v, defects %+v", attestationAttempt(t, view, f.q.start.Run), view.Defects)
	}
	review := takeAttestationTask(r, f.client, "q-review", claim.RoleReviewer, f.qHead, f.qPull)
	review.submit(t, f.client, report.Facts{Summary: "Reviewed q.", Commit: f.qHead, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	merger := takeAttestationTask(r, f.client, fmt.Sprintf("generated/%s/1/%s", claim.RoleMerger, f.q.saved.Task), claim.RoleMerger, f.qHead, f.qPull)
	if slices.ContainsFunc(readTypedPlan(t, f.client, r.key).Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "x" && !slot.Cancelled }) {
		f.requireNextChangeHeld("x")
	}
	f.logf("q's merge task started")
	merged, finalized := finishFindingMerge(r, f.client, f.listener, merger, f.qBranch, f.qHead, f.qPull)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver q's original attempt", func() bool {
		view := readTypedPlan(t, f.client, r.key)
		return attestationAttempt(t, view, f.q.start.Run).Delivered && typedPlanSlot(t, view, "q").Attempt == f.q.start.Run
	})
	f.logf("q's original attempt %s in session %s was delivered by merge %s at sequence %d", f.q.start.Run, f.q.saved.Session, merged, finalized)
	return merged, finalized
}

func (f *failedCheckRig) requireWithdrawn(when, reason string) {
	t := f.r.t
	t.Helper()
	view := readTypedPlan(t, f.client, f.r.key)
	slot := typedPlanSlot(t, view, "x")
	t.Logf("%s: fix x cancelled %t, reason %v, attempt %q", when, slot.Cancelled, slot.CancelReason, slot.Attempt)
	if !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason || slot.Ready || slot.Attempt != "" || len(taskAttempts(view, "x")) != 0 {
		t.Fatalf("%s the withdrawn fix is %+v, want it cancelled with reason %q and never started", when, slot, reason)
	}
}

func (f *failedCheckRig) implementerTasks(view dispatch.WorkflowSnapshot) []string {
	var tasks []string
	for _, attempt := range view.Attempts {
		if attempt.Definition.Role == string(claim.RoleImplementer) {
			tasks = append(tasks, attempt.Definition.ID)
		}
	}
	slices.Sort(tasks)
	return tasks
}

func (f *failedCheckRig) requireImplementers(when string) {
	t := f.r.t
	t.Helper()
	view := readTypedPlan(t, f.client, f.r.key)
	var claims []claim.Token
	for _, call := range f.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleImplementer && !slices.Contains(claims, call.Spec.Claim) {
			claims = append(claims, call.Spec.Claim)
		}
	}
	tasks := f.implementerTasks(view)
	t.Logf("%s: implementer attempts %q, implementer processes %q", when, tasks, claims)
	if !slices.Equal(tasks, []string{"p", "q"}) || len(claims) != 2 {
		t.Fatalf("%s a next change started: implementer attempts %q, implementer processes %q, want only p and q", when, tasks, claims)
	}
}

func (f *failedCheckRig) requireNoMergeFor(view dispatch.WorkflowSnapshot, id, key string) {
	t := f.r.t
	t.Helper()
	for _, slot := range view.Tasks {
		if slot.Serves != nil && (*slot.Serves == key || *slot.Serves == id) || strings.HasSuffix(slot.ID, "/"+key) {
			t.Fatalf("a generated task %+v serves %s", slot, id)
		}
	}
}

type dispatchSends struct {
	mu   sync.Mutex
	sent []dispatchSend
}

type dispatchSend struct {
	Target  string  `json:"target_session"`
	Message string  `json:"message"`
	Payload *string `json:"payload"`
}

func startDispatchSends(t *testing.T) (*dispatchSends, string) {
	t.Helper()
	s := &dispatchSends{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send":
			var sent dispatchSend
			if err := json.NewDecoder(req.Body).Decode(&sent); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			s.mu.Lock()
			s.sent = append(s.sent, sent)
			n := len(s.sent)
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": fmt.Sprintf("dispatch-send-%d", n), "recipient": sent.Target, "state": "connected"})
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/registry/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"session_id": strings.TrimPrefix(req.URL.Path, "/v1/registry/"), "capabilities": []string{"btw", "steer"}})
		case req.Method == http.MethodGet && req.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte("[]"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return s, server.URL
}

func (s *dispatchSends) find(task, receipt string) (dispatchSend, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sent := range s.sent {
		body := sent.Message
		if sent.Payload != nil {
			body += "\n" + *sent.Payload
		}
		if strings.Contains(body, "defect in delivered task `"+task+"`") && strings.Contains(body, "`"+receipt+"`") {
			return sent, true
		}
	}
	return dispatchSend{}, false
}
