package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
			recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue, commit: strings.Repeat("b", 40)})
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
			var results dispatch.IssueResults
			dispatchCall(t, board.base, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, &results)
			if results.VerificationArtifactID != verification || len(results.Checks) == 0 ||
				results.Checks[0].BlockID != "after-merge" || results.Checks[0].PassStands.Reason != dispatch.PassStandsReasonNoResult {
				t.Fatalf("Dispatch must read the after-merge check and report no result: %+v", results)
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
	return startScratchDispatchOn(t, scratchDispatchOptions{github: routedCheckGitHub(t)})
}

func routedCheckGitHub(t *testing.T) string {
	t.Helper()
	const repo = "/repos/acme/widgets"
	// The results reader verifies the default branch through GitHub even when
	// recordScratchProtectedMerges has already stored the pull and its merge.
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
	return server.URL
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

func TestAClosedChildCheckReachesItsOpenParentArchitect(t *testing.T) {
	t.Parallel()
	failure := newClosedChildCheckCase(t, startRoutedCheckDispatch(t))
	const architect = "ses_parent_check_owner"
	failure.registerHolder(t, architect)
	failure.requireClosedChildRefusesQuestion(t)
	var logs bytes.Buffer
	runner, _ := routedOutbox(t, &logs, time.Now)
	runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, runner.supervisor, failure.parent, supervise.StateWorking, architect)
	listener := newNoticeListener()
	listener.holds(string(mustClaimToken(t, failure.parent, claim.RoleArchitect)), architect)
	listener.holds(legionController, "ses_controller")
	listener.refuseUnheldRoles()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner.notices = notify.New(server.URL, "")
	failure.route(t, runner)
	notices := listener.acceptedOn(architectTopic(t, failure.parent))
	if len(notices) != 1 {
		t.Fatalf("the parent architect received %d notices, want one: %+v", len(notices), notices)
	}
	failure.requireNotice(t, notices[0])
	if sent := listener.acceptedOn(controllerRoleTopic); len(sent) != 0 {
		t.Fatalf("the controller received a copy of the closed child's failure: %+v", sent)
	}
}

type closedChildCheckCase struct {
	board         *scratchDispatch
	client        *dispatch.HTTPClient
	parent, child string
	merge, result string
	closeRevision int64
	hint          intake.IssueHint
}

const closedChildCheckBlock = "closed-child-check"

