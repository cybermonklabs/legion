package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const bootCheckStateHead = "0123456789abcdef0123456789abcdef01234567"

// TestTheBootActsOnACheckStateDispatchRecordedWhileTheDaemonWasDown boots the daemon through run over two task issues
// whose test task waits on the required check "unit". While the daemon was down, Dispatch recorded check.state_changed
// for the first issue: the check passed, so Dispatch's task workflow now shows the test result's pass standing at
// revision 12. The second issue's check is still pending, so its result's pass does not stand. No event arrives after
// the boot, so only the boot's read of the current workflow can carry the check state into the daemon: the daemon asks
// Dispatch to close the first issue at revision 12 and leaves the second open, and it reads no event log page to do so.
func TestTheBootActsOnACheckStateDispatchRecordedWhileTheDaemonWasDown(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	passed, pending := r.key(1), r.key(2)
	for _, key := range []string{passed, pending} {
		r.board.show(key, "in_progress")
	}
	r.board.listing()
	r.board.logEvents(passed, bootCheckStateEvent(passed, 12, "yes"))
	r.board.logEvents(pending, bootCheckStateEvent(pending, 12, "unknown"))
	r.board.showWorkflow(passed, bootCheckStateWorkflow(r.cfg.Project, passed, "yes", true))
	r.board.showWorkflow(pending, bootCheckStateWorkflow(r.cfg.Project, pending, "unknown", false))

	var mu sync.Mutex
	closes := map[string][]dispatch.CloseRequest{}
	var logReads []string
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := issueOfDispatchPath(req.URL.Path)
		switch {
		case req.Method == http.MethodPost && key != "" && req.URL.Path == "/api/v2/issues/"+key+"/close":
			var request dispatch.CloseRequest
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
				t.Errorf("read the close request of %s: %v", key, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			closes[key] = append(closes[key], request)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(dispatch.CloseRecord{Issue: key, RequestID: request.RequestID,
				ExpectedRevision: request.ExpectedRevision, Outcome: "closed", Revision: request.ExpectedRevision + 1})
			return
		case req.Method == http.MethodGet && key != "" && strings.HasPrefix(req.URL.Path, "/api/v1/issues/"+key+"/events"):
			mu.Lock()
			logReads = append(logReads, req.URL.Path+"?"+req.URL.RawQuery)
			mu.Unlock()
		}
		r.board.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	r.cfg.DispatchURL = front.URL
	closesOf := func(key string) []dispatch.CloseRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]dispatch.CloseRequest(nil), closes[key]...)
	}

	r.boot()
	testwait.Eventually(t, "the daemon's boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 1 })

	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return len(closesOf(passed)) > 0 }) {
		t.Fatalf("a minute after the boot, with no event since, the daemon asked Dispatch for no close of %s; want the check state "+
			"Dispatch recorded while the daemon was down (check unit passed at %s, revision 12) honoured through the workflow read",
			passed, bootCheckStateHead)
	}
	if got := closesOf(passed)[0].ExpectedRevision; got != 12 {
		t.Fatalf("the close of %s expects revision %d, want 12, the workflow revision that holds the passed check", passed, got)
	}
	if testwait.Holds(5*time.Second, testwait.Poll, func() bool { return len(closesOf(pending)) > 0 }) {
		t.Fatalf("the daemon asked Dispatch to close %s, whose check unit is still pending; want it left open: %v", pending, closesOf(pending))
	}
	mu.Lock()
	reads := append([]string(nil), logReads...)
	mu.Unlock()
	if len(reads) > 0 {
		t.Fatalf("the boot read the event log of the task issues: %v; want the check state taken from the workflow read, with no replay", reads)
	}
}

func bootCheckStateWorkflow(project, key, state string, stands bool) dispatch.WorkflowSnapshot {
	return dispatch.WorkflowSnapshot{
		Issue: key, Project: project, Revision: 12, Open: true, Labeled: true, Status: "in_progress",
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{
			{ID: "implement", Role: "implementer"}, {ID: "test", Role: "tester"},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "implement", Key: "code", Role: "implementer", Attempt: "attempt-implementation"},
			{ID: "test", Key: "test", Role: "tester", Attempt: "attempt-test"},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "attempt-implementation", Task: "implement", TaskKey: "code", Current: true,
				Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "implementation-result", Status: report.Applied}},
			{ID: "attempt-test", Task: "test", TaskKey: "test", Current: true, CheckSerial: 12,
				Decision: "pass", PassStands: stands, Report: &report.Receipt{ID: "test-result", Status: report.Accepted}},
		},
		Checks: []dispatch.WorkflowCheckSet{{Repository: liveRepo, Head: bootCheckStateHead, Serial: 12, Current: true,
			Checks: []dispatch.WorkflowCheck{{ID: "unit", State: state, Reason: "ci", Cursor: 12}}}},
	}
}

