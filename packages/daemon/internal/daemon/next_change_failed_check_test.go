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
// a tester of merged p reports and a failed result of the approved check is recorded at p's protected
// merge. Dispatch settles that tester from the failed result, records the defect of merged p, and
// sends its notice to the issue architect's session, and q goes on to its own merge on the same
// attempt and session. The architect's fix, x, is held while q runs and starts once, after q's merge,
// with the defect still recorded.
func TestAFailedCheckOfMergedWorkHoldsTheFixUntilTheOtherMergeEnds(t *testing.T) {
	t.Parallel()
	proveFailedCheckOnMergedWork(t, failedCheckFix)
}

// TestACheckTaskOfMergedWorkPassesWithoutAMergeOrANextChange follows the same failed check of merged
// p with a check task of p added by the architect: a tester placed at p's protected revision reports,
// Dispatch records a pass of the assigned check there and settles that same attempt, the task opens
// no pull request, no merge task serves it, and no next change starts, before or after q's merge.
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
	var failedResult string
	endCheck := func() {}
	if name == failedCheckWithdraw {
		f.plan(fmt.Sprintf("\n:::plan_task{#p-audit role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview p's merged work.\n:::\n", f.block+"p"))
		audit := takeAttestationTask(r, client, "p-audit", claim.RoleReviewer, f.pHead, f.pPull)
		failed = audit.submit(t, client, report.Facts{Summary: "p's merged work has a defect.", Verdict: "fail",
			Commit: f.pHead, Body: "{}", FailedTasks: []string{"p"}})
		audit.worker.endTurn()
		f.logf("a reviewer of merged p reports its defect in %s", failed.ID)
	} else {
		f.plan(fmt.Sprintf("\n:::plan_task{#p-check role=\"tester\" needs=%[1]q attests=%[1]q}\nCheck p's merged work.\n:::\n", f.block+"p"))
		check := takeAttestationTask(r, client, "p-check", claim.RoleTester, f.pHead, f.pPull, 0)
		failed = check.submit(t, client, report.Facts{Summary: "Checked p's merged work.", Verdict: "pass", Commit: f.pHead, Body: "{}"})
		if decision := attestationAttempt(t, readTypedPlan(t, client, r.key), check.start.Run).Decision; decision != "waiting" {
			t.Fatalf("UNKNOWN: p-check's report %s was decided %q before the check of merged p ran, want waiting", failed.ID, decision)
		}
		failedResult = recordAttestationCheck(r, f.pMerge, "fail")
		f.logf("p-check reported %s at p's head %s; the check failed in result %s at p's protected merge %s", failed.ID, f.pHead, failedResult, f.pMerge)
		endCheck = check.worker.endTurn
	}
	defect := dispatch.WorkflowDefect{Attempt: f.p.start.Run, Receipt: failed.ID}
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool { return slices.Contains(readTypedPlan(t, client, r.key).Defects, defect) }) {
		view := readTypedPlan(t, client, r.key)
		for _, set := range view.Checks {
			t.Logf("checks at %s: %+v", set.Head, set)
		}
		for _, pull := range view.PullRequests {
			t.Logf("pull %+v", pull)
		}
		t.Fatalf("Dispatch recorded defects %+v, want %+v; the failed report's attempt is %+v", view.Defects, defect, attestationAttempt(t, view, failed.Run))
	}
	if failedResult != "" {
		var evidence []string
		if err := f.provider.QueryRow(t.Context(), `select task #> '{tested_failure,results}' from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
			r.key, failed.Run).Scan(&evidence); err != nil || !slices.Equal(evidence, []string{failedResult}) {
			t.Fatalf("the defect of p keeps failed results %v (%v), want the published failed check %s", evidence, err, failedResult)
		}
		f.logf("Dispatch settled p-check's report %s from the failed result %s and recorded the defect %+v", failed.ID, failedResult, defect)
	}
	endCheck()
	notice := f.awaitDefectNotice(architect.session, "p", failed.ID)
	match := defectNoticeReport.FindStringSubmatch(notice)
	if match == nil || match[1] != failed.ID {
		t.Fatalf("the architect's notice names no fix report %s: %q", failed.ID, notice)
	}
	t.Logf("Dispatch recorded defect %+v and sent the architect session %s %q", defect, architect.session, notice)
	f.requireQRuns("when the architect holds the defect notice", false)

	if name == failedCheckRecheck {
		r.person(http.MethodPost, "/api/v1/results/"+failedResult+"/retract",
			map[string]string{"reason": "p's protected revision is checked again by its check task."}, http.StatusCreated, nil)
		pulls := len(readTypedPlan(t, client, r.key).PullRequests)
		f.plan(fmt.Sprintf("\n:::plan_task{#p-recheck role=\"tester\" needs=%[1]q attests=%[1]q}\nCheck p's protected revision again.\n:::\n", f.block+"p"))
		recheck := takeAttestationTask(r, client, "p-recheck", claim.RoleTester, f.pHead, f.pPull, 0)
		f.requireImplementers("while p-recheck checks p")
		passed := recheck.submit(t, client, report.Facts{Summary: "Checked p's protected revision again.", Verdict: "pass", Commit: f.pHead, Body: "{}"})
		if decision := attestationAttempt(t, readTypedPlan(t, client, r.key), recheck.start.Run).Decision; decision != "waiting" {
			t.Fatalf("p-recheck's report %s was decided %q before its check had a result, want waiting", passed.ID, decision)
		}
		passResult := recordAttestationCheck(r, f.pHead, "pass")
		var settled dispatch.WorkflowAttempt
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the recorded pass to settle p-recheck", func() bool {
			settled = attestationAttempt(t, readTypedPlan(t, client, r.key), recheck.start.Run)
			return settled.Decision == "pass" && settled.PassStands
		})
		recheck.worker.endTurn()
		var verdict, commit string
		if err := f.provider.QueryRow(t.Context(), `select verdict, commit_sha from check_results r where issue_key = $1 and id = $2::uuid
			and not exists (select from check_result_retractions x where x.result_id = r.id)`, r.key, passResult).Scan(&verdict, &commit); err != nil ||
			verdict != "pass" || commit != f.pHead {
			t.Fatalf("the check results hold %s as %q at %s (%v), want a standing pass at p's protected revision %s", passResult, verdict, commit, err, f.pHead)
		}
		view := readTypedPlan(t, client, r.key)
		t.Logf("p-recheck attempt %s launch %d in session %s checked %s (pull %d; p merged at %s) and reported %s; the pass %s of the check settled it: decision %q, pass stands %t",
			recheck.start.Run, recheck.start.Launch, recheck.saved.Session, recheck.placement.Revision, recheck.placement.PullRequest, f.pMerge, passed.ID, passResult, settled.Decision, settled.PassStands)
		if slot := typedPlanSlot(t, view, "p-recheck"); slot.Attempt != recheck.start.Run || settled.Report == nil ||
			settled.Report.ID != passed.ID || len(taskAttempts(view, "p-recheck")) != 1 || recheck.placement.Revision != f.pHead {
			t.Fatalf("the pass did not settle p-recheck's own attempt %s at p's protected revision %s: slot %+v, attempt %+v", recheck.start.Run, f.pHead, slot, settled)
		}
		if slices.ContainsFunc(view.Defects, func(d dispatch.WorkflowDefect) bool { return d.Receipt == passed.ID }) {
			t.Fatalf("p-recheck's passing check recorded a defect: %+v", view.Defects)
		}
		if settled.Report.Facts.PullRequest != nil || len(view.PullRequests) != pulls {
			t.Fatalf("p-recheck opened a pull request: report %+v, pull requests %+v (before it %d)", settled.Report.Facts.PullRequest, view.PullRequests, pulls)
		}
		f.requireNoMergeFor(view, "p-recheck", recheck.saved.Task)
		f.requireImplementers("after p-recheck passed")
		f.requireQRuns("after p-recheck passed", false)
		f.finishQ()
		view = readTypedPlan(t, client, r.key)
		f.requireNoMergeFor(view, "p-recheck", recheck.saved.Task)
		if len(taskAttempts(view, "p-recheck")) != 1 || !attestationAttempt(t, view, recheck.start.Run).PassStands || len(view.PullRequests) != pulls {
			t.Fatalf("after q merged p-recheck is %+v with pull requests %+v", taskAttempts(view, "p-recheck"), view.PullRequests)
		}
		f.requireImplementers("after q merged")
		return
	}

	fixText := fmt.Sprintf("\n:::plan_task{#x role=\"implementer\" fixes_defect=%q merges=\"false\" workspace=\"worktree\"}\nFix the recorded defect of p.\n:::\n", match[1])
	withoutFix := f.form
	f.plan(fixText)
	f.requireNextChangeHeld("x", 2*time.Second, false)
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
	var started []claim.Token
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleImplementer &&
			!slices.Contains([]claim.Token{f.p.worker.token, f.q.worker.token}, call.Spec.Claim) && !slices.Contains(started, call.Spec.Claim) {
			started = append(started, call.Spec.Claim)
		}
	}
	if len(started) != 1 || started[0] != fix.worker.token {
		t.Fatalf("the launcher started implementer processes %q beside p and q, want only x's %q", started, fix.worker.token)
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

:::plan_task{#q-test role="tester" needs=%[3]q attests=%[3]q pull_request=%[4]q}
Test q.
:::
`, f.block+"p", failedCheckPullURL(f.pPull), f.block+"q", failedCheckPullURL(f.qPull))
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
	var sent dispatchSend
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		var found bool
		sent, found = f.sends.find(task, receipt)
		return found
	}) {
		var state, lastError string
		var tries int
		_ = f.provider.QueryRow(t.Context(), `select i.state, coalesce(i.last_error, ''), i.attempt_count from delivery_intents i join comments c on c.id = i.post_id
			where c.issue_key = $1 and i.post_kind = 'comment' and position($2 in c.body) > 0 order by c.created_at limit 1`,
			f.r.key, "`"+receipt+"`").Scan(&state, &lastError, &tries)
		t.Fatalf("Dispatch sent no notice of the defect of %s to any session through Envoy: intent state %q after %d tries, last error %q", task, state, tries, lastError)
	}
	f.logf("Dispatch sent the notice to session %s through Envoy", sent.Target)
	if sent.Target != session {
		t.Fatalf("Dispatch sent the defect notice to session %q, want the architect's session %q", sent.Target, session)
	}
	return body
}

