package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAnOverdueApprovedCheckReachesOnlyItsArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		gate     bool
		approved bool
		want     int
	}{
		{name: "design awaits approval", gate: true, approved: true, want: 1},
		{name: "design awaits approval without Verification approval", gate: true},
		{name: "no design step", approved: true, want: 1},
		{name: "no design step without Verification approval"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			board := startRoutedCheckDispatch(t)
			issue := createScratchDispatchIssue(t, board.base, "legion")
			dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/LEGION", map[string]any{"default_repository": "acme/widgets"}, nil)
			setDispatchStatus(t, board.base, issue, "in_progress")
			rig := &personHandoverRig{t: t, baseURL: board.base}
			const approvedCheck = ":::check{#after-merge when=\"after_merge\"}\nVerify the protected merge.\n:::\n"
			verification := rig.writeDocument(issue, "verification.md", approvedCheck)
			if tc.approved {
				rig.approve(verification)
			}
			liveVersion := 1
			if !tc.gate && tc.approved {
				liveVersion = 2
				if version := rig.editDocument(verification, insertAtEnd(
					":::check{#later-edit when=\"after_merge\"}\nVerify the later edit.\n:::\n")); version != liveVersion {
					t.Fatalf("the unapproved draft is version %d, want %d", version, liveVersion)
				}
			}
			client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
			var steps []string
			if tc.gate {
				steps = []string{"spec"}
			}
			if err := client.PutGatedSteps(ctx, "LEGION", steps); err != nil {
				t.Fatal(err)
			}
			if tc.gate {
				var root scratchIssue
				dispatchCall(t, board.base, http.MethodGet, "/api/v1/issues/"+issue, nil, &root)
				if err := client.PutDesignGates(ctx, issue, []dispatch.DesignGateDocument{{Step: "spec", ArtifactID: root.PrimaryArtifactID, Holds: new(true)}}, new(false)); err != nil {
					t.Fatal(err)
				}
			}
			recordScratchProtectedMerge(t, board.database, issue)
			merge, mergedAt := readRoutedCheckMerge(t, board, issue)
			before := mergedAt.Add(24*time.Hour - time.Microsecond)
			now := before
			var logs bytes.Buffer
			runner, _ := routedOutbox(t, &logs, func() time.Time { return now })
			runner.dispatch = client
			runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, runner.supervisor, issue, supervise.StateWorking, "ses_check_owner")
			listener := newNoticeListener()
			listener.holds(legionController, "ses_controller")
			listener.holds(string(mustClaimToken(t, issue, claim.RoleArchitect)), "ses_check_owner")
			listener.refuseUnheldRoles()
			server := httptest.NewServer(listener)
			t.Cleanup(server.Close)
			runner.notices = notify.New(server.URL, "")
			putOutboxIssue(t, runner.pool, runner.records, record.Issue{
				Key: issue, Tree: issue, Project: "LEGION", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				Title: issue, Rank: "U", Phase: phase.Verifying, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			})
			const addressed = "Explicit message to the controller."
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, issue, record.RoleMessage{Role: legionController, Body: addressed}, now))
			routedCheckControllerPending(t, runner, 1)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if sent := listener.acceptedOn(controllerRoleTopic); len(sent) != 1 || sent[0].Message != addressed {
				t.Fatalf("the registered controller did not receive the addressed control: %+v", sent)
			}
			routedCheckControllerPending(t, runner, 0)
			st := openOutboxStore(t, runner.pool)
			read := func() {
				t.Helper()
				snapshot, err := client.WorkflowSnapshot(ctx, issue)
				if err != nil || !snapshot.Open || snapshot.Approval.Required != tc.gate || snapshot.Approval.Approved != !tc.gate ||
					len(snapshot.PullRequests) != 1 || snapshot.PullRequests[0].Merge != merge || !snapshot.PullRequests[0].Protected {
					t.Fatalf("the current workflow must show the open issue, its design state and protected merge %s: %+v (%v)", merge, snapshot, err)
				}
				work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, records: runner.records, dispatchProject: "LEGION",
					log: quietLogger(), now: func() time.Time { return now }}
				if err := work.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
					t.Fatal(err)
				}
				routedCheckControllerPending(t, runner, 0)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
				routedCheckControllerPending(t, runner, 0)
			}
			results, err := client.IssueResults(ctx, issue)
			if err != nil || results.VerificationArtifactID != verification || len(results.Checks) == 0 ||
				results.Checks[0].BlockID != "after-merge" || results.Checks[0].PassStands.Reason != dispatch.PassStandsReasonNoResult {
				t.Fatalf("Dispatch must read the after-merge check and report no result: %+v (%v)", results, err)
			}
			if !tc.gate && tc.approved && (len(results.Checks) != 2 || results.Checks[1].BlockID != "later-edit" ||
				results.ApprovedVerificationVersion != 0) {
				t.Fatalf("the ordinary ungated results read must include the unapproved edit: %+v", results)
			}
			approved, err := client.ApprovedIssueResults(ctx, issue)
			if err != nil || approved.VerificationArtifactID != verification || approved.LiveVerificationVersion != liveVersion ||
				approved.ApprovedVerificationVersion != tc.want || len(approved.Checks) != tc.want {
				t.Fatalf("the approved read must contain live version %d, approved version %d, and %d checks: %+v (%v)",
					liveVersion, tc.want, tc.want, approved, err)
			}
			if tc.approved && (approved.Checks[0].BlockID != "after-merge" ||
				approved.Checks[0].PassStands.Reason != dispatch.PassStandsReasonNoResult) {
				t.Fatalf("the approved checks must contain the agreed check at the merge: %+v", approved.Checks)
			}
			wantOverdue := func(want int) {
				t.Helper()
				count := 0
				for _, sent := range listener.acceptedOn(architectTopic(t, issue)) {
					if sent.Message != "post-merge-check-overdue on "+issue {
						continue
					}
					count++
					if !strings.Contains(sent.Payload, "after-merge") || !strings.Contains(sent.Payload, merge) || sent.DedupeKey == "" {
						t.Errorf("the overdue notice lacks its check, merge, or delivery key: %+v", sent)
					}
					if strings.Contains(sent.Payload, "later-edit") {
						t.Errorf("the overdue notice used the unapproved check from the later edit: %+v", sent)
					}
				}
				if count != want {
					t.Errorf("architect of %s got %d overdue notices, want %d", issue, count, want)
				}
				if sent := listener.acceptedOn(controllerRoleTopic); len(sent) != 1 || sent[0].Message != addressed {
					t.Errorf("the controller received an automatic notice: %+v", sent)
				}
			}
			read()
			wantOverdue(0)
			now = mergedAt.Add(24 * time.Hour)
			read()
			wantOverdue(tc.want)
			now = now.Add(time.Hour)
			read()
			wantOverdue(tc.want)
		})
	}
}