func newClosedChildCheckCase(t *testing.T, board *scratchDispatch) closedChildCheckCase {
	t.Helper()
	ctx := t.Context()
	parent := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, parent, "in_progress")
	var child scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEGION", "title": "Closed child verification", "parent": parent, "repo": "acme/widgets",
	}, &child, asPerson)
	setDispatchStatus(t, board.base, child.Key, "in_progress")
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	const task = "closed-child"
	if _, err := client.PutTaskPlan(ctx, parent, uuid.NewString(), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: task, Role: "implementer", Type: "implementation", Agent: "implementer", ChildIssue: child.Key, Needs: []string{}, Merges: new(false)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	rig := &personHandoverRig{t: t, baseURL: board.base}
	verification := rig.writeDocument(child.Key, "verification.md", ":::check{#"+closedChildCheckBlock+" when=\"after_merge\"}\nVerify the deployment.\n:::\n")
	rig.approve(verification)
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: child.Key, commit: strings.Repeat("b", 40)})
	merge, _ := readRoutedCheckMerge(t, board, child.Key)
	result := func(verdict, observed string) {
		t.Helper()
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+child.Key+"/results", map[string]any{
			"check": closedChildCheckBlock, "commit": merge, "verdict": verdict, "observed": observed,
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
	return closedChildCheckCase{board: board, client: client, parent: parent, child: child.Key,
		merge: merge, result: resultID, closeRevision: closed.Revision, hint: hint}
}

func (f closedChildCheckCase) registerHolder(t *testing.T, architect string) {
	t.Helper()
	if err := f.client.PutRoleHolders(t.Context(), f.parent, []dispatch.RoleHolder{{Role: "architect", Session: architect,
		Claim: string(mustClaimToken(t, f.parent, claim.RoleArchitect))}}); err != nil {
		t.Fatal(err)
	}
}

func (f closedChildCheckCase) route(t *testing.T, runner *outbox) {
	t.Helper()
	ctx, parent := t.Context(), f.parent
	runner.dispatch = f.client
	for _, issue := range []record.Issue{
		{Key: parent, Tree: parent, Project: "LEGION", Repo: "acme/widgets", Status: "in_progress", Phase: phase.Implementing, Generation: 1, Rank: "U"},
		{Key: f.child, Tree: parent, Project: "LEGION", Repo: "acme/widgets", Status: "done", Phase: phase.Done, Parent: &parent,
			Generation: 1, Rank: "V", LastDispatchSeq: f.closeRevision},
	} {
		issue.Title, issue.GitHubRepo, issue.DefaultBranch, issue.DispatchStatus = issue.Key, issue.Repo, "main", issue.Status
		putOutboxIssue(t, runner.pool, runner.records, issue)
	}
	engine := workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	work := &workflowRuntime{pool: runner.pool, records: runner.records, engine: engine, dispatch: f.client, dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, f.client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.offerClosedChildCheckNotice = work.offerClosedChildCheckNotice
	for range 2 {
		if err := queue.reconcile(ctx, f.hint); err != nil {
			t.Fatal(err)
		}
		routedCheckControllerPending(t, runner, 0)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		routedCheckControllerPending(t, runner, 0)
	}
}

func (f closedChildCheckCase) requireClosedChildRefusesQuestion(t *testing.T) {
	t.Helper()
	ask := withSessionActor(t, map[string]any{"question": "Who should repair the closed child's failed check?"})
	status, body := dispatchAnswerWith(t, f.board.base, http.MethodPost, "/api/v2/issues/"+f.child+"/asks", ask, bearing(f.board.token))
	if status != http.StatusConflict || !strings.Contains(string(body), "ISSUE_CLOSED") {
		t.Fatalf("a new question on the closed child answered HTTP %d: %s", status, body)
	}
	rig := &personHandoverRig{t: t, baseURL: f.board.base}
	if got := rig.asks(f.child); len(got) != 0 {
		t.Fatalf("the closed child has questions: %+v", got)
	}
}

func (f closedChildCheckCase) requireNotice(t *testing.T, notice listenerPublish) {
	t.Helper()
	var received record.Notice
	if notice.Topic != architectTopic(t, f.parent) || notice.Message != "closed-check-failed on "+f.child || notice.DedupeKey == "" ||
		json.Unmarshal([]byte(notice.Payload), &received) != nil || received.Kind != record.ClosedCheckFailedNotice ||
		!f.namesFailure(received.Reason) || !strings.Contains(received.Reason, "open one Dispatch question on "+f.parent) {
		t.Fatalf("the parent architect did not receive the exact late failure: %+v", notice)
	}
}

func (f closedChildCheckCase) namesFailure(text string) bool {
	return strings.Contains(text, f.result) && strings.Contains(text, closedChildCheckBlock) && strings.Contains(text, f.merge)
}

func (f closedChildCheckCase) question() string {
	return fmt.Sprintf("Which repair should we use for %s after check %s recorded failure %s on %s?",
		f.child, closedChildCheckBlock, f.result, f.merge)
}

func (f closedChildCheckCase) requirePersonInbox(t *testing.T, architect string) string {
	t.Helper()
	var inbox struct {
		Items []struct {
			Kind string `json:"kind"`
			Ask  struct {
				ID string `json:"id"`
			} `json:"ask"`
		} `json:"items"`
	}
	readMergeUpgradeJSON(t, f.board, http.MethodGet, "/api/v2/me/inbox?type=question&issue="+f.parent, nil, &inbox, "smoke")
	if len(inbox.Items) != 1 || inbox.Items[0].Kind != "ask" || inbox.Items[0].Ask.ID == "" {
		t.Fatalf("smoke's Inbox has %d questions for %s, want one from the parent architect: %+v", len(inbox.Items), f.parent, inbox.Items)
	}
	var asks []struct {
		ID              string       `json:"id"`
		State           string       `json:"state"`
		Question        string       `json:"question"`
		Author          scratchActor `json:"author"`
		WaitingOnPerson string       `json:"waiting_on_person"`
	}
	dispatchCall(t, f.board.base, http.MethodGet, "/api/v1/issues/"+f.parent+"/asks?state=all", nil, &asks)
	if len(asks) != 1 || asks[0].ID == "" || asks[0].State != "open" || asks[0].Question != f.question() ||
		asks[0].Author != (scratchActor{Kind: "session", ID: architect}) || asks[0].WaitingOnPerson != "smoke" {
		t.Fatalf("Dispatch holds %d open-parent questions; want one exact question from architect session %s waiting on smoke: %+v",
			len(asks), architect, asks)
	}
	if inbox.Items[0].Ask.ID != asks[0].ID {
		t.Fatalf("smoke's Inbox names question %s, want %s from architect session %s", inbox.Items[0].Ask.ID, asks[0].ID, architect)
	}
	return asks[0].ID
}

func TestLateFailureOnAParentlessClosedRootKeepsItsDefectWithoutContact(t *testing.T) {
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
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: root, commit: strings.Repeat("b", 40)})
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
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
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
	var defects, matching int
	if err := runner.pool.QueryRow(ctx, `select count(*), count(*) filter (
		where result_id = $2 and check_block = $3 and head = $4 and withdrawn_at is null and merged_at is null)
		from defects where issue = $1`, root, failureID, check, merge).Scan(&defects, &matching); err != nil || defects != 1 || matching != 1 {
		t.Fatalf("failure settlement kept %d defects and %d matching open defects for %s, want one of each: %v", defects, matching, root, err)
	}
	after, err := client.ReadCloseState(ctx, root)
	if err != nil || after.State != "closed" || after.Disposition != "verified" || after.Request == nil || after.Request.RequestID != closed.RequestID {
		t.Fatalf("the root's verified close changed after the failure: %+v (%v)", after, err)
	}
	if topics := listener.attemptedTopics(); len(topics) != 0 {
		t.Fatalf("the late failure woke roles %v, want none", topics)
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
	for _, row := range inbox.Items {
		if row.Unread && row.Issue.Key == root && (row.Kind == "message" || row.Kind == "ask") {
			t.Errorf("the late failure of a parentless root wrote a %s thread %s to the person's Inbox", row.Kind, row.Thread)
		}
	}
	if got := rig.asks(root); len(got) != 0 {
		t.Fatalf("the parentless closed root has questions: %+v", got)
	}
}

func TestUncertainPriorMergeReachesOneRecipient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		held         bool
		refuseNotice bool
		dropQuestion bool
		expired      bool
		paused       bool
		releasing    bool
		assignee     string
		missingBase  bool
		wantNotice   int
		wantAsk      int
	}{
		{name: "live issue architect", held: true, wantNotice: 1},
		{name: "vacant architect", wantAsk: 1},
		{name: "architect publication refused once", held: true, refuseNotice: true, wantNotice: 1},
		{name: "question reply lost before architect arrived", dropQuestion: true, assignee: "merge-assignee", missingBase: true, wantAsk: 1},
		{name: "question receipt expired", dropQuestion: true, expired: true, wantAsk: 1},
		{name: "project paused before the first delivery", held: true, paused: true, wantNotice: 1},
		{name: "project release before the first delivery", held: true, releasing: true, wantNotice: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			board := startRoutedCheckDispatch(t)
			root := createScratchDispatchIssue(t, board.base, "legion")
			setDispatchStatus(t, board.base, root, "in_progress")
			var assignee *string
			accountable := "smoke"
			if tc.assignee != "" {
				assignee, accountable = new(tc.assignee), tc.assignee
				readMergeUpgradeJSON(t, board, http.MethodGet, "/api/v1/whoami", nil, nil, accountable)
			}
			dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"assignee": assignee}, nil, asPerson)
			now := time.Now().UTC().Truncate(time.Microsecond)
			var logs bytes.Buffer
			runner, _ := routedOutbox(t, &logs, func() time.Time { return now })
			var questionKeys []string
			var replayed bool
			askPath := "/api/v2/issues/" + root + "/asks"
			transport := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodPost || req.URL.Path != askPath {
					return http.DefaultTransport.RoundTrip(req)
				}
				key := req.Header.Get(dispatch.IdempotencyKeyHeader)
				var savedKey, savedDestination string
				if err := runner.pool.QueryRow(req.Context(), `select first_publish->>'dedupe_key', first_publish->>'topic'
					from outbox where issue = $1 and kind = 'merge_uncertain'`, root).Scan(&savedKey, &savedDestination); err != nil ||
					key == "" || savedKey != key || savedDestination != "dispatch-issue-question" {
					t.Errorf("the outgoing question key %q had no matching saved destination and key: %q %q, %v", key, savedDestination, savedKey, err)
				}
				questionKeys = append(questionKeys, key)
				resp, err := http.DefaultTransport.RoundTrip(req)
				if err != nil {
					return resp, err
				}
				if tc.dropQuestion && len(questionKeys) == 1 && resp.StatusCode == http.StatusCreated {
					resp.Body.Close()
					return nil, errors.New("test dropped the committed question reply")
				}
				replayed = resp.Header.Get(dispatch.IdempotencyReplayedHeader) == "?1"
				return resp, nil
			})
			runner.dispatch = dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", transport))
			runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
			listener := newNoticeListener()
			listener.holds(legionController, "ses_controller")
			listener.refuseUnheldRoles()
			server := httptest.NewServer(listener)
			t.Cleanup(server.Close)
			runner.notices = notify.New(server.URL, "")
			holdArchitect := func() {
				const session = "ses_merge_architect"
				architectClaimOn(t, runner.supervisor, root, supervise.StateWorking, session)
				listener.holds(string(mustClaimToken(t, root, claim.RoleArchitect)), session)
			}
			if tc.held {
				holdArchitect()
			}
			if tc.refuseNotice {
				listener.refuseFirstOf(architectTopic(t, root), "merge-unread on "+root, 1)
			}
			const request = "Extend the exported fields."
			const merge = "0123456789abcdef0123456789abcdef01234567"
			base, missing := "main", []string{"head"}
			if tc.missingBase {
				base, missing = "", []string{"head", "base"}
			}
			putOutboxIssue(t, runner.pool, runner.records, record.Issue{
				Key: root, Tree: root, Project: "LEGION", Title: root, Rank: "U", HandedOver: true,
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				Phase: phase.Done, Generation: 1, Status: "todo", DispatchStatus: "todo",
				LastDispatchSeq: 16, TodoMoveSeq: 16, ClosedOnChecksAt: new(now),
			})
			engine := workflow.New(runner.records, workflow.Config{
				Project: "LEGION", Repositories: testRepositories, Clock: func() time.Time { return now },
			}, quietLogger(), workflowtest.Core)
			reopened := intake.WithTaskRootReopen(pg.InClass(ctx, pg.ClassFacts), root, 16)
			if err := store.TransactScoped(reopened, runner.pool, "record an uncertain reopened merge", treelock.Exclusive(),
				func(ctx context.Context, tx pgx.Tx) error {
					saved, err := runner.records.PutMergeSnapshot(ctx, tx, root, record.Merge{Repo: "acme/widgets", Number: 42, Base: base, SHA: merge})
					if !saved || err != nil {
						t.Fatalf("seed the incomplete merge: saved %t, %v", saved, err)
					}
					_, err = engine.StartRequestedChange(ctx, tx, root, workflow.Request{
						Requester: record.RequesterPerson, Person: "smoke", Text: request,
					}, workflow.ChangePlace{Tree: root})
					return err
				}); err != nil {
				t.Fatal(err)
			}
			routedCheckControllerPending(t, runner, 0)
			if tc.paused {
				pause := openLegionPause(t, runner.pool, now)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
				if sent := listener.acceptedOn(architectTopic(t, root)); len(sent) != 0 || len(questionKeys) != 0 {
					t.Fatalf("the project pause allowed an uncertain merge delivery: notices %+v, questions %q", sent, questionKeys)
				}
				var waiting int
				if err := runner.pool.QueryRow(ctx, `select count(*) from outbox
					where issue = $1 and kind = 'merge_uncertain' and attempts = 0 and first_publish is null`, root).Scan(&waiting); err != nil || waiting != 1 {
					t.Fatalf("the pause kept %d unattempted uncertainty rows, want one: %v", waiting, err)
				}
				endLegionPause(t, runner.pool, pause, now)
			}
			if tc.releasing {
				runner.release = releasedMark(t)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
				if sent := listener.acceptedOn(architectTopic(t, root)); len(sent) != 0 || len(questionKeys) != 0 {
					t.Fatalf("the project release allowed an uncertain merge delivery: notices %+v, questions %q", sent, questionKeys)
				}
				var waiting int
				if err := runner.pool.QueryRow(ctx, `select count(*) from outbox
					where issue = $1 and kind = 'merge_uncertain' and attempts = 0 and first_publish is null
					  and lease_token = '' and lease_until is null and next_at = $2`, root, now.Add(releaseHoldSpacing)).Scan(&waiting); err != nil || waiting != 1 {
					t.Fatalf("the project release kept %d unattempted uncertainty rows, want one: %v", waiting, err)
				}
				runner.release.unmark()
				now = now.Add(releaseHoldSpacing)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if tc.refuseNotice || tc.dropQuestion {
				var body, failure string
				if err := runner.pool.QueryRow(ctx, `select payload::text, last_error from outbox where issue = $1 and kind = 'merge_uncertain'`,
					root).Scan(&body, &failure); err != nil || !strings.Contains(body, merge) || failure == "" {
					t.Fatalf("the unanswered delivery kept evidence %q and error %q, want the merge and failure: %v", body, failure, err)
				}
			}
			if tc.dropQuestion {
				holdArchitect()
			}
			switch {
			case tc.expired:
				now = now.Add(24 * time.Hour)
			case tc.dropQuestion:
				now = now.Add(24*time.Hour - time.Minute)
			default:
				now = now.Add(time.Minute)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			var pending, terminal int
			if err := runner.pool.QueryRow(ctx, `select
				(select count(*) from outbox where issue = $1 and kind = 'merge_uncertain'),
				(select count(*) from processed_events where source = 'merge-uncertain-undelivered' and event_id = $1 || ':16')`,
				root).Scan(&pending, &terminal); err != nil {
				t.Fatal(err)
			}
			if tc.expired {
				if len(questionKeys) != 1 {
					t.Fatalf("the expired receipt sent %d questions, want only the first request: %q", len(questionKeys), questionKeys)
				}
				if pending != 0 || terminal != 1 || !strings.Contains(logs.String(), "delivery could not be confirmed before the 24-hour Dispatch receipt expired") {
					t.Fatalf("the expired receipt left %d pending rows, %d terminal refusals, and log %s; want no retries and one recorded refusal",
						pending, terminal, logs.String())
				}
				var preserved bool
				if err := runner.pool.QueryRow(ctx, `select exists (
					select 1 from issues i join defects d on d.issue = i.key
					where i.key = $1 and i.merge_number = 42 and i.merge_sha = $2 and i.merge_base = 'main'
					and d.kind = 'request' and d.text = $3 and d.person = 'smoke')`, root, merge, request).Scan(&preserved); err != nil || !preserved {
					t.Fatalf("the terminal refusal lost the saved merge evidence or original request: %v", err)
				}
			} else if pending != 0 || terminal != 0 {
				t.Fatalf("a confirmed delivery left %d pending rows and %d terminal refusals, want zero", pending, terminal)
			}
			now = now.Add(time.Hour)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			routedCheckControllerPending(t, runner, 0)
			if sent := listener.acceptedOn(controllerRoleTopic); len(sent) != 0 {
				t.Fatalf("the controller received a copy of the uncertain merge: %+v", sent)
			}
			notices := listener.acceptedOn(architectTopic(t, root))
			if len(notices) != tc.wantNotice {
				t.Errorf("the issue's live architect received %d notices, want %d: %+v; %s", len(notices), tc.wantNotice, notices, logs.String())
			}
			for _, notice := range notices {
				var payload struct {
					record.Notice
					record.MergeUncertain
				}
				if err := json.Unmarshal([]byte(notice.Payload), &payload); err != nil {
					t.Fatalf("the issue architect did not receive a notice payload: %v", err)
				}
				if payload.Kind != record.MergeUnreadNotice || payload.Role != claim.RoleArchitect || payload.ReopenSeq != 16 ||
					payload.Requester != record.RequesterPerson || payload.Person != "smoke" || payload.Request != request ||
					payload.Repo != "acme/widgets" || !slices.Equal(payload.Missing, missing) ||
					payload.Evidence.Merge.Number != 42 || payload.Evidence.Merge.SHA != merge || payload.Evidence.Merge.Base != base {
					t.Fatalf("the issue architect's notice lost the request or prior merge evidence: %+v", payload)
				}
				for _, evidence := range []string{"Pull request #42", "acme/widgets", merge, "missing the head"} {
					if !strings.Contains(payload.Reason, evidence) {
						t.Errorf("the architect's notice lacks %q: %s", evidence, payload.Reason)
					}
				}
			}
			var asks []struct {
				ID              string       `json:"id"`
				State           string       `json:"state"`
				Question        string       `json:"question"`
				Author          scratchActor `json:"author"`
				WaitingOnPerson string       `json:"waiting_on_person"`
			}
			dispatchCall(t, board.base, http.MethodGet, "/api/v1/issues/"+root+"/asks?state=all", nil, &asks)
			if len(asks) != tc.wantAsk {
				t.Fatalf("Dispatch holds %d questions on %s, want %d: %+v; %s", len(asks), root, tc.wantAsk, asks, logs.String())
			}
			if tc.dropQuestion && !tc.expired && (len(questionKeys) != 2 || questionKeys[0] == "" || questionKeys[0] != questionKeys[1] || !replayed) {
				t.Fatalf("the committed question was not retried under its original receipt: keys %q, replay %t", questionKeys, replayed)
			}
			if tc.expired && len(questionKeys) != 1 {
				t.Fatalf("the settled refusal retried its first question: %q", questionKeys)
			}
			if tc.refuseNotice && len(listener.refusedOn(architectTopic(t, root))) != 1 {
				t.Fatalf("the listener never refused the initial architect publication")
			}
			if tc.wantAsk == 0 {
				return
			}
			ask := asks[0]
			if ask.ID == "" || ask.State != "open" || ask.WaitingOnPerson != accountable ||
				ask.Author != (scratchActor{Kind: "session", ID: dispatch.DaemonSession(root)}) {
				t.Fatalf("the question did not reach %s from the daemon: %+v", accountable, ask)
			}
			for _, evidence := range []string{root, "acme/widgets", "Pull request #42", merge, "missing the " + strings.Join(missing, " and "),
				"What should Legion record for the missing " + strings.Join(missing, " and ") + "?"} {
				if !strings.Contains(ask.Question, evidence) {
					t.Errorf("the person's question lacks %q: %s", evidence, ask.Question)
				}
			}
			if base != "" && !strings.Contains(ask.Question, "base "+base) {
				t.Errorf("the person's question omits the known base: %s", ask.Question)
			}
			for _, wrong := range []string{"could not verify the prior merge", "Which pull request merged?", "backlog", "todo"} {
				if strings.Contains(ask.Question, wrong) {
					t.Errorf("the person's question wrongly includes %q: %s", wrong, ask.Question)
				}
			}
			var inbox struct {
				Items []struct {
					Kind string `json:"kind"`
					Ask  struct {
						ID string `json:"id"`
					} `json:"ask"`
				} `json:"items"`
			}
			inboxPath := "/api/v2/me/inbox?type=question&issue=" + root
			readMergeUpgradeJSON(t, board, http.MethodGet, inboxPath, nil, &inbox, accountable)
			count := 0
			for _, item := range inbox.Items {
				if item.Kind == "ask" && item.Ask.ID == ask.ID {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("%s's Inbox contains %d open questions for ask %s, want one", accountable, count, ask.ID)
			}
			if tc.assignee != "" {
				readMergeUpgradeJSON(t, board, http.MethodGet, inboxPath, nil, &inbox, "smoke")
				for _, item := range inbox.Items {
					if item.Kind == "ask" && item.Ask.ID == ask.ID {
						t.Fatal("the project default and request author received an issue assignee's question")
					}
				}
			}
		})
	}
}
