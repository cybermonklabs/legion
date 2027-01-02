package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/roundtrip"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type reasonedCloseIssueReader struct {
	dispatch.Client
	revision int64
}

func (r *reasonedCloseIssueReader) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	issue, err := r.Client.IssueRow(ctx, key)
	if err == nil {
		r.revision = issue.LastSeq
	}
	return issue, err
}

func TestTaskSnapshotLeavesAReasonedCloseToItsOutbox(t *testing.T) {
	t.Parallel()
	const (
		project     = "LEGION"
		repo        = "acme/widgets"
		commit      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		task        = "document"
		worker      = "session-document-worker"
		reason      = "The verified document resolves the issue."
		olderReason = "An earlier generation of the issue asked for this close."
	)
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		var answer string
		switch req.Method + " " + req.URL.Path {
		case "GET /app":
			answer = `{"slug":"dispatch-scratch"}`
		case "GET /app/installations":
			answer = `[{"id":1,"app_slug":"dispatch-scratch","account":{"login":"acme"},"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}]`
		case "GET /installation/repositories":
			answer = `{"total_count":1,"repositories":[{"id":42,"full_name":"` + repo + `","default_branch":"main"}]}`
		case "GET /repos/" + repo + "/installation":
			answer = `{"id":1,"app_slug":"dispatch-scratch","permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`
		case "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			answer = fmt.Sprintf(`{"token":"scratch-installation","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "GET /repos/" + repo:
			answer = `{"id":42,"full_name":"` + repo + `","default_branch":"main"}`
		case "GET /repos/" + repo + "/actions/workflows":
			answer = `{"total_count":0,"workflows":[]}`
		case "GET /repos/" + repo + "/commits/" + commit:
			answer = `{"sha":"` + commit + `"}`
		case "GET /repos/" + repo + "/git/ref/heads/main":
			answer = `{"ref":"refs/heads/main","object":{"type":"commit","sha":"` + commit + `"}}`
		case "GET /repos/" + repo + "/compare/main..." + commit:
			answer = `{"status":"identical","merge_base_commit":{"sha":"` + commit + `"}}`
		case "GET /repos/" + repo + "/commits/" + commit + "/pulls", "GET /repos/" + repo + "/pulls":
			answer = `[]`
		case "GET /search/issues":
			answer = `{"total_count":0,"incomplete_results":false,"items":[]}`
		default:
			githubtest.Unexpected(t, w, req)
			return
		}
		_, _ = fmt.Fprint(w, answer)
	}})
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: github})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": "Scratch Legion"}, nil, asPerson)
	dispatchCallAs(t, board.base, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
		map[string]string{"repo": repo}, nil, asPerson)
	cfg := config.Config{Project: project, DispatchURL: board.base, DispatchTokenBroker: true}
	projectClient := daemonDispatchClient(cfg, signedScratchDaemonTransport(t, project, nil), "")
	if err := projectClient.PutGatedSteps(t.Context(), project, []string{"criteria"}); err != nil {
		t.Fatalf("fixture: require approval of Verification: %v", err)
	}
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool := st.Pool()
	records := record.NewStore()

	for slotIndex, tc := range []struct {
		name                 string
		queued               bool
		queuedUnderLock      bool
		lockHeldThroughClose bool
		olderGeneration      bool
		staleBasis           bool
		checkPending         bool
	}{
		{name: "direct_only"},
		{name: "architect_close_waits", queued: true},
		{name: "architect_close_queued_while_the_snapshot_waits_on_the_issue_lock", queuedUnderLock: true},
		{name: "architect_acceptance_waits_for_the_direct_close", lockHeldThroughClose: true},
		{name: "close_row_of_an_older_generation_holds_nothing", olderGeneration: true},
		{name: "close_on_a_stale_basis_is_refused", staleBasis: true},
		{name: "close_with_a_check_pending_is_refused", checkPending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const architect = "session-document-architect"
			ctx := t.Context()
			architectClose := tc.queued || tc.queuedUnderLock
			var created scratchIssue
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": "Verify document Close " + tc.name, "labels": []string{"legion"}}, &created, asPerson)
			issue := created.Key
			setDispatchStatus(t, board.base, issue, "in_progress")
			var uploaded struct {
				Artifact struct {
					ID string `json:"id"`
				} `json:"artifact"`
			}
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{
				"name": "verification.md", "content": ":::check{#document-check when=\"default_branch\"}\nThe default branch carries the document.\n:::\n",
			}, &uploaded, asPerson)
			if uploaded.Artifact.ID == "" {
				t.Fatal("fixture: upload returned no Verification document")
			}
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/reviews",
				map[string]string{"state": "approved"}, nil, asPerson)

			var posts []dispatch.CloseRequest
			posting := make(chan struct{}, 1)
			hold := make(chan struct{})
			releaseHold := sync.OnceFunc(func() { close(hold) })
			defer releaseHold()
			closePath := "/api/v2/issues/" + issue + "/close"
			wire := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost && req.URL.Path == closePath {
					if !strings.HasPrefix(req.Header.Get("Authorization"), "DPoP ") || req.Header.Get("DPoP") == "" {
						t.Error("Close reached the wire without the daemon's signed credentials")
					}
					body, err := req.GetBody()
					if err != nil {
						return nil, fmt.Errorf("copy Close request body: %w", err)
					}
					defer body.Close()
					var post dispatch.CloseRequest
					if err := json.NewDecoder(body).Decode(&post); err != nil {
						return nil, fmt.Errorf("read Close request body: %w", err)
					}
					posts = append(posts, post)
					if tc.lockHeldThroughClose {
						select {
						case posting <- struct{}{}:
						default:
						}
						<-hold
					}
				}
				return http.DefaultTransport.RoundTrip(req)
			})
			signed := signedScratchDaemonTransport(t, project, wire)
			client := daemonDispatchClient(cfg, signed, "")
			read := func() dispatch.WorkflowSnapshot {
				t.Helper()
				snapshot, err := client.WorkflowSnapshot(ctx, issue)
				if err != nil {
					t.Fatalf("read the scratch workflow: %v", err)
				}
				return snapshot
			}
			if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
				Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
					{ID: task, Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(false)},
				},
			}); err != nil {
				t.Fatalf("fixture: select the document-only plan: %v", err)
			}
			if err := client.PutRoleHolders(ctx, issue, []dispatch.RoleHolder{
				{Role: "architect", Session: architect},
				{Role: "implementer", Session: worker},
			}); err != nil {
				t.Fatalf("fixture: publish the active architect: %v", err)
			}
			slot := func() dispatch.WorkflowTaskSlot {
				t.Helper()
				snapshot := read()
				for _, slot := range snapshot.Tasks {
					if slot.ID == task {
						return slot
					}
				}
				t.Fatalf("fixture: selected task %s absent from %+v", task, snapshot.Tasks)
				return dispatch.WorkflowTaskSlot{}
			}
			ready := slot()
			if !ready.Ready || ready.ReadinessRevision <= 0 {
				t.Fatalf("fixture: document task is not ready to take: %+v", ready)
			}
			team := uuid.NewString()
			grant, err := client.TakeTask(ctx, issue, ready.Key, dispatch.TaskTake{
				TeamRun: team, RequestID: uuid.NewString(), ReadinessRevision: ready.ReadinessRevision,
			})
			if err != nil {
				t.Fatalf("fixture: take the document task: %v", err)
			}
			binding := uuid.NewString()
			if _, err := client.ConfirmTaskLaunch(ctx, issue, grant.Attempt, 1, report.Binding{
				Session: worker, BindingID: binding, TeamRun: team, ReadinessRevision: slot().ReadinessRevision,
			}); err != nil {
				t.Fatalf("fixture: confirm the document task launch: %v", err)
			}
			workerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			workerToken := sharedScratchBroker().mint(worker, project, false, keyThumbprint(t, workerKey))
			workerTransport := &signedNoticeTransport{token: workerToken, next: cipherclient.NewDPoPTransport(workerKey, http.DefaultTransport)}
			workerClient := daemonDispatchClient(cfg, workerTransport, "")
			receipt, err := workerClient.SubmitRunReport(ctx, issue, grant.Attempt, report.Submission{
				Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "The document was verified.", Verdict: "pass", Commit: commit, Body: "{}"},
			})
			if err != nil || !receipt.ForLaunch(issue, grant.Attempt, 1, worker) || receipt.Status != report.Accepted {
				t.Fatalf("fixture: Dispatch did not accept the document report: %+v, %v", receipt, err)
			}
			if !tc.checkPending {
				status, body := dispatchAnswerWith(t, board.base, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
					"check": "document-check", "verdict": "pass", "commit": commit,
					"actor": map[string]string{"kind": "session", "id": worker}, "negative_control": "The same document check fails with the document removed.",
				}, bearing(board.token))
				if status != http.StatusCreated {
					t.Fatalf("fixture: record the document check = HTTP %d %s", status, body)
				}
			}
			dispatchDB, err := pgx.Connect(ctx, board.database)
			if err != nil {
				t.Fatalf("fixture: open Dispatch's database: %v", err)
			}
			defer dispatchDB.Close(context.Background())
			testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to settle the check states of "+issue, func() bool {
				var owed bool
				if err := dispatchDB.QueryRow(ctx, `select exists(select from check_states_owed where issue_key = $1)`, issue).Scan(&owed); err != nil {
					t.Fatalf("fixture: read the check states Dispatch owes %s: %v", issue, err)
				}
				return !owed
			})
			snapshot := read()
			if !snapshot.Open || !snapshot.Labeled || snapshot.Status != "in_progress" || snapshot.Plan == nil ||
				len(snapshot.Plan.Tasks) != 1 || len(snapshot.Tasks) != 1 || len(snapshot.PullRequests) != 0 {
				t.Fatalf("fixture: expected an active single-task document-only workflow: %+v", snapshot)
			}
			settled := snapshot.Tasks[0]
			if settled.Ready || settled.LaunchReady || settled.ClosedAt != nil || settled.ReleaseRequired || !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
				return a.ID == grant.Attempt && a.TaskKey == settled.Key && a.PassStands && a.Report != nil && a.Report.ID == receipt.ID
			}) {
				t.Fatalf("fixture: Dispatch did not project the standing document result: slot %+v, attempts %+v", settled, snapshot.Attempts)
			}
			var basis struct {
				State    string `json:"state"`
				Revision int64  `json:"revision"`
				Blockers []struct {
					Rule string `json:"rule"`
				} `json:"blockers"`
			}
			status, body := dispatchAnswerWithClient(t, &http.Client{Transport: signed}, board.base, http.MethodGet, closePath, nil, func(*http.Request) {})
			err = json.Unmarshal(body, &basis)
			rules := []string{}
			for _, blocker := range basis.Blockers {
				rules = append(rules, blocker.Rule)
			}
			wantRules := []string{}
			if tc.checkPending {
				wantRules = []string{"CLOSE_CHECK_PENDING"}
			}
			if status != http.StatusOK || err != nil || basis.State != "open" || basis.Revision != snapshot.Revision ||
				basis.Blockers == nil || !slices.Equal(rules, wantRules) {
				t.Fatalf("fixture: Dispatch's close basis at workflow revision %d = HTTP %d %s (%v), want open with blockers %q",
					snapshot.Revision, status, body, err, wantRules)
			}

			waits := make(chan string, 1)
			locks := &issuelock.Locks{Waiting: func(issue string) {
				select {
				case waits <- issue:
				default:
				}
			}}
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Linger: time.Hour, IssueLocks: locks}, quietLogger(), workflowtest.Core)
			generation := 1
			if tc.olderGeneration {
				generation = 2
			}
			if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
				values ($1, $1, 'LEGION', $1, 'admitted', $3, 'in_progress', 'in_progress', 'A', $2)`, issue, snapshot.Revision, generation); err != nil {
				t.Fatalf("fixture: record the admitted issue: %v", err)
			}
			if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, $2, now())`, issue, slotIndex); err != nil {
				t.Fatalf("fixture: record the admission slot: %v", err)
			}
			t.Cleanup(func() {
				if _, err := pool.Exec(context.Background(), `delete from outbox where issue = $1`, issue); err != nil {
					t.Errorf("clear the outbox rows of %s: %v", issue, err)
				}
			})
			outboxReader := &reasonedCloseIssueReader{Client: client}
			runner := &outbox{dispatchProject: project, pool: pool, records: records, dispatch: outboxReader,
				requestClose: client.RequestClose, closeState: client.ReadCloseState, now: time.Now, log: quietLogger(),
				issueLocks:    locks,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			w := &workflowRuntime{pool: pool, bootStore: st, records: records, engine: engine, outbox: runner,
				dispatch: client, dispatchProject: project, projectID: "legion", log: quietLogger(), now: time.Now,
				issueLocks:   locks,
				requestClose: client.RequestClose}
			notices := func() []string {
				t.Helper()
				rows, err := pool.Query(ctx, `select coalesce(payload->>'kind', '') || ': ' || coalesce(payload->>'reason', '') from outbox
					where issue = $1 and kind = $2 order by id`, issue, record.OutboxKindNotice)
				if err != nil {
					t.Fatalf("read the notices of %s: %v", issue, err)
				}
				told, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read the notices of %s: %v", issue, err)
				}
				return told
			}

			namespace := uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-close-request"))
			directClose := func(revision int64) dispatch.CloseRequest {
				return dispatch.CloseRequest{
					RequestID:        uuid.NewSHA1(namespace, fmt.Appendf(nil, "task/%s/%d", issue, revision)).String(),
					ExpectedRevision: revision,
				}
			}
			var rowID int64
			queueArchitectClose := func() {
				t.Helper()
				result, err := intake.ApplyFact(ctx, pool, "api", "architect-document-close-"+issue, intake.CloseRoot{Issue: issue, Reason: reason}, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("fixture: enqueue architect close_root: refusal %v, error %v", result.Refusal, err)
				}
				wantsOneCloseRow(t, pool, issue, "in_progress")
				var queuedReason string
				if err := pool.QueryRow(ctx, `select id, payload->>'reason' from outbox where issue = $1 and kind = 'dispatch_status'`, issue).Scan(&rowID, &queuedReason); err != nil ||
					queuedReason != "Closed at its architect's request: "+reason || rowID <= 0 {
					t.Fatalf("fixture: queued row %d with reason %q, error %v", rowID, queuedReason, err)
				}
			}
			switch {
			case tc.queued:
				unlock := locks.Accept(issue)
				queueArchitectClose()
				unlock()
			case tc.olderGeneration:
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.CloseRequest("in_progress", olderReason, 1), time.Now()))
				if got := statusRowsOf(t, pool, issue); got != 1 {
					t.Fatalf("fixture: the older generation queued %d close rows, want one", got)
				}
			default:
				if got := statusRowsOf(t, pool, issue); got != 0 {
					t.Fatalf("fixture: the issue starts with %d status rows", got)
				}
			}
			if tc.staleBasis {
				dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue,
					map[string]any{"title": "Verify document Close after its basis moved"}, nil, asPerson)
			}

			if tc.queuedUnderLock {
				release := sync.OnceFunc(locks.Accept(issue))
				defer release()
				applied := make(chan error, 1)
				go func() { applied <- w.applyTaskSnapshot(ctx, snapshot, client, nil) }()
				select {
				case err := <-applied:
					t.Fatalf("applyTaskSnapshot returned %v while the architect's acceptance held %s, want it to wait on the issue lock", err, issue)
				case waited := <-waits:
					if waited != issue {
						t.Fatalf("the issue locks saw a wait on %s, want %s", waited, issue)
					}
				case <-time.After(time.Minute):
					t.Fatal("applyTaskSnapshot neither waited on the issue lock nor returned within a minute")
				}
				queueArchitectClose()
				release()
				select {
				case err := <-applied:
					if err != nil {
						t.Fatalf("applyTaskSnapshot: %v", err)
					}
				case <-time.After(time.Minute):
					t.Fatal("applyTaskSnapshot did not return within a minute of the acceptance's release")
				}
			} else if tc.lockHeldThroughClose {
				applied := make(chan error, 1)
				go func() { applied <- w.applyTaskSnapshot(ctx, snapshot, client, nil) }()
				select {
				case <-posting:
				case err := <-applied:
					t.Fatalf("applyTaskSnapshot returned %v before it sent the direct Close", err)
				case <-time.After(time.Minute):
					t.Fatal("applyTaskSnapshot sent no direct Close within a minute")
				}
				accepted := make(chan func(), 1)
				go func() { accepted <- locks.Accept(issue) }()
				select {
				case unlock := <-accepted:
					unlock()
					t.Fatalf("an architect acceptance took the lock of %s while the direct Close was in flight", issue)
				case waited := <-waits:
					if waited != issue {
						t.Fatalf("the issue locks saw a wait on %s, want %s", waited, issue)
					}
				case <-time.After(time.Minute):
					t.Fatal("the architect acceptance neither waited on the issue lock nor took it within a minute")
				}
				releaseHold()
				select {
				case err := <-applied:
					if err != nil {
						t.Fatalf("applyTaskSnapshot: %v", err)
					}
				case <-time.After(time.Minute):
					t.Fatal("applyTaskSnapshot did not return within a minute of the direct Close's answer")
				}
				select {
				case unlock := <-accepted:
					unlock()
				case <-time.After(time.Minute):
					t.Fatal("the architect acceptance did not take the lock within a minute of the direct Close's answer")
				}
			} else if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
				t.Fatalf("applyTaskSnapshot: %v", err)
			}

			wantPosts := []dispatch.CloseRequest{directClose(snapshot.Revision)}
			wantStatus, wantStatusRows := "done", 0
			switch {
			case architectClose:
				if len(posts) != 0 {
					t.Errorf("applyTaskSnapshot POSTed Close before draining the architect's outbox: %+v", posts)
				}
				if got := dispatchStatusOf(t, board.base, board.token, issue); got != "in_progress" {
					t.Errorf("Dispatch status before draining = %q, want in_progress", got)
				}
				wantsOneCloseRow(t, pool, issue, "in_progress")
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run Close outbox: %v", err)
				}
				if outboxReader.revision < snapshot.Revision {
					t.Fatalf("outbox read issue revision %d after workflow snapshot %d", outboxReader.revision, snapshot.Revision)
				}
				wantPosts = []dispatch.CloseRequest{{
					RequestID:        uuid.NewSHA1(namespace, fmt.Appendf(nil, "%s/%s/%d/%d", project, issue, rowID, outboxReader.revision)).String(),
					ExpectedRevision: outboxReader.revision,
				}}
				if got := statusRowsOf(t, pool, issue); got != 0 {
					t.Errorf("after running Close, %d status rows remain, want zero", got)
				}
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run reason comment outbox: %v", err)
				}
			case tc.staleBasis:
				if !slices.Equal(posts, wantPosts) {
					t.Fatalf("the close on the stale basis sent %+v, want %+v", posts, wantPosts)
				}
				if got := dispatchStatusOf(t, board.base, board.token, issue); got != "in_progress" {
					t.Fatalf("Dispatch status after a close on a stale basis = %q, want in_progress", got)
				}
				if told := notices(); len(told) != 0 {
					t.Errorf("a close on a stale basis told the architect %q, want nothing", told)
				}
				fresh := read()
				if fresh.Revision <= snapshot.Revision {
					t.Fatalf("fixture: the title edit left the workflow at revision %d, want past %d", fresh.Revision, snapshot.Revision)
				}
				if err := w.applyTaskSnapshot(ctx, fresh, client, nil); err != nil {
					t.Fatalf("applyTaskSnapshot at the current basis: %v", err)
				}
				wantPosts = append(wantPosts, directClose(fresh.Revision))
			case tc.checkPending:
				wantStatus = "in_progress"
				if told := notices(); len(told) != 1 || !strings.HasPrefix(told[0], "close-refused: ") || !strings.Contains(told[0], "CLOSE_CHECK_PENDING") {
					t.Errorf("the architect's notices = %q, want one close-refused notice that names CLOSE_CHECK_PENDING", told)
				}
			case tc.olderGeneration:
				wantStatusRows = 1
			}
			if !slices.Equal(posts, wantPosts) {
				t.Errorf("signed Close POSTs = %+v, want %+v", posts, wantPosts)
			}
			if got := statusRowsOf(t, pool, issue); got != wantStatusRows {
				t.Errorf("status rows at the end = %d, want %d", got, wantStatusRows)
			}
			if got := dispatchStatusOf(t, board.base, board.token, issue); got != wantStatus {
				t.Errorf("Dispatch status = %q, want %s", got, wantStatus)
			}

			events, err := client.EventsAfter(ctx, issue, snapshot.Revision)
			if err != nil {
				t.Fatalf("read the exact issue events after workflow revision %d: %v", snapshot.Revision, err)
			}
			wantRequest := wantPosts[len(wantPosts)-1].RequestID
			var closed, comments int
			var closedSeq int64
			for _, raw := range events {
				var event struct {
					Type     string `json:"type"`
					IssueKey string `json:"issue_key"`
					Seq      int64  `json:"seq"`
					Actor    struct {
						ID     string `json:"id"`
						Proven bool   `json:"proven"`
					} `json:"actor"`
					Payload struct {
						Status string `json:"status"`
						Body   string `json:"body"`
						Close  *struct {
							Disposition string `json:"disposition"`
							RequestID   string `json:"request_id"`
						} `json:"close"`
					} `json:"payload"`
				}
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatalf("decode event: %v", err)
				}
				switch event.Type {
				case "issue.closed":
					closed++
					closedSeq = event.Seq
					mark := event.Payload.Close
					if event.IssueKey != issue || event.Payload.Status != "done" || mark == nil || mark.Disposition != "verified" ||
						mark.RequestID != wantRequest || event.Actor.ID != "legion-daemon:LEGION" || !event.Actor.Proven {
						t.Errorf("issue.closed = %s, want the verified daemon Close under request %s", raw, wantRequest)
					}
				case "comment.created":
					comments++
					wantBody := fmt.Sprintf("Closed at its architect's request: %s\n\n<!-- legion-outbox:%d -->", reason, rowID)
					if !architectClose || event.IssueKey != issue || event.Actor.ID != "legion-daemon:LEGION" || !event.Actor.Proven ||
						closedSeq <= snapshot.Revision || event.Seq <= closedSeq || event.Payload.Body != wantBody {
						t.Errorf("comment = %s, want only the architect's reason from row %d after its Close event", raw, rowID)
					}
				}
			}
			wantClosed, wantComments := 1, 0
			if tc.checkPending {
				wantClosed = 0
			}
			if architectClose {
				wantComments = 1
			}
			if closed != wantClosed || comments != wantComments {
				t.Errorf("read %d issue.closed events and %d comments, want %d and %d", closed, comments, wantClosed, wantComments)
			}
		})
	}
}