func TestAnOverdueCheckStaysForItsOwnArchitect(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-1", "LEGION-2"
	root := record.Issue{Key: parent, Tree: parent}
	issue := record.Issue{Key: child, Tree: parent, Parent: new(parent)}
	tree := record.TreeByKey([]record.Issue{root, issue})
	parentClaim := mustClaimToken(t, parent, claim.RoleArchitect)
	childClaim := mustClaimToken(t, child, claim.RoleArchitect)
	runs := func(token claim.Token) bool { return token == parentClaim }
	ordinary, err := noticeArchitect("legion", tree, issue, record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect}, runs)
	if err != nil || ordinary != parentClaim {
		t.Fatalf("an ordinary notice with only the parent architect running resolved to %s (%v), want %s", ordinary, err, parentClaim)
	}
	overdue, err := noticeArchitect("legion", tree, issue, record.Notice{Kind: record.PostMergeCheckOverdueNotice, Role: claim.RoleArchitect}, runs)
	if err != nil || overdue != childClaim {
		t.Fatalf("an overdue check of the child resolved to %s (%v), want its architect %s", overdue, err, childClaim)
	}
}

func routedCheckControllerPending(t *testing.T, runner *outbox, want int) {
	t.Helper()
	var count int
	if err := runner.pool.QueryRow(t.Context(), `select count(*) from outbox
		where kind = $1 or kind = $2 and payload->>'role' = $3`,
		record.OutboxKindControllerNotice, record.OutboxKindRoleMessage, legionController).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("the registered controller has %d pending daemon messages, want %d", count, want)
	}
}

func startRoutedCheckDispatch(t *testing.T) *scratchDispatch {
	t.Helper()
	const repo = "/repos/acme/widgets"
	// The results reader verifies the default branch through GitHub even when
	// recordScratchProtectedMerge has already stored the pull and its merge.
	github := newRigGitHubCore(t, strings.Repeat("b", 40))
	routes := http.NewServeMux()
	github.registerRoutes(routes, repo)
	routes.HandleFunc("GET "+repo, func(w http.ResponseWriter, _ *http.Request) {
		github.write(w, http.StatusOK, map[string]any{
			"id": 42, "full_name": "acme/widgets", "name": "widgets",
			"owner": map[string]string{"login": "acme"}, "default_branch": "main",
		})
	})
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	return startScratchDispatchOn(t, scratchDispatchOptions{github: server.URL})
}