func (f *failedCheckRig) plan(more string) {
	f.r.t.Helper()
	f.version++
	f.form += more
	updateTypedPlan(f.r, f.artifact, f.version, f.form, http.StatusOK)
}

func (f *failedCheckRig) qRun(reported bool) (bool, string) {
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
	kept := slot.Attempt == f.q.start.Run && q.Current && (q.Report != nil) == reported && live && err == nil && found &&
		saved.Launch == f.q.start.Launch && saved.EndedAt == nil && saved.ProcessLocator != nil &&
		process.Session == f.q.saved.Session && process.Locator != nil
	detail := fmt.Sprintf("q attempt %s current %t report %t, launch %d live in Dispatch %t, saved launch %d ended %v, process %v",
		q.ID, q.Current, q.Report != nil, f.q.start.Launch, live, saved.Launch, saved.EndedAt, process.Locator)
	if !kept {
		detail += fmt.Sprintf("; session %s, slot %+v, launches %+v, saved %+v (found %t, %v), process %+v", f.q.saved.Session, slot, q.Launches, saved, found, err, process)
	}
	return kept, detail
}

func (f *failedCheckRig) requireQRuns(when string, reported bool) {
	t := f.r.t
	t.Helper()
	kept, detail := f.qRun(reported)
	t.Logf("%s: %s", when, detail)
	if !kept {
		t.Fatalf("%s q's run on attempt %s launch %d in session %s ended or moved: %s", when, f.q.start.Run, f.q.start.Launch, f.q.saved.Session, detail)
	}
}