func bootCheckStateEvent(key string, seq int64, state string) json.RawMessage {
	raw, err := json.Marshal(map[string]any{"seq": seq, "type": "check.state_changed", "issue_key": key, "payload": map[string]any{
		"issue": key, "repo": liveRepo, "head": bootCheckStateHead, "check": "unit", "state": state, "checks": []string{"unit"}, "reason": "ci",
	}})
	if err != nil {
		panic(err)
	}
	return raw
}

func TestTheCheckStatesCatchUpHoldsAStateAtAHeadOfASHA256Repository(t *testing.T) {
	t.Parallel()
	const head = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d904d2f6a0c8e1b3d5f7a9c0e2b"
	former := head[:len(head)-1] + "0"
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	r := newProjectRigOn(t, board, workflowNATS(t), "SHA"+randomSuffix(t)[:6], liveRepo, 4)
	r.cfg.Gates.Design = config.DesignGateOff.Steps()
	client := typedPlanDispatchClient(t, r.cfg)
	current := r.create(asPerson, "Update the inventory index", map[string]any{"labels": []string{"legion"}, "spec": "Count distinct stock entries and report shortages.\n"}).Key
	pending := r.create(asPerson, "Reconcile courier receipts", map[string]any{"labels": []string{"legion"}, "spec": "Match courier confirmations to customer pickups and export discrepancies.\n"}).Key

	db, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatalf("seed Dispatch's repository evidence: %v", err)
		}
	}
	exec(`insert into project_repository_ids (project, repo, repository_id) values ($1, $2, 1075)
		on conflict (project, repo) do update set repository_id = excluded.repository_id`, r.cfg.Project, liveRepo)

	read := func(key string) dispatch.WorkflowSnapshot {
		t.Helper()
		snapshot, err := client.WorkflowSnapshot(ctx, key)
		if err != nil {
			t.Fatalf("read %s's workflow: %v", key, err)
		}
		return snapshot
	}
	slot := func(snapshot dispatch.WorkflowSnapshot, task string) dispatch.WorkflowTaskSlot {
		t.Helper()
		for _, slot := range snapshot.Tasks {
			if slot.ID == task {
				return slot
			}
		}
		t.Fatalf("%s's native workflow has no task %s: %+v", snapshot.Issue, task, snapshot.Tasks)
		return dispatch.WorkflowTaskSlot{}
	}
	checked := func(snapshot dispatch.WorkflowSnapshot, commit, state string) bool {
		return slices.ContainsFunc(snapshot.Checks, func(set dispatch.WorkflowCheckSet) bool {
			return set.Repository == liveRepo && set.Head == commit && set.Current && set.Serial > 0 &&
				slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
					return check.ID == "unit" && check.State == state && check.Cursor > 0
				})
		})
	}

	receipts := map[string]report.Receipt{}
	teams := map[string]string{}
	for i, key := range []string{current, pending} {
		pull, branch := 70+i, claim.IssueBranch(key)
		exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			event_at, checked_at, opened_at, attribution_complete, attribution_source, pull_repository_id, pull_request_id,
			verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
			values ($1, $2, $3, $4, 'main', 'open', $5, now(), now(), now() - interval '1 minute', true, 'branch', 1075, $6,
				$1, $3, now())`, liveRepo, pull, head, branch, key, int64(pull))
		if key == pending {
			exec(`insert into pull_request_former_heads (repo, number, head_sha, event_at)
				values ($1, $2, $3, now() - interval '1 second')`, liveRepo, pull, former)
		}
		r.writeDocument(key, "verification.md", fmt.Sprintf(`:::check{#unit when="before_merge" branches=%q surface="cli" run="exercise the fixture" negative_control="the broken fixture fails"}
The fixture passes at the tested revision.
:::
`, branch))
		r.setStatus(key, "in_progress")
		if _, err := client.PutTaskPlan(ctx, key, workflow.PlanID(key, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
				{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)},
				{ID: "follow-up", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{"check"}, Merges: new(false)},
			},
		}); err != nil {
			t.Fatalf("select %s's native plan: %v", key, err)
		}
		var before dispatch.WorkflowSnapshot
		testwait.WithinPolling(t, 15*time.Second, 10*time.Millisecond, "Dispatch to publish the pending check at "+head+" for "+key, func() bool {
			before = read(key)
			return checked(before, head, "no")
		})
		check := slot(before, "check")
		team, binding, session := uuid.NewString(), uuid.NewString(), uuid.NewString()
		grant, err := client.TakeTask(ctx, key, check.Key, dispatch.TaskTake{
			TeamRun: team, RequestID: uuid.NewString(), ReadinessRevision: check.ReadinessRevision,
		})
		if err != nil {
			t.Fatalf("take %s's tester: %v", key, err)
		}
		confirmation, err := client.ConfirmTaskLaunch(ctx, key, grant.Attempt, 1, report.Binding{
			TeamRun: team, BindingID: binding, Session: session, Repository: liveRepo, Revision: head, PullRequest: pull,
			ReadinessRevision: slot(read(key), "check").ReadinessRevision,
		})
		if err != nil || confirmation.Placement == nil || confirmation.Placement.Revision != head {
			t.Fatalf("bind %s's tester at %s: %+v, %v", key, head, confirmation, err)
		}
		receipt, err := client.SubmitRunReport(ctx, key, grant.Attempt, report.Submission{
			Launch: 1, BindingID: binding, Session: session,
			Facts: report.Facts{Summary: "Finished testing the bound head", Commit: head, Verdict: "pass", Body: "{}"},
		})
		if err != nil || receipt.ID == "" || receipt.Status != report.Accepted || receipt.Commit != head {
			t.Fatalf("report %s's test at %s: %+v, %v", key, head, receipt, err)
		}
		receipts[key] = receipt
		teams[key] = team
	}
	assertAttempt := func(snapshot dispatch.WorkflowSnapshot, decision string, stands bool) {
		t.Helper()
		receipt := receipts[snapshot.Issue]
		for _, attempt := range snapshot.Attempts {
			if attempt.ID == receipt.Run && attempt.Report != nil && attempt.Report.ID == receipt.ID &&
				attempt.Report.Commit == head && attempt.Decision == decision && attempt.PassStands == stands {
				return
			}
		}
		t.Fatalf("%s's report %s at %s must have decision %q and pass_stands=%t: %+v",
			snapshot.Issue, receipt.ID, head, decision, stands, snapshot.Attempts)
	}
	for _, key := range []string{current, pending} {
		assertAttempt(read(key), "waiting", false)
	}

	for _, row := range []struct{ key, commit string }{{pending, former}, {current, head}} {
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues/"+row.key+"/results", map[string]string{
			"check": "unit", "verdict": "pass", "commit": row.commit, "surface": "cli", "run": "exercise the fixture",
			"observed": "The fixture passed.", "negative_control": "The broken fixture failed.",
		}, nil)
		var snapshot dispatch.WorkflowSnapshot
		testwait.WithinPolling(t, 15*time.Second, 10*time.Millisecond, "Dispatch to settle "+row.key+"'s check pass at "+row.commit, func() bool {
			snapshot = read(row.key)
			return checked(snapshot, row.commit, "yes")
		})
		if row.key == pending {
			assertAttempt(snapshot, "waiting", false)
			if !checked(snapshot, head, "no") || slot(snapshot, "follow-up").Ready {
				t.Fatalf("a pass at %s made %s's follow-up ready at %s: %+v", former, pending, head, snapshot.Checks)
			}
		} else {
			assertAttempt(snapshot, "pass", true)
			if follow := slot(snapshot, "follow-up"); !follow.Ready || follow.Attempt != "" {
				t.Fatalf("the exact pass must make just the unstarted follow-up ready: %+v", follow)
			}
		}
	}

	listed, err := client.ListIssues(ctx, r.cfg.Project, nil)
	if err != nil {
		t.Fatalf("read the project roster before boot: %v", err)
	}
	lifecycleSeq := make(map[string]int64, 2)
	seedCatchUp(t, r.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for index, key := range []string{current, pending} {
			i := slices.IndexFunc(listed, func(issue dispatch.IssueSummary) bool { return issue.Key == key })
			if i < 0 {
				return fmt.Errorf("Dispatch's project roster omits %s: %+v", key, listed)
			}
			row := listed[i]
			if !row.HandedOver || row.Status != "in_progress" || row.LastSeq <= 0 {
				return fmt.Errorf("Dispatch's roster shows %s handed over=%t status=%q revision=%d, want an active labelled issue", key, row.HandedOver, row.Status, row.LastSeq)
			}
			lifecycleSeq[key] = row.LastSeq
			issue := record.Issue{Key: key, Tree: key, Project: r.cfg.Project, Title: row.Title, Rank: row.Rank,
				Generation: 1, OwnState: record.IssueAdmitted, Status: row.Status, DispatchStatus: row.Status,
				HandedOver: true, LastDispatchSeq: row.LastSeq, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo}
			if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now()}); err != nil {
				return err
			}
			if err := openTreeTx(ctx, tx, r.cfg.Project, key); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue, team_run) values ($1, $2::uuid)`, key, teams[key]); err != nil {
				return fmt.Errorf("seed prior task custody of %s: %w", key, err)
			}
		}
		return nil
	})

	upstream, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var mu sync.Mutex
	reads := map[string][]int{}
	var replay []string
	proxy.ModifyResponse = func(res *http.Response) error {
		req := res.Request
		key := issueOfDispatchPath(req.URL.Path)
		if req.Method == http.MethodGet && (key == current || key == pending) {
			mu.Lock()
			switch req.URL.Path {
			case "/api/v2/issues/" + key + "/workflow":
				reads[key] = append(reads[key], res.StatusCode)
			case "/api/v1/issues/" + key + "/events", "/api/v2/issues/" + key + "/events":
				query := req.URL.Query()
				after, err := strconv.ParseInt(query.Get("after"), 10, 64)
				if query.Get("ids") == "" && (err != nil || after < lifecycleSeq[key]) {
					replay = append(replay, req.URL.RequestURI())
				}
			}
			mu.Unlock()
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	board.acceptProofsAt(front.URL)
	r.cfg.DispatchURL = front.URL
	r.boot()
	testwait.WithinPolling(t, 20*time.Second, 10*time.Millisecond, "the first boot task roster pass to finish", func() bool {
		return len(loggedMessages(t, r.logs.String(), bootPassLine)) != 0
	})
	active := r.d.state().Admission.Active
	if !slices.Contains(active, current) || !slices.Contains(active, pending) {
		t.Fatalf("active local admission after boot = %v, want both %s and %s", active, current, pending)
	}
	r.d.stop()
	front.Close()

	if !slices.Contains(reads[current], http.StatusOK) || !slices.Contains(reads[pending], http.StatusOK) || len(replay) != 0 {
		t.Fatalf("boot workflow HTTP statuses = %v, reads of pre-boot event pages = %v, want HTTP 200 for both issues and no replay of their pre-boot history", reads, replay)
	}
	t.Logf("boot workflow HTTP statuses = %v, active admission = %v", reads, active)
	after := read(current)
	assertAttempt(after, "pass", true)
	follow := slot(after, "follow-up")
	if follow.Attempt == "" {
		t.Fatalf("boot read the workflows of both admitted issues but did not take %s's follow-up after the exact 64-character pass at %s", current, head)
	}
	var followUps []string
	for _, attempt := range after.Attempts {
		if attempt.TaskKey == follow.Key {
			followUps = append(followUps, attempt.ID)
		}
	}
	if !slices.Equal(followUps, []string{follow.Attempt}) {
		t.Fatalf("%s's follow-up attempts = %q, want its one recovered attempt", current, followUps)
	}
	attempt, found := taskAttemptOf(after, follow.Attempt)
	if !found || !slices.Equal(attempt.Inputs, []dispatch.WorkflowInput{{Attempt: receipts[current].Run}}) {
		t.Fatalf("%s's recovered follow-up inputs = %+v, want the tester attempt %s at %s", current, attempt.Inputs, receipts[current].Run, head)
	}
	after = read(pending)
	assertAttempt(after, "waiting", false)
	if follow := slot(after, "follow-up"); follow.Attempt != "" || follow.Ready ||
		slices.ContainsFunc(after.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.TaskKey == follow.Key }) {
		t.Fatalf("%s's pending current check released the follow-up: %+v", pending, follow)
	}
}