func readRoutedCheckMerge(t *testing.T, board *scratchDispatch, issue string) (string, time.Time) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var commit string
	var mergedAt time.Time
	if err := conn.QueryRow(ctx, `select merge_commit_sha, merged_at from pull_request_heads where issue_key = $1 and state = 'merged'`, issue).Scan(&commit, &mergedAt); err != nil {
		t.Fatal(err)
	}
	return commit, mergedAt
}

func TestAClosedChildCheckGetsOneQuestionFromItsOpenParent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	board := startRoutedCheckDispatch(t)
	parent := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, parent, "in_progress")
	var child scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEGION", "title": "Closed child verification", "parent": parent, "repo": "acme/widgets",
	}, &child, asPerson)
	setDispatchStatus(t, board.base, child.Key, "in_progress")
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	const task, check, architect = "closed-child", "closed-child-check", "ses_parent_check_owner"
	if _, err := client.PutTaskPlan(ctx, parent, uuid.NewString(), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: task, Role: "implementer", Type: "implementation", Agent: "implementer", ChildIssue: child.Key, Needs: []string{}, Merges: new(false)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := client.PutRoleHolders(ctx, parent, []dispatch.RoleHolder{{Role: "architect", Session: architect,
		Claim: string(mustClaimToken(t, parent, claim.RoleArchitect))}}); err != nil {
		t.Fatal(err)
	}
	rig := &personHandoverRig{t: t, baseURL: board.base}
	verification := rig.writeDocument(child.Key, "verification.md", ":::check{#"+check+" when=\"after_merge\"}\nVerify the deployment.\n:::\n")
	rig.approve(verification)
	recordScratchProtectedMerge(t, board.database, child.Key)
	merge, _ := readRoutedCheckMerge(t, board, child.Key)
	result := func(verdict, observed string) {
		t.Helper()
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+child.Key+"/results", map[string]any{
			"check": check, "commit": merge, "verdict": verdict, "observed": observed,
			"negative_control": "Compare the deployed output with the sample that has the old format.",
		}, nil, asPerson)
	}
	result("pass", "The deployed output matches the approved format.")
	closed, err := client.RequestClose(ctx, child.Key, dispatch.CloseRequest{
		RequestID: uuid.NewString(), ExpectedRevision: scratchIssueOf(t, board.base, child.Key).LastSeq,
	})
	if err != nil || closed.Outcome != "closed" {
		t.Fatalf("Dispatch did not verify the child's close: %+v (%v)", closed, err)
	}
	result("fail", "The later read found the retired format in deployed output.")
	events := scratchEventsOf(t, board.base, child.Key)
	var hint intake.IssueHint
	var resultID string
	for _, event := range events {
		if event.Type != "result.recorded" {
			continue
		}
		var result struct {
			ID      string `json:"result_id"`
			Verdict string `json:"verdict"`
		}
		if err := json.Unmarshal(event.Payload, &result); err != nil {
			t.Fatal(err)
		}
		if result.Verdict == "fail" {
			resultID = result.ID
			hint = intake.IssueHint{Issue: child.Key, Revision: event.Seq, Event: event.ID, Kind: event.Type}
		}
	}
	if resultID == "" || hint.Revision <= closed.Revision {
		t.Fatalf("Dispatch did not record an exact failure after the verified close: result %q, hint %+v, close %+v", resultID, hint, closed)
	}
	var logs bytes.Buffer
	runner, _ := routedOutbox(t, &logs, time.Now)
	runner.dispatch = client
	runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, runner.supervisor, parent, supervise.StateWorking, architect)
	listener := newNoticeListener()
	listener.holds(string(mustClaimToken(t, parent, claim.RoleArchitect)), architect)
	listener.holds(legionController, "ses_controller")
	listener.refuseUnheldRoles()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner.notices = notify.New(server.URL, "")
	for _, issue := range []record.Issue{
		{Key: parent, Tree: parent, Project: "LEGION", Repo: "acme/widgets", Status: "in_progress", Phase: phase.Implementing, Generation: 1, Rank: "U"},
		{Key: child.Key, Tree: parent, Project: "LEGION", Repo: "acme/widgets", Status: "done", Phase: phase.Done, Parent: &parent,
			Generation: 1, Rank: "V", LastDispatchSeq: closed.Revision},
	} {
		issue.Title, issue.GitHubRepo, issue.DefaultBranch, issue.DispatchStatus = issue.Key, issue.Repo, "main", issue.Status
		putOutboxIssue(t, runner.pool, runner.records, issue)
	}
	engine := workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	work := &workflowRuntime{pool: runner.pool, records: runner.records, engine: engine, dispatch: client, dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.offerClosedChildCheckNotice = work.offerClosedChildCheckNotice
	for range 2 {
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatal(err)
		}
		routedCheckControllerPending(t, runner, 0)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		routedCheckControllerPending(t, runner, 0)
	}
	ask := map[string]any{"question": "Who should repair the closed child's failed check?", "actor": map[string]string{"kind": "session", "id": architect}}
	status, body := dispatchAnswerWith(t, board.base, http.MethodPost, "/api/v2/issues/"+child.Key+"/asks", ask, bearing(board.token))
	if status != http.StatusConflict || !strings.Contains(string(body), "ISSUE_CLOSED") {
		t.Fatalf("a new question on the closed child answered HTTP %d: %s", status, body)
	}
	var notices []listenerPublish
	for _, sent := range listener.acceptedOn(architectTopic(t, parent)) {
		if strings.Contains(sent.Payload, `"kind":"closed-check-failed"`) {
			notices = append(notices, sent)
		}
	}
	var received record.Notice
	if len(notices) != 1 || json.Unmarshal([]byte(notices[0].Payload), &received) != nil ||
		!strings.Contains(received.Reason, resultID) || !strings.Contains(received.Reason, check) || !strings.Contains(received.Reason, merge) {
		t.Fatalf("the live parent architect must receive the exact late failure once before opening a question: %+v", notices)
	}
	question := fmt.Sprintf("Which repair should we use for %s? %s", child.Key, received.Reason)
	ask["question"] = question
	status, body = dispatchAnswerWith(t, board.base, http.MethodPost, "/api/v2/issues/"+parent+"/asks", ask, bearing(board.token))
	if status != http.StatusCreated {
		t.Fatalf("the parent architect's question answered HTTP %d: %s", status, body)
	}
	var asks []struct {
		ID              string       `json:"id"`
		State           string       `json:"state"`
		Question        string       `json:"question"`
		Author          scratchActor `json:"author"`
		WaitingOnPerson string       `json:"waiting_on_person"`
	}
	dispatchCall(t, board.base, http.MethodGet, "/api/v1/issues/"+parent+"/asks?state=all", nil, &asks)
	if len(asks) != 1 || asks[0].ID == "" || asks[0].State != "open" || asks[0].Question != question ||
		asks[0].Author != (scratchActor{Kind: "session", ID: architect}) || asks[0].WaitingOnPerson != "smoke" {
		t.Fatalf("the parent must hold one open question from its architect waiting on the decision owner smoke: %+v", asks)
	}
	if got := rig.asks(child.Key); len(got) != 0 {
		t.Fatalf("the closed child has questions: %+v", got)
	}
	if sent := listener.acceptedOn(controllerRoleTopic); len(sent) != 0 {
		t.Fatalf("the controller received a copy of the closed child's failure: %+v", sent)
	}
}