func (f *failedCheckRig) nextChange(id string) (dispatch.WorkflowTaskSlot, int, bool) {
	t := f.r.t
	t.Helper()
	view := readTypedPlan(t, f.client, f.r.key)
	started := slices.ContainsFunc(f.r.rt.Calls(), func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleImplementer &&
			!slices.Contains([]claim.Token{f.p.worker.token, f.q.worker.token}, call.Spec.Claim)
	})
	return typedPlanSlot(t, view, id), len(taskAttempts(view, id)), started
}

func (f *failedCheckRig) requireNextChangeHeld(id string, window time.Duration, reported bool) {
	t := f.r.t
	t.Helper()
	until := time.Now().Add(window)
	for {
		slot, attempts, started := f.nextChange(id)
		if slot.Ready || slot.LaunchReady || slot.Attempt != "" || attempts != 0 || started {
			testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool {
				_, _, started = f.nextChange(id)
				return started
			})
			kept, detail := true, ""
			testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool {
				kept, detail = f.qRun(reported)
				return !kept
			})
			t.Fatalf("while q's run is the one unfinished current task the next change's %s is ready true (slot %+v, attempts %d); want it held until q delivers. The launcher started %s %t and q's run is kept %t: %s",
				id, slot, attempts, id, started, kept, detail)
		}
		if !time.Now().Before(until) {
			t.Logf("next change %s held for %s: ready %t, launch-ready %t, attempt %q, another implementer started %t", id, window, slot.Ready, slot.LaunchReady, slot.Attempt, started)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (f *failedCheckRig) requireNoMergerYet(id, when string) {
	t := f.r.t
	t.Helper()
	view := readTypedPlan(t, f.client, f.r.key)
	for _, slot := range view.Tasks {
		if slot.ID == id && (slot.Ready || slot.LaunchReady || slot.Attempt != "") {
			t.Fatalf("%s the merge task %s is already ready or taken: %+v", when, id, slot)
		}
	}
	if attempts := taskAttempts(view, id); len(attempts) != 0 {
		t.Fatalf("%s the merge task %s has attempts %+v", when, id, attempts)
	}
}

func (f *failedCheckRig) finishQ() (string, int64) {
	t, r := f.r.t, f.r
	t.Helper()
	mergerID := fmt.Sprintf("generated/%s/1/%s", claim.RoleMerger, f.q.saved.Task)
	f.requireNoMergerYet(mergerID, "before q reported")
	reported := f.q.submit(t, f.client, report.Facts{Summary: "Implemented q.", Commit: f.qHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: f.qPull}})
	if reported.Run != f.q.start.Run || reported.Launch != f.q.start.Launch {
		t.Fatalf("q's report %+v is not of its original attempt %s launch %d", reported, f.q.start.Run, f.q.start.Launch)
	}
	f.requireQRuns("when q reported", true)
	f.q.worker.endTurn()
	tester := takeAttestationTask(r, f.client, "q-test", claim.RoleTester, f.qHead, f.qPull)
	tested := tester.submit(t, f.client, report.Facts{Summary: "Tested q.", Commit: f.qHead, Body: "{}"})
	recordAttestationCheck(r, f.qHead, "pass")
	awaitAttestationCheck(r, f.client, f.qHead, "yes", "")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the passing check to settle q-test", func() bool {
		return attestationAttempt(t, readTypedPlan(t, f.client, r.key), tested.Run).PassStands
	})
	tester.worker.endTurn()
	f.logf("q reported %s and q-test passed at q's head %s", reported.ID, f.qHead)
	merger := takeAttestationTask(r, f.client, mergerID, claim.RoleMerger, f.qHead, f.qPull)
	if slices.ContainsFunc(readTypedPlan(t, f.client, r.key).Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "x" && !slot.Cancelled }) {
		f.requireNextChangeHeld("x", 0, true)
	}
	f.logf("q's merge task started after q's report")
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
	var shown string
	if slot.CancelReason != nil {
		shown = *slot.CancelReason
	}
	t.Logf("%s: fix x cancelled %t, reason %q, attempt %q", when, slot.Cancelled, shown, slot.Attempt)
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
			_ = json.NewEncoder(w).Encode(map[string]any{"session_id": strings.TrimPrefix(req.URL.Path, "/v1/registry/"), "capabilities": []string{"aside", "btw", "steer"}})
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