func TestLateFailureOnAClosedRootReachesItsAccountablePerson(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	board := startRoutedCheckDispatch(t)
	root := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, root, "in_progress")
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"assignee": nil, "repo": "acme/widgets"}, nil, asPerson)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	rig := &personHandoverRig{t: t, baseURL: board.base}
	const check = "closed-root-check"
	verification := rig.writeDocument(root, "verification.md", ":::check{#"+check+" when=\"after_merge\"}\nVerify the deployment.\n:::\n")
	rig.approve(verification)
	recordScratchProtectedMerge(t, board.database, root)
	merge, _ := readRoutedCheckMerge(t, board, root)
	result := func(verdict, observed string) {
		t.Helper()
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+root+"/results", map[string]any{
			"check": check, "commit": merge, "verdict": verdict, "observed": observed, "negative_control": "Compare with the old deployed format.",
		}, nil, asPerson)
	}
	result("pass", "The deployment used the approved format.")
	closed, err := client.RequestClose(ctx, root, dispatch.CloseRequest{RequestID: uuid.NewString(),
		ExpectedRevision: scratchIssueOf(t, board.base, root).LastSeq})
	if err != nil || closed.Outcome != "closed" {
		t.Fatalf("Dispatch could not verify the root close: %+v (%v)", closed, err)
	}
	var closedIssue struct {
		ClosedAt *time.Time `json:"closed_at"`
		Assignee *string    `json:"assignee"`
	}
	dispatchCallAs(t, board.base, http.MethodGet, "/api/v1/issues/"+root, nil, &closedIssue, asPerson)
	if closedIssue.ClosedAt == nil || closedIssue.Assignee != nil {
		t.Fatalf("the root should be closed and use the project default: %+v", closedIssue)
	}
	ask := withSessionActor(t, map[string]any{"question": "Who can repair this closed root's check?"})
	if status, body := dispatchAnswerAs(t, board.base, http.MethodPost, "/api/v1/issues/"+root+"/asks", ask, asSession); status != http.StatusConflict ||
		!strings.Contains(string(body), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("a new ask on the closed root answered HTTP %d: %s", status, body)
	}
	result("fail", "The later read found the old format.")
	var hint intake.IssueHint
	var failureID string
	for _, event := range scratchEventsOf(t, board.base, root) {
		if event.Type != "result.recorded" || event.Seq <= closed.Revision {
			continue
		}
		var payload struct {
			ID      string `json:"result_id"`
			Verdict string `json:"verdict"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Verdict == "fail" {
			hint = intake.IssueHint{Issue: root, Revision: event.Seq, Event: event.ID, Kind: event.Type}
			failureID = payload.ID
		}
	}
	if failureID == "" || hint.Event == 0 {
		t.Fatalf("no failure was written after the verified close: %+v", hint)
	}
	var logs bytes.Buffer
	runner, listener := routedOutbox(t, &logs, time.Now)
	runner.dispatch = client
	putOutboxIssue(t, runner.pool, runner.records, record.Issue{
		Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Title: root, Status: "done", DispatchStatus: "done", Phase: phase.Done, Generation: 1, Rank: "U",
		ClosedOnChecksAt: closedIssue.ClosedAt, LastDispatchSeq: closed.Revision,
	})
	work := &workflowRuntime{pool: runner.pool, records: runner.records, dispatch: client, dispatchProject: "LEGION", log: quietLogger(), now: time.Now,
		engine: workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)}
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatal(err)
		}
		routedCheckControllerPending(t, runner, 0)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var defects int
	if err := runner.pool.QueryRow(ctx, `select count(*) from defects where issue = $1`, root).Scan(&defects); err != nil || defects != 1 {
		t.Fatalf("failure settlement kept %d defects for %s, want one: %v", defects, root, err)
	}
	after, err := client.ReadCloseState(ctx, root)
	if err != nil || after.State != "closed" || after.Disposition != "verified" || after.Request == nil || after.Request.RequestID != closed.RequestID {
		t.Fatalf("the root's verified close changed after the failure: %+v (%v)", after, err)
	}
	if topics := listener.attemptedTopics(); len(topics) != 0 {
		t.Fatalf("the late failure woke roles %v, want the accountable person's Inbox only", topics)
	}
	var inbox struct {
		Items []struct {
			Kind   string `json:"kind"`
			Unread bool   `json:"unread"`
			Thread string `json:"thread_id"`
			Issue  struct {
				Key string `json:"key"`
			} `json:"issue"`
		} `json:"items"`
	}
	dispatchCallAs(t, board.base, http.MethodGet, "/api/v2/me/threads?state=unread", nil, &inbox, asPerson)
	var received []string
	for _, row := range inbox.Items {
		if row.Kind == "message" && row.Unread && row.Issue.Key == root {
			received = append(received, row.Thread)
		}
	}
	if len(received) != 1 || received[0] == "" {
		t.Fatalf("the project default's Inbox holds unread messages %v about the late failure %s of the closed root, want one", received, failureID)
	}
	var read struct {
		Message struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"message"`
	}
	dispatchCallAs(t, board.base, http.MethodGet, "/api/v1/issues/"+root+"/messages/"+received[0], nil, &read, asPerson)
	if read.Message.ID != received[0] {
		t.Fatalf("the unread item names message %s, but Dispatch read %s", received[0], read.Message.ID)
	}
	for _, evidence := range []string{root, check, failureID, merge, closedIssue.ClosedAt.UTC().Format(time.RFC3339Nano)} {
		if !strings.Contains(read.Message.Body, evidence) {
			t.Errorf("the person's message lacks %q: %s", evidence, read.Message.Body)
		}
	}
}
