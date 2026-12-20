package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every caller of the GitHub client in the server counts its calls under a caller kind of its own
// (githubrate.WithCaller), and no call counts as other or, where a narrower kind names its
// caller, as api. Each row drives one caller once, built as main builds it, against one counting
// fake GitHub (serverRateGitHub, the rate reading's), whose Counter tells a recorder the kind of
// every call (githubrate.Counter.SetRecorder), and reads the kinds recorded while the row ran: the
// row fails where any call of its caller counts under another kind than its own, and where its
// caller made no call at all.
//
// The rows cover every call site of the GitHub client that a path of the server reaches, as
//
//	git grep -n -E '\b(client|github|GitHub)\.(AppIdentity|ArtifactZip|Branch|BranchRuleChecks|CheckRun|CheckRunAnnotationMessages|CheckRunsAt|CheckSource|ClosePullRequest|CommitCheckRuns|CommitCheckSuites|CommitOnBranch|CommitStatuses|CommitTree|CompleteCheckRun|CreateCheckRun|CreateIssueComment|DefaultBranch|DeliveryPage|DeliveryPermissions|Dir|DirFiles|File|FileAtRefs|ForceCancel|GitCommit|GraphQL|HasCommit|HeadWorkflowRuns|Installation|Installed|ListCommitPullRequests|ListInstallationRepositoriesByID|ListInstallations|ListIssueCommentsSince|ListPullRequestFiles|ListRepositoryArtifacts|ListWorkflowRunArtifacts|ListWorkflowRunAttemptJobs|ListWorkflowRunJobs|ListWorkflowRuns|ListWorkflowRunsAtHead|MergePullRequestAsync|MergeRequestStatus|NewestIssueCloseEventSince|PullRequestCommitMessages|Read|ReadConditionalWithin|ReadInstallations|ReadListPages|ReadPastHold|ReadToken|ReadWithin|Redeliver|Ref|RepositoryAuthority|RepositoryAuthorityREST|RepositoryChecksToken|RepositoryContentsToken|RepositoryInstallation|RepositoryPullRequestsToken|RepositoryToken|RepositoryTokenWithStatuses|SquashMergePullRequest|Token|UpdateCheckRunOutput|WriteToken)\b' -- 'packages/envoy/internal/dispatch/*.go' 'packages/envoy/cmd/dispatch/*.go' ':!*_test.go' ':!packages/envoy/internal/dispatch/githubapp/*'
//
// finds them, and a path of the server reaches every call site it finds but one: the token mint
// of delivery.SearchMergedPullRequests (github_prs.go), which only tests call.
// Four of the call sites are method values: the token mints the merge window evaluator hands its
// token cache (mergewindow/evaluator.go), and the cancel client's ReadToken and WriteToken, which
// the cancel worker's pass hands takeToken (mergewindow/cancel/modes.go, readToken and
// writeToken). Two matching lines are comments (delivery/github_prs.go and redeliver/doc.go), and
// nine name go-github's type github.CheckRun, which shares the CheckRun method's name
// (cireconcile/heads.go and cireconcile/verify.go). The
// methods include every exported githubapp.Client method that sends a request: each
// `func (c *Client)` of the package but RequestDeadline, TokenScope, RateBucket, OwnCalls,
// AppJWTCalls and SecondaryUntil, which read the client's own state. ReadToken, WriteToken, Read,
// ReadListPages and ForceCancel also cover each exported method of the cancel App's own client
// (githubapp.CancelClient). The reached call sites are grouped by the code path that reaches each
// one, one row for each path a tag of its own covers:
//
//   - results: api/results_comparison.go's read of a result commit's pull requests (delivery
//     github_prs.go's ListCommitPullRequests and its token), from both results routes
//     (readIssueChecks). The routes read each check CI proves from Dispatch's own CI record in its
//     database, so they ask GitHub nothing for CI: each row holds its route to no listing of a
//     commit's check runs.
//   - proxy: githubapi/proxy.go, from the proxy's mount (routes/router.go).
//   - api: api/settings_delivery.go, api/architecture_source.go, api/github_app_installation.go,
//     api/forward_merges.go (getForwardMerges's contents-token mint and its base-branch read),
//     api/github_snippet.go and api/github_snippet_authority.go (the snippet route's file read and
//     its authority recheck, whose shared fetch keeps the route's context values through
//     context.WithoutCancel), specresults and the delivery reads a route makes (branch.go,
//     commit_held.go, merges.go, pull_request_heads.go, and github_prs.go's read of a commit's pull
//     requests), all under the route table's one tag (routeContext); the delivery settings save
//     stands for them.
//   - merge_window: delivery/window_reconcile.go, from its pass and its refresh, and the head row
//     a pass writes (pull_request_heads.go); and mergewindow/evaluator.go and evaluator_state.go,
//     from the evaluator's pass (mergewindow.Run and Evaluator.Pass), whose first call, the check
//     token's mint, stands for its contents token's mint, its renewal of the check token
//     (Evaluator.renew, through mintCheckToken), its read of a held repository's installation
//     (RepositoryInstallation), its App identity read, its check-run reads and its check-run
//     writes, all on the context of the pass.
//   - webhook_intake: delivery/intake.go, github_prs.go, github_runs.go and github_pages.go, from
//     the GitHub intake and the job intake; and delivery/ci_results.go, from the GitHub intake's
//     read of a completed CI-results run (readCIResultsRun), whose row reads a push run as far as
//     its caller's file (CIResults.readCaller's RepositoryToken and File).
//   - architecture_import: architecture/importer.go, flight.go and ci_checks_map.go (the CI checks
//     map's read of the repository's default branch), from the leased pass and the import a push
//     starts.
//   - delivery_reconcile: delivery/reconcile.go, the delivery reads it shares with the intakes,
//     and prclose/close.go and records.go, the close of stale pull requests that a pass runs on
//     its own context after its head refresh (delivery.Reconcile.ClosePullRequests), which the
//     row leaves off.
//   - parent_pull_requests: delivery/parent_pull_requests.go, the step of the delivery reconcile's
//     pass that moves a fork's parent's pull request to the parent's key and reads each such open
//     row on its timer (delivery.Reconcile.ReadParentPullRequests), with the refresh it reads
//     through (pull_request_heads.go), on a context the step tags itself. The row drives the step
//     alone, since the pass around it makes delivery_reconcile calls of its own.
//   - ci_reconcile: cireconcile/pass.go, start.go, apps.go and heads.go (a head's whole read, its
//     listing of the head's workflow runs, HeadWorkflowRuns, among it), from the leased pass,
//     start.go's from the start read of a process's first pass (readStart), whose query of the
//     CI rollups of the heads it takes up (askRollups's RepositoryToken, queryRollups's GraphQL)
//     the row makes it send with a second head that has no record; and delivery/ci_results.go,
//     github_runs.go (ReadArtifactFile among them) and the spec files' reader (specresults),
//     from the pass's reads of the CI-results runs an event missed (readCIResultsRuns), whose row
//     reads a scheduled run as far as its report's download (ReadArtifactFile's RepositoryToken
//     and ArtifactZip).
//   - ci_verify: cireconcile/verify.go and heads.go (the whole read, HeadWorkflowRuns among it),
//     from the verify loop's answers to a verify request and to a read request.
//   - ci_repair: cievents/repair.go and repair_readers.go and lanerepair/lanerepair.go and
//     publisher.go, from the delivery reconcile's CI repair step as startup_delivery.go builds it
//     (ciRepairStep, with its own client), whose row seeds one need of each reader so its pass
//     reads a check run (CheckRunJSON), a suite (CheckSuiteJSON), a workflow run (WorkflowRunJSON),
//     an attempt (WorkflowRunAttemptJSON), a page of a suite's runs (SuiteCheckRunsPageJSON) and a
//     status context's newest status (StatusContextJSON, a GraphQL query). envoy-dispatch ci-backfill
//     (ci_backfill_run.go, CommitStatusList and ReadListPages) is a process of its own with a counter
//     of its own, which no path of the server reaches: TestTheBackfillsCallsCountUnderCIBackfill
//     holds its calls to ci_backfill.
//   - webhook_redelivery: redeliver/listing.go and sweep.go.
//   - rate_reading: cmd/dispatch/ratereading.go.
//   - merge_group_cancel: mergewindow/cancel/github.go and modes.go, from the cancel worker's pass
//     (mergecancel.Worker.Pass), its event's asking run recorded (mergecancel.RecordRun) so the
//     pass reads it. Its first call, the installation lookup of the read token's mint (readToken,
//     through ReadToken), stands for its reads, its write token's mint (writeToken, through
//     WriteToken) and its force-cancels, all on the pass's context (Worker.work, pass.startHold).
//   - merge_bot: the merge bot as main builds it (newMergeBot). Each method of its GitHub surfaces
//     tags a context of its own merge_bot (mergebotgithub's botRepo), so a row drives each such
//     method, and its first call stands for the others it makes on that context: the reads of
//     mergebotgithub's reads.go, completed_attempts.go, removal_event.go, staging_reads.go and
//     flaky_record.go (Bot.GitHub, StagingGitHub and Flaky) with the delivery reads they make
//     (merge_bot_reads.go among them), the landing's reads of a branch's head, of a commit and of
//     the open pull requests (StagingGitHub's BranchHead, Commit and OpenPullRequests,
//     mergebot.LandReads), the staging read of a cancelled job's annotations (listAttemptJobs)
//     after its jobs' listing, and land_writes.go's writes (Bot.Writes, mergebot.LandWrites) on the
//     context their write tags: its check post, its squash merge, its stack merge and its read of a
//     stack merge request. Those writes go out on the writer's App client (mergeBotWriter) with a
//     grant of the secrets broker, which the rig stands in for with a placeholder grant
//     (censusGrants) and the App's own client, so they reach the fake. Confirmed hands its context
//     to Read, which tags it. Bot.Tokens (cmd/dispatch/merge_bot_broker.go) and the landing's grant
//     taken ahead of a merge (Bot.Writes.PrepareMerge) ask the broker alone and call no GitHub.
//     api/gate_results.go and its reads, the merge bot's results read (api.GateReader.ResultsAt),
//     run on the context mergebot.Bot tags merge_bot before it calls Results (Bot.readIssue):
//     Bot.issueResults, for each ready pull request of a window's judgement, and
//     Bot.stagingReadyAtConclusion, for each member of a staging whose run ended. The read at a
//     head answers each check CI proves from Dispatch's own CI record and lists no check run, so its
//     calls to GitHub are those of its ordinary read, which it makes where a check names branches,
//     and of the acceptance carry's contents-token mint. The
//     merge_bot_issue_results and merge_bot_staging_readiness rows drive each of those two tags
//     through Bot.Step, on a pull request of the bot's issue, whose check names its branch; the
//     merge_bot_results row drives ResultsAt on a context it tags so, and its comparison's read
//     stands for the acceptance carry's contents-token mint (GateReader.contentsToken) on the same
//     context. The merge_bot_issue_results and merge_bot_results rows also hold the read to no
//     listing of check runs.
//
// Each CIResults.Read makes its calls on the one context its caller tags, so a call site of
// ci_results.go or ReadArtifactFile that one of the two rows' reads stops before counts under that
// caller's kind as the sites it reaches do.
func TestEveryGitHubCallerCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	seedDeliverySettings(t, database)
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	if err := delivery.UpsertRun(t.Context(), database.Pool, delivery.DeliveryRun{
		Repo: "acme/deploy", RunID: 9001, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha9001",
		HeadCommitAt: started.Add(-time.Minute), StartedAt: started, URL: "https://github.com/acme/deploy/actions/runs/9001",
	}); err != nil {
		t.Fatalf("seed the running deploy run the job intake tracks: %v", err)
	}
	// The project of the results read's issue, the architecture source both architecture imports
	// read, an approval no writers-only read has answered, which the merge window's refresh reads,
	// and the project whose default repository's CI-results runs the GitHub intake and the CI
	// reconcile pass read (ciResultsGitHub).
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('CALL', 'CALL', 'alice'), ('ARCH', 'ARCH', 'alice');
		insert into projects (key, name, default_assignee, default_repo) values ('CIR', 'CIR', 'alice', '`+ciResultsRepo+`');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('ARCH', 'acme/arch', 'main', 1, '{"kind":"session","id":"test"}');
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ('acme/window', 5, 'alice', 1, 'APPROVED', 'sha5', now());
	`); err != nil {
		t.Fatalf("seed the projects, the architecture source and the approval: %v", err)
	}
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	natsClient := connectDispatchPublisher(t, natsURL, natsURL)
	// The rows' GitHub events go out on a publisher of the test's own (connectEventPublisher), not
	// on natsClient, which the callers share as main makes it.
	eventPublisher := connectEventPublisher(t, natsURL)

	// A core reset set from the start keeps every caller from waiting for the rate reading's first
	// read (serverRateGitHub.serve), and that read closes coreResetReady once.
	fake := &serverRateGitHub{
		graphQLReset:   time.Now().Add(time.Hour).Unix(),
		coreReset:      time.Now().Add(time.Hour).Unix(),
		coreResetReady: make(chan struct{}),
	}
	ciResults := newCIResultsGitHub(func() int64 {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.coreReset
	})
	// rollupQueries counts the GraphQL queries the fake was sent, so the CI reconcile row shows
	// that its pass's start read asked for the CI rollups (cireconcile.readRollups), and
	// checkRunListings the listings of a commit's check runs, which neither the results routes
	// nor the merge bot's results read makes any of.
	var answered, rollupQueries, checkRunListings atomic.Int64
	// repairReads are the reads the fake was sent of the CI repair row's repository, by method and
	// path, so that row shows each of its readers sent its request.
	var repairReads sync.Map
	// paths counts the requests the fake was sent by path, for a row that asserts which of its
	// calls reached GitHub beside the kinds they counted under.
	var pathsMu sync.Mutex
	paths := map[string]int{}
	sentTo := func(path string) int {
		pathsMu.Lock()
		defer pathsMu.Unlock()
		return paths[path]
	}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !ciResults.serve(w, r) {
			fake.serve(w, r)
		}
	}, Record: func(r *http.Request) {
		// GET /rate_limit costs nothing, and the Counter records no call to it.
		if r.URL.Path != "/rate_limit" {
			answered.Add(1)
		}
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
			rollupQueries.Add(1)
		}
		pathsMu.Lock()
		paths[r.URL.Path]++
		pathsMu.Unlock()
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs") {
			checkRunListings.Add(1)
		}
		if strings.HasPrefix(r.URL.Path, "/repos/"+ciRepairCensusRepo+"/") ||
			r.URL.Path == "/graphql" && r.Header.Get("User-Agent") == ciRepairUserAgent {
			repairReads.Store(r.Method+" "+r.URL.Path, r.Header.Get("User-Agent"))
		}
	}})
	kinds := &gitHubCallKinds{row: map[string]int{}}
	counter := githubrate.NewCounter()
	counter.SetRecorder(kinds.record)
	// settle waits until the Counter has recorded every call the fake was sent, so no call of one
	// row is read as the next row's.
	settle := func(t *testing.T) {
		t.Helper()
		testwait.Until(t, "the counter to record every call the fake GitHub was sent", func() (string, bool) {
			sent, recorded := answered.Load(), kinds.total()
			return fmt.Sprintf("the fake was sent %d calls and the counter recorded %d", sent, recorded), sent == recorded
		})
	}

	_, pemText := githubtest.Key(t)
	app := &auth.AppConfig{ID: 4242, ClientID: "Iv1.callers", PEM: pemText}
	boot := resolveWith(t, map[string]string{"DISPATCH_GITHUB_API_BASE": server.URL})
	broker := events.NewBroker()
	attributor := delivery.NewAttributor()
	appCtx, err := appContextFor(t, boot, routes.AppContextOptions{
		Store: database, App: app, GitHubRate: counter, Events: broker, Lifetime: t.Context(),
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx)
	t.Cleanup(func() {
		testwait.Returns(t, "the router's background work to end once the test's lifetime ended", background.Wait)
	})
	// call serves a request of the signed-in person the dashboard sends from its own origin.
	call := func(t *testing.T, method, path, body string, want int) []byte {
		t.Helper()
		request := signedIn(t, httptest.NewRequest(method, "http://dispatch.test"+path, strings.NewReader(body)), dispatchTestLogin)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, response.Code, want, response.Body.String())
		}
		return response.Body.Bytes()
	}

	// The results read's issue, of acme/results: c1, a check CI proves, read at the head of the
	// issue's open pull request from Dispatch's own CI record, which asks GitHub nothing; and c2, a
	// check whose pass each results row stores at a commit of its own that no stored head names
	// (storeResultsPass), so that row's read asks GitHub for that commit's pull requests in
	// acme/results (serverRateGitHub.serve answers none). A writer's read claims each commit it
	// asks of, so the second row would ask nothing of the first row's commit.
	var issue struct{ Key string }
	if err := json.Unmarshal(call(t, http.MethodPost, "/api/v1/issues", `{"project":"CALL","title":"Callers","spec":"A spec\n","repo":"acme/results"}`, http.StatusCreated), &issue); err != nil {
		t.Fatalf("decode the issue: %v", err)
	}
	verification, err := json.Marshal(map[string]string{"name": "verification.md", "content": ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
		"The server builds at the head.\n:::\n\n:::check{#c2 surface=\"cli\" run=\"go test ./...\"}\nThe server's tests pass.\n:::\n"})
	if err != nil {
		t.Fatal(err)
	}
	var issueDocument struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if created := call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", string(verification), http.StatusCreated); json.Unmarshal(created, &issueDocument) != nil || issueDocument.Artifact.ID == "" {
		t.Fatalf("decode the results read's Verification document %s", created)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ('acme/results', 3, $1, 'legion/work', 'main', 'open', $2, now(), now())
	`, fmt.Sprintf("%040d", 3), issue.Key); err != nil {
		t.Fatalf("store the head of the issue's pull request: %v", err)
	}
	// storeResultsPass stores c2's pass of the results read's issue at commit.
	storeResultsPass := func(t *testing.T, commit string) {
		t.Helper()
		if tag, err := database.Pool.Exec(t.Context(), `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
				check_sha256, role, commit_sha, verdict, failed, actor)
			select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'pass', 0,
				'{"kind":"user","id":"alice"}'::jsonb
			from document_blocks where artifact_id = $3::uuid and block_id = 'c2'`,
			issue.Key, commit, issueDocument.Artifact.ID); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store c2's pass at %s: %d rows, %v", commit, tag.RowsAffected(), err)
		}
	}
	// The merge bot's issue: c1, a check CI proves, and c2, which names the branch of the issue's
	// one pull request, acme/results#4, so the gate's read at #4's head runs its ordinary read
	// beside it (api.GateReader.ResultsAt), the read whose calls to GitHub remain. #4 is a part on
	// c2's branch, so c1, a check of the whole issue, is not yet due there, and that read lists no
	// check run. c2's pass at botResultCommit, a commit no stored head names, has that read ask
	// GitHub for the commit's pull requests in acme/results, the issue's own repository
	// (serverRateGitHub.serve answers none). This build, at block schema 19, creates a check's
	// branches, so the document is written as any other.
	botHead, botResultCommit := fmt.Sprintf("%040d", 4), fmt.Sprintf("%040d", 14)
	var botIssue struct{ Key string }
	if err := json.Unmarshal(call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"CALL","title":"The merge bot reads its issue","spec":"The bot reads the results of its issue.\n","repo":"acme/results"}`, http.StatusCreated), &botIssue); err != nil {
		t.Fatalf("decode the merge bot's issue: %v", err)
	}
	botVerification, err := json.Marshal(map[string]string{"name": "verification.md", "content": ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
		"The server builds at the head.\n:::\n\n:::check{#c2 surface=\"cli\" run=\"go test ./...\" branches=\"legion/bot-work\"}\nThe part passes at its own head.\n:::\n"})
	if err != nil {
		t.Fatal(err)
	}
	created := call(t, http.MethodPost, "/api/v1/issues/"+botIssue.Key+"/artifacts", string(botVerification), http.StatusCreated)
	var botDocument struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(created, &botDocument); err != nil || botDocument.Artifact.ID == "" {
		t.Fatalf("decode the merge bot's Verification document %s: %v", created, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ('acme/results', 4, $1, 'legion/bot-work', 'main', 'open', $2, now(), now())
	`, botHead, botIssue.Key); err != nil {
		t.Fatalf("store the head of the merge bot's pull request: %v", err)
	}
	if tag, err := database.Pool.Exec(t.Context(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'pass', 0,
			'{"kind":"user","id":"alice"}'::jsonb
		from document_blocks where artifact_id = $3::uuid and block_id = 'c2'`,
		botIssue.Key, botResultCommit, botDocument.Artifact.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store c2's pass at %s: %d rows, %v", botResultCommit, tag.RowsAffected(), err)
	}

	// Both delivery intakes, idle until a row publishes their event: the GitHub intake hands a
	// push to the architecture importer, as main's does.
	intakeCtx, stopIntakeCtx := context.WithCancel(t.Context())
	stopIntakes, err := delivery.StartIntakes(intakeCtx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, database.Pool, intakeLeasesOf(t, database.Pool), appCtx.GitHub(), broker, nil, appCtx.Architecture(), attributor, nil, nil, nil)
	if err != nil {
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		stopIntakeCtx()
		stopIntakes()
	})
	consumer := func(durable string) *natsgo.ConsumerInfo {
		info, err := natsClient.JS().ConsumerInfo(bus.Stream, durable)
		if err != nil {
			return nil
		}
		return info
	}
	testwait.Eventually(t, "both intakes' durables bound", func() bool {
		events, jobs := consumer(bus.DispatchDeliveryDurable), consumer(bus.DispatchJobDurable)
		return events != nil && events.PushBound && jobs != nil && jobs.PushBound
	})

	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases := func(t *testing.T, name string) duty.Leases {
		t.Helper()
		pool, err := callers.For(name)
		if err != nil {
			t.Fatalf("reserve the lease pool for %s: %v", name, err)
		}
		return pool
	}
	// leasedPass runs loop, a leased loop whose first pass runs at once, until that pass recorded
	// its attempt at reading GitHub (githubreads.Finish), and then stops it.
	leasedPass := func(t *testing.T, what string, loop func(ctx context.Context, record githubreads.Recorder)) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		var once sync.Once
		done := make(chan struct{})
		go func() {
			defer close(done)
			loop(ctx, func(context.Context, githubreads.Read, bool, string) error {
				once.Do(func() { close(ended) })
				return nil
			})
		}()
		testwait.Receive(t, what+"'s first pass to end", ended)
		cancel()
		testwait.Receive(t, what+" to stop", done)
	}
	ciReconcilerFor := func(t *testing.T) *cireconcile.Reconciler {
		t.Helper()
		requests := newCIVerifyWatch()
		t.Cleanup(func() { endCIVerifyWatch(requests.End, time.Time{}) })
		reconciler, err := ciReconciler(natsClient, database, app, server.URL, "", time.Minute, &registeredInstance{}, counter, requests)
		if err != nil || reconciler == nil {
			t.Fatalf("build the CI reconcile: %v, %v", reconciler, err)
		}
		return reconciler
	}
	// verifyAnswer writes the request key holds, value, to the CI bucket, as the listener writes
	// one, and runs the verify loop until a pass answered it with a call to GitHub.
	verifyAnswer := func(t *testing.T, key, value string) {
		t.Helper()
		reconciler := ciReconcilerFor(t)
		if _, err := ciStateBucket(t, natsURL).Create(key, []byte(value)); err != nil {
			t.Fatalf("write %s: %v", key, err)
		}
		testwait.Eventually(t, "a verify pass that answers "+key, func() bool {
			reconciler.Verify(t.Context())
			return kinds.rowTotal() > 0
		})
	}
	window := delivery.NewWindowReconcile(database.Pool, appCtx.GitHub(), cistore.NewClientReader(natsClient), []string{"acme/window"}, nil).
		WithHeads(attributor, broker)
	// Each merge_bot row but the first reads a repository no other row reads, so the client's
	// repository cache holds none of it and the row's first read of it is a call the fake answers.
	bot := newMergeBot(boot, database.Pool, appCtx.GitHub(), appCtx.APIDeps(), nil, mergeBotWriter{grants: censusGrants{}, gitHub: appCtx.GitHub()})
	// stepBot runs one Step of a merge bot built as main builds it, for repo in print mode or in
	// stage mode, after a window judgement that admits pull request #4 at the head of the merge
	// bot's issue, so the bot asks that issue's results. The rig serves no conflict worker, so the
	// bot's worker refuses every request.
	refusingWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the census rig serves no conflict worker", http.StatusServiceUnavailable)
	}))
	t.Cleanup(refusingWorker.Close)
	stepBot := func(t *testing.T, repo string, stage bool) {
		t.Helper()
		mode := mergebot.ModePrint
		if stage {
			mode = mergebot.ModeStage
		}
		stepBoot := boot
		stepBoot.MergeBotModes = mergebot.Modes{repo: mode}
		stepBoot.MergeBotGroupSizes = mergebot.GroupSizes{repo: 4}
		stepped := newMergeBot(stepBoot, database.Pool, appCtx.GitHub(), appCtx.APIDeps(), conflicts.NewClient(refusingWorker.URL, nil), mergeBotWriter{})
		var passAt time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
			t.Fatal(err)
		}
		const fingerprint = "census-window-input"
		if _, err := database.Pool.Exec(t.Context(), `insert into merge_window_passes(repo,completed) values($1,$2)`, repo, fingerprint); err != nil {
			t.Fatalf("record the window pass of %s: %v", repo, err)
		}
		pr := mergewindow.PullRequest{Number: 4, Head: botHead, FactsHead: botHead, ChecksHead: botHead, HeadRef: "legion/bot-work", BaseRef: "main",
			Approvals:        []mergewindow.Approval{{Reviewer: "alice", Commit: botHead}},
			SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"}, Mergeable: mergewindow.MergeableYes,
			Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: botIssue.Key}}
		stepped.OnEvaluation(t.Context(), repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: strings.Repeat("c", 40),
			PullRequests: []mergewindow.PullRequest{pr}}, mergewindow.Evaluation{Judgement: storetest.Judgement(t, database.Pool, passAt), PassAt: passAt,
			InputFingerprint: fingerprint, Admissions: []mergewindow.Admission{{Number: 4, Head: botHead, Kind: mergewindow.Free}}})
		stepped.OnPass(t.Context(), repo)
		stepped.Step(t.Context())
	}

	for _, row := range []struct {
		name, caller, kind string
		drive              func(t *testing.T)
	}{
		{"results_v1", "the results read of GET /api/v1/issues/{key}/results", "results", func(t *testing.T) {
			storeResultsPass(t, fmt.Sprintf("%040d", 13))
			listed := checkRunListings.Load()
			call(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", "", http.StatusOK)
			if listings := checkRunListings.Load() - listed; listings != 0 {
				t.Errorf("the v1 results read listed check runs %d times; want none, the route reading CI from Dispatch's record", listings)
			}
		}},
		{"results_v2", "the results read of GET /api/v2/issues/{key}/checks", "results", func(t *testing.T) {
			storeResultsPass(t, fmt.Sprintf("%040d", 15))
			listed := checkRunListings.Load()
			call(t, http.MethodGet, "/api/v2/issues/"+issue.Key+"/checks", "", http.StatusOK)
			if listings := checkRunListings.Load() - listed; listings != 0 {
				t.Errorf("the v2 checks read listed check runs %d times; want none, the route reading CI from Dispatch's record", listings)
			}
		}},
		{"proxy", "the GitHub proxy, GET /api/github/rest/*", "proxy", func(t *testing.T) {
			call(t, http.MethodGet, "/api/github/rest/repos/acme/widgets/pulls/1", "", http.StatusOK)
		}},
		{"api", "a route of the API, PUT /api/v1/settings/delivery, whose access check reads the deploy repository", "api", func(t *testing.T) {
			call(t, http.MethodPut, "/api/v1/settings/delivery", `{"deploy_repo":"acme/deploy",
				"deploy_workflow_path":".github/workflows/deploy.yaml","pr_checks_workflow_path":".github/workflows/pr.yaml",
				"production_job_names":["production"],"population_authors":["octocat"]}`, http.StatusOK)
		}},
		{"rate_reading", "the rate reading's pass", "rate_reading", func(t *testing.T) {
			readPasses(t, appCtx.GitHub(), &logtest.Buffer{}, &steppedClock{at: time.Now(), passes: 1})
		}},
		{"merge_window_pass", "the merge window reconcile's complete pass (delivery.WindowReconcile.Pass)", "merge_window", func(t *testing.T) {
			_ = window.Pass(t.Context())
		}},
		{"merge_window_refresh", "the merge window reconcile's refresh (delivery.WindowReconcile.Refresh)", "merge_window", func(t *testing.T) {
			_ = window.Refresh(t.Context())
		}},
		{"merge_window_evaluator", "the merge window evaluator's pass (mergewindow.Evaluator.Pass)", "merge_window", func(t *testing.T) {
			// Built as main builds it, but for the conflict worker: the repository is one no fact of
			// the window names, which no client of this rig has asked GitHub about, so the pass asks
			// the worker nothing and its first call to GitHub is the check token's mint, which reads
			// the repository's installation.
			evaluator := &mergewindow.Evaluator{
				Pool:   database.Pool,
				GitHub: appCtx.GitHub(),
				Repos:  []string{"acme/evaluated"},
				Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
					return attributor.LoadWindowSnapshot(ctx, database.Pool, repo, now)
				},
			}
			evaluator.Pass(t.Context())
		}},
		{"github_intake", "the GitHub intake's handling of a merged pull request", "webhook_intake", func(t *testing.T) {
			publishGitHubEvent(t, eventPublisher, contracts.GithubResourceSubject("acme", "deploy", "pr", "77"), map[string]string{
				"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/deploy", "number": "77", "author": "octocat",
				"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", 77),
			})
			testwait.Eventually(t, "the GitHub intake to handle and acknowledge the merged pull request", func() bool {
				events := consumer(bus.DispatchDeliveryDurable)
				return events != nil && events.AckFloor.Consumer >= 1 && events.NumAckPending == 0 && kinds.rowTotal() > 0
			})
		}},
		{"github_intake_ci_results", "the GitHub intake's read of a completed CI-results run (delivery.CIResults.Read, from readCIResultsRun)", "webhook_intake", func(t *testing.T) {
			owner, name, _ := strings.Cut(ciResultsRepo, "/")
			file := strings.ReplaceAll(contracts.CIResultsPushPath[strings.LastIndex(contracts.CIResultsPushPath, "/")+1:], ".", "_")
			publishGitHubEvent(t, eventPublisher, contracts.GithubWorkflowSubject(owner, name, file, "completed"), map[string]string{
				"kind": "workflow", "action": "completed", "repo": ciResultsRepo, "path": contracts.CIResultsPushPath,
				"event": "push", "branch": "topic", "head_branch": "topic", "status": "completed", "conclusion": "success",
				"head_sha": ciResultsHead, "run_id": strconv.Itoa(ciResultsPushRun), "run_attempt": "1",
			})
			callerFile := "/repos/" + ciResultsRepo + "/contents/" + contracts.CIResultsPushPath
			testwait.Eventually(t, "the GitHub intake to read the push run as far as its caller's file, and acknowledge it", func() bool {
				events := consumer(bus.DispatchDeliveryDurable)
				return ciResults.saw(callerFile) && events != nil && events.AckFloor.Consumer >= 2 && events.NumAckPending == 0
			})
		}},
		{"job_intake", "the job intake's read of a tracked deploy run's jobs", "webhook_intake", func(t *testing.T) {
			before := answered.Load()
			publishGitHubEvent(t, eventPublisher, "notifications.github.acme.deploy.job.9001.completed", map[string]string{
				"kind": "job", "repo": "acme/deploy", "run_id": "9001", "job_id": "1", "name": "production", "status": "completed", "conclusion": "success",
			})
			testwait.Eventually(t, "the job intake to read the run's jobs", func() bool {
				return answered.Load() > before && kinds.rowTotal() > 0
			})
			stopIntakeCtx()
			stopIntakes()
		}},
		{"architecture_import", "the architecture import's leased pass", "architecture_import", func(t *testing.T) {
			importer := appCtx.Architecture()
			architectureLeases := leases(t, "architecture import")
			leasedPass(t, "the architecture import", func(ctx context.Context, record githubreads.Recorder) {
				importer.GitHubReads = record
				architecture.Run(ctx, importer, architectureLeases, true)
			})
		}},
		{"architecture_push", "the architecture import a push of the source's branch starts (architecture.Importer.Pushed)", "architecture_import", func(t *testing.T) {
			importer := architecture.NewImporter(database, appCtx.GitHub(), broker)
			synced := func() time.Time {
				var at *time.Time
				if err := database.Pool.QueryRow(t.Context(), `select last_sync_at from architecture_sources where project_key = 'ARCH'`).Scan(&at); err != nil {
					t.Fatalf("read the source's last sync: %v", err)
				}
				if at == nil {
					return time.Time{}
				}
				return *at
			}
			before := synced()
			if err := importer.Pushed(t.Context(), "acme/arch", "main"); err != nil {
				t.Fatalf("hand the push to the importer: %v", err)
			}
			testwait.Eventually(t, "the push's import to record its sync", func() bool { return synced().After(before) })
			importer.Close()
		}},
		{"delivery_reconcile", "the delivery reconcile's leased pass", "delivery_reconcile", func(t *testing.T) {
			reconcileLeases := leases(t, "delivery reconcile")
			leasedPass(t, "the delivery reconcile", func(ctx context.Context, record githubreads.Recorder) {
				delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).RecordGitHubReads(record).FirstPassAtStart().
					Run(ctx, reconcileLeases)
			})
		}},
		{"parent_pull_requests", "the delivery reconcile's read of a fork's parent's pull request (delivery.Reconcile.ReadParentPullRequests)", "parent_pull_requests", func(t *testing.T) {
			// A repository no earlier row reads, so the client's repository cache holds none of it
			// and the step's mint for it looks its installation up.
			const fork, parent = "acme/parent-pull-requests-fork", "acme-upstream/widgets"
			readAt := time.Now().Add(-2 * time.Hour)
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: parent, Number: 7, HeadSHA: fmt.Sprintf("%040d", 7), HeadRef: "legion/work", BaseRef: "main", State: "open",
				AttributionSource: "none", AttributionComplete: true, Title: "the parent's work",
				URL: "https://github.com/" + parent + "/pull/7", ReadVia: fork, EventAt: &readAt, CheckedAt: &readAt,
			}); err != nil {
				t.Fatalf("store the head row of %s#7: %v", parent, err)
			}
			// Gone when the row ends, so no other row's pass meets it.
			defer func() {
				if _, err := database.Pool.Exec(t.Context(), `delete from pull_request_heads where repo = $1 and number = 7`, parent); err != nil {
					t.Errorf("delete the head row of %s#7: %v", parent, err)
				}
			}()
			lookups, reads := sentTo("/repos/"+fork+"/installation"), sentTo("/repos/"+parent+"/pulls/7")
			if err := delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).ReadParentPullRequests(t.Context(), time.Now()); err != nil {
				t.Fatalf("read the parent's pull requests: %v", err)
			}
			if sentTo("/repos/"+fork+"/installation") == lookups || sentTo("/repos/"+parent+"/pulls/7") == reads {
				t.Fatalf("the step sent GitHub no installation lookup of %s or no read of %s#7", fork, parent)
			}
		}},
		{"ci_reconcile", "the CI reconcile's leased pass (cireconcile.Reconciler.Pass): its start read's query of the CI rollups (readStart), its heads, and its read of the CI-results run an event missed (delivery.CIResults.Read)", "ci_reconcile", func(t *testing.T) {
			// A second head with no record beside seedCIReconcileHead's: the start read asks for no
			// rollup of a lone head with no record, which the pass reads whatever its rollup says,
			// and asks for the rollups of two (cireconcile.readRollups).
			eventAt, read := time.Now().Add(-time.Hour), time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: ciReconcileRepository, Number: 8, HeadSHA: fmt.Sprintf("%040d", 8), HeadRef: "second", BaseRef: "main",
				State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the second work",
				URL: "https://github.com/" + ciReconcileRepository + "/pull/8", EventAt: &eventAt, CheckedAt: &read,
			}); err != nil {
				t.Fatalf("store the head row of %s#8: %v", ciReconcileRepository, err)
			}
			queries := rollupQueries.Load()
			ciReconcilerFor(t).Pass(t.Context())
			if rollupQueries.Load() == queries {
				t.Fatal("the pass's start read sent no query of the CI rollups (cireconcile.readRollups), so the row reaches neither call of cireconcile/start.go")
			}
			download := fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", ciResultsRepo, ciResultsArtifact)
			if !ciResults.saw(download) {
				t.Fatalf("the pass's read of CI-results run %d asked for no download of its report (%s)", ciResultsScheduledRun, download)
			}
		}},
		{"ci_verify_request", "the verify loop's answer to a verify request (cireconcile.Reconciler.Verify)", "ci_verify", func(t *testing.T) {
			sha := fmt.Sprintf("%040d", 11)
			verifyAnswer(t, "verify."+cistore.Key("acme", "verified", "11", sha),
				fmt.Sprintf(`{"kind":"verify","owner":"acme","repo":"verified","number":"11","sha":%q,"generation":1}`, sha))
		}},
		{"ci_verify_read_request", "the verify loop's answer to a read request (cireconcile.Reconciler.Verify)", "ci_verify", func(t *testing.T) {
			sha := fmt.Sprintf("%040d", 12)
			verifyAnswer(t, "read."+cistore.Key("acme", "requested", "12", sha),
				fmt.Sprintf(`{"kind":"read","owner":"acme","repo":"requested","number":"12","sha":%q}`, sha))
		}},
		{"ci_repair", "the CI repair step's pass (cievents.RepairStep.Run), built as startup_delivery.go builds it (ciRepairStep)", cievents.RepairCaller, func(t *testing.T) {
			sha := seedCIRepairNeeds(t, database.Pool)
			if err := natsClient.CreateCIDurable(t.Context(), bus.DispatchCIDurableConfig()); err != nil {
				t.Fatalf("create %s: %v", bus.DispatchCIDurable, err)
			}
			step, err := ciRepairStep(natsClient, database, app, server.URL, counter, cievents.DefaultWaits, metrics.New())
			if err != nil || step == nil {
				t.Fatalf("build the CI repair step: %v, %v", step, err)
			}
			step.Run(t.Context(), time.Now().Add(time.Minute))
			for _, read := range []string{"/check-runs/9101", "/check-suites/9200", "/actions/runs/9450", "/actions/runs/9500/attempts/2",
				"/check-suites/9300/check-runs"} {
				agent, sent := repairReads.Load(http.MethodGet + " /repos/" + ciRepairCensusRepo + read)
				if !sent {
					t.Errorf("the repair's pass sent no GET %s of %s", read, ciRepairCensusRepo)
				} else if agent != ciRepairUserAgent {
					t.Errorf("the repair's GET %s carried User-Agent %q, want %q", read, agent, ciRepairUserAgent)
				}
			}
			// The status context ci/marked is read by one GraphQL query, which the store names by its
			// User-Agent alone: the query's commit is in its body.
			if _, sent := repairReads.Load(http.MethodPost + " /graphql"); !sent {
				t.Errorf("the repair's pass sent no GraphQL query for its status context, of %s at %s", ciRepairCensusRepo, sha)
			}
		}},
		{"webhook_redelivery", "the webhook redelivery sweep", "webhook_redelivery", func(t *testing.T) {
			sweeper, err := webhookSweeper(natsClient, database, app, server.URL, boot.NATSReplicas, "", 0, counter)
			if err != nil || sweeper == nil {
				t.Fatalf("build the webhook redelivery sweep: %v, %v", sweeper, err)
			}
			sweepLeases := leases(t, "webhook redelivery")
			leasedPass(t, "the webhook redelivery sweep", func(ctx context.Context, record githubreads.Recorder) {
				sweeper.GitHubReads = record
				sweeper.Run(ctx, time.Hour, sweepLeases)
			})
		}},
		{"merge_group_cancel", "the merge-group cancel worker's pass", "merge_group_cancel", func(t *testing.T) {
			cancelBoot := boot
			cancelBoot.MergeGroupCancels = []mergecancel.Entry{{Repo: "acme/cancelled", Workflow: "ci.yaml"}}
			cancelBoot.CancelApp = &auth.AppConfig{ID: 4343, ClientID: "Iv1.cancel", PEM: pemText}
			client, err := cancelBoot.mergeGroupCancelClient(ratelimit.New(database.Pool), counter)
			if err != nil || client == nil {
				t.Fatalf("build the merge-group cancel client: %v, %v", client, err)
			}
			now := time.Now()
			if _, err := mergecancel.RecordEvent(t.Context(), database.Pool, mergecancel.Delivery{
				Key: "callers-cancel", GUID: "callers-cancel", Repo: "acme/cancelled", Workflow: "ci.yaml",
				Action: mergecancel.ChecksRequested, HeadRef: mergecancel.QueueRefPrefix + "main/pr-1-cancelled",
				HeadSHA: fmt.Sprintf("%040d", 1), BaseRef: "main", BaseSHA: fmt.Sprintf("%040d", 2), IssuedAt: now,
			}, now); err != nil {
				t.Fatalf("record the merge-group event: %v", err)
			}
			if _, err := mergecancel.RecordRun(t.Context(), database.Pool, mergecancel.RunRecord{
				Repo: "acme/cancelled", Workflow: "ci.yaml", ID: 1, Attempt: 1, Event: "merge_group",
				HeadBranch: strings.TrimPrefix(mergecancel.QueueRefPrefix, "refs/heads/") + "main/pr-1-cancelled",
				HeadSHA:    fmt.Sprintf("%040d", 1), Status: "in_progress", UpdatedAt: now,
			}, now); err != nil {
				t.Fatalf("record the asking run: %v", err)
			}
			worker := &mergecancel.Worker{DB: database.Pool, GitHub: client, Entries: cancelBoot.MergeGroupCancels}
			worker.Pass(t.Context())
		}},
		{"merge_bot", "the merge bot's pull request and removal-event reads (Bot.GitHub)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.GitHub.PullRequest(t.Context(), "acme/widgets", 1)
			_, _, _ = bot.GitHub.RemovalEvent(t.Context(), "acme/widgets", 1, fmt.Sprintf("%040d", 1))
		}},
		{"merge_bot_merge_group_runs", "the merge bot's read of a merge group's runs (Bot.GitHub.MergeGroupRuns)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.GitHub.MergeGroupRuns(t.Context(), "acme/bot-merge-group-runs", fmt.Sprintf("%040d", 21))
		}},
		{"merge_bot_changes", "the merge bot's read of a member's change (Bot.GitHub.Changes)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.GitHub.Changes(t.Context(), "acme/bot-changes", 22, fmt.Sprintf("%040d", 22))
		}},
		{"merge_bot_failed_targets", "the merge bot's read of a staging run's failed jobs (Bot.StagingGitHub.FailedTargets)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.StagingGitHub.FailedTargets(t.Context(), "acme/bot-failed-targets", mergebot.GroupRun{ID: 23, Attempt: 1})
		}},
		{"merge_bot_event_runs", "the merge bot's read of a staging commit's push runs (Bot.StagingGitHub.EventRuns)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.StagingGitHub.EventRuns(t.Context(), "acme/bot-event-runs", fmt.Sprintf("%040d", 24), mergebot.StagingRunEvent)
		}},
		{"merge_bot_run_jobs", "the merge bot's read of a run's jobs (Bot.StagingGitHub.RunJobs)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.StagingGitHub.RunJobs(t.Context(), "acme/bot-run-jobs", 25)
		}},
		{"merge_bot_executed_targets", "the merge bot's read of a run's executed targets (Bot.StagingGitHub.ExecutedTargets)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.StagingGitHub.ExecutedTargets(t.Context(), "acme/bot-executed-targets", 26)
		}},
		{"merge_bot_attempt_started", "the merge bot's read of a run attempt's start (Bot.StagingGitHub.AttemptStarted)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.StagingGitHub.AttemptStarted(t.Context(), "acme/bot-attempt-started", 27, 1)
		}},
		{"merge_bot_branch_head", "the landing's read of the default branch's head (Bot.StagingGitHub's BranchHead)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.StagingGitHub.(mergebot.LandReads).BranchHead(t.Context(), "acme/bot-branch-head", "main")
		}},
		{"merge_bot_commit", "the landing's read of a commit's tree and parents (Bot.StagingGitHub's Commit)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.StagingGitHub.(mergebot.LandReads).Commit(t.Context(), "acme/bot-commit", fmt.Sprintf("%040d", 28))
		}},
		{"merge_bot_open_pull_requests", "the start sweep's list of the open pull requests (Bot.StagingGitHub's OpenPullRequests)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.StagingGitHub.(mergebot.LandReads).OpenPullRequests(t.Context(), "acme/bot-open-pull-requests")
		}},
		{"merge_bot_post_check", "the merge bot's post of its check run (Bot.Writes.PostCheck)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.Writes.PostCheck(t.Context(), "acme/bot-post-check", githubapp.CheckRunPost{})
		}},
		{"merge_bot_squash_merge", "the landing's squash merge of a pull request at its tested head (Bot.Writes.SquashMerge)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.Writes.SquashMerge(t.Context(), "acme/bot-squash-merge", 34, fmt.Sprintf("%040d", 34), false)
		}},
		{"merge_bot_merge_stack", "the landing's merge of a GitHub stack through its top layer (Bot.Writes.MergeStack)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.Writes.MergeStack(t.Context(), "acme/bot-merge-stack", 38, fmt.Sprintf("%040d", 38), false)
		}},
		{"merge_bot_stack_merge", "the landing's read of a stack merge request (Bot.Writes.StackMerge)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.Writes.StackMerge(t.Context(), "acme/bot-stack-merge", 39, "0b3d5f7e-0000-4000-8000-000000000039")
		}},
		{"merge_bot_flaky_record", "the merge bot's read of the main record a retry is confirmed by (Bot.Flaky.Confirmed)", mergebot.GitHubCaller, func(t *testing.T) {
			flakyBoot := boot
			flakyBoot.MergeBotRetryRecord = "on"
			_, _ = newMergeBot(flakyBoot, database.Pool, appCtx.GitHub(), appCtx.APIDeps(), nil, mergeBotWriter{}).Flaky.
				Confirmed(t.Context(), "acme/bot-flaky-record", "//:target", strings.Repeat("a", 64), 37, time.Now())
		}},
		{"merge_bot_issue_results", "the merge bot's results read of each ready pull request of a window's judgement (Bot.Step, issueResults)", mergebot.GitHubCaller, func(t *testing.T) {
			listed := checkRunListings.Load()
			stepBot(t, "acme/bot-issue-results", false)
			if listings := checkRunListings.Load() - listed; listings != 0 {
				t.Errorf("the bot's step listed check runs %d times; want none, the gate's read at a head answering from Dispatch's CI record", listings)
			}
		}},
		{"merge_bot_staging_readiness", "the merge bot's results read at a staging's conclusion (Bot.Step, stagingReadyAtConclusion)", mergebot.GitHubCaller, func(t *testing.T) {
			id := uuid.MustParse(stagingID)
			stagings := mergebotstore.New(database.Pool)
			if ok, err := stagings.StartStaging(t.Context(), mergebot.Staging{Repo: stagingRepo, ID: id, Group: id, BaseSHA: strings.Repeat("c", 40),
				Members: []mergebot.Member{{Number: 4, Head: botHead}}}); err != nil || !ok {
				t.Fatalf("seed the staging: %t, %v", ok, err)
			}
			if ok, err := stagings.RecordStagingBuild(t.Context(), stagingRepo, id, stagingSHA, strings.Repeat("b", 40), []string{stagingSHA}); err != nil || !ok {
				t.Fatalf("seed the staging's build: %t, %v", ok, err)
			}
			if _, err := database.Pool.Exec(t.Context(), `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at,run)
				values ($1,$2,1,$3,'first',now(),$4)`, stagingRepo, stagingID, stagingRef, stagingRun); err != nil {
				t.Fatalf("seed the staging's push: %v", err)
			}
			stepBot(t, stagingRepo, true)
			var ended bool
			if err := database.Pool.QueryRow(t.Context(), `select ended_at is not null from merge_bot_stagings where repo=$1 and id=$2`,
				stagingRepo, stagingID).Scan(&ended); err != nil || !ended {
				t.Fatalf("the step did not end the staging at its run's conclusion: ended %t, %v", ended, err)
			}
		}},
		{"merge_bot_results", "the merge bot's results read (api.GateReader.ResultsAt)", mergebot.GitHubCaller, func(t *testing.T) {
			reader := api.NewGateReader(appCtx.APIDeps(), nil)
			ctx := githubrate.WithCaller(t.Context(), mergebot.GitHubCaller)
			listed := checkRunListings.Load()
			if _, err := reader.ResultsAt(ctx, botIssue.Key, botHead, "acme/results", "", 4); err != nil {
				t.Fatalf("read the merge bot's results: %v", err)
			}
			if listings := checkRunListings.Load() - listed; listings != 0 {
				t.Errorf("the gate's read at a head listed check runs %d times; want none", listings)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			settle(t)
			kinds.take()
			row.drive(t)
			settle(t)
			counted := kinds.take()
			t.Logf("%s: the counter recorded %v", row.caller, counted)
			if len(counted) == 0 {
				t.Fatalf("%s made no call to GitHub the counter recorded", row.caller)
			}
			if _, own := counted[row.kind]; !own || len(counted) > 1 {
				t.Errorf("%s's calls to GitHub counted under %v, want every one under %s", row.caller, counted, row.kind)
			}
		})
	}
}

// gitHubCallKinds is the caller kind of each call to GitHub a Counter told it of
// (githubrate.Counter.SetRecorder): how many calls the row that runs made under each kind, and how
// many calls it was told of in all.
type gitHubCallKinds struct {
	mu       sync.Mutex
	row      map[string]int
	recorded int
}

func (k *gitHubCallKinds) record(call githubrate.Call) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.row[call.Caller]++
	k.recorded++
}

// take answers the row's calls by kind, and starts the next row's count.
func (k *gitHubCallKinds) take() map[string]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	row := k.row
	k.row = map[string]int{}
	return row
}

// rowTotal is how many calls the row that runs made so far.
func (k *gitHubCallKinds) rowTotal() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	total := 0
	for _, count := range k.row {
		total += count
	}
	return total
}

// total is how many calls the Counter told of in all.
func (k *gitHubCallKinds) total() int64 {
	k.mu.Lock()
	defer k.mu.Unlock()
	return int64(k.recorded)
}

// censusGrants stands in for the merge bot's session at the secrets broker: each profile's grant
// is a placeholder, which the census's fake GitHub takes as it takes any token.
type censusGrants struct{}

func (censusGrants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	return brokertokens.Grant{Profile: profile, Placeholder: "census-placeholder-" + profile}, nil
}

// The CI-results runs of the rows that drive the reader of CI-results runs (delivery.CIResults):
// ciResultsRepo is the default repository of the seeded project CIR, ciResultsPushRun the completed
// push run of ci-results-push.yaml the GitHub intake reads, ciResultsScheduledRun the completed
// scheduled run of ci-results.yaml, the one run the CI reconcile pass lists, both at ciResultsHead,
// and ciResultsJob and ciResultsArtifact the scheduled run's go-checks job and its report.
const (
	ciResultsRepo         = "acme/ciresults"
	ciResultsHead         = "7100710071007100710071007100710071007100"
	ciResultsPushRun      = 7101
	ciResultsScheduledRun = 7102
	ciResultsJob          = 601
	ciResultsArtifact     = 7102001
)

// The staging the merge_bot_staging_readiness row seeds: one push to stagingRef, whose run
// stagingRun ciResultsGitHub answers completed and red at stagingSHA.
const (
	stagingRepo = "acme/bot-staging"
	stagingID   = "019404f0-0000-7000-8000-000000000098"
	stagingRef  = "automation/merge-bot/" + stagingID + "/1"
	stagingSHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	stagingRun  = 99
)

// ciResultsSpecFiles is .dispatch/spec at ciResultsHead: one requirement and one program check of
// the job go-checks, so a read of the scheduled run looks for go-checks' report.
var ciResultsSpecFiles = map[string]string{"widgets.yaml": `---
type: requirement
id: the-widgets-hold
kind: behavior
text:
  - The widgets hold on each commit.
---
type: check
id: widget-passes
serves: the-widgets-hold
subject: code
procedure: program
test:
  runner: go
  selector: example.com/widgets TestWidget
  job: go-checks
claim: The widget test passes.
procedure_text:
  - The program runs the widget test one time.
failing_example:
  - A widget test that fails.
`}

// ciResultsGitHub answers, on the callers' fake GitHub, what an installation token reads of
// ciResultsRepo: the two runs, the listing of ci-results.yaml (the scheduled run) and of
// ci-results-push.yaml (none), the scheduled run's jobs and its report's listing, and the spec
// files at ciResultsHead. Every other path of the repository is a 404, the push run's caller file
// and the report's download among them, so the GitHub intake's read of the push run ends at the
// caller's file (CIResults.readCaller) and the CI reconcile pass's read of the scheduled run at the
// report's download (delivery.ReadArtifactFile). It also answers stagingRepo's staging run (the
// merge_bot_staging_readiness row): its listing, its first attempt and that attempt's jobs. It
// records each path it is asked for.
type ciResultsGitHub struct {
	mux   *http.ServeMux
	reset func() int64
	mu    sync.Mutex
	asked map[string]bool
}

func newCIResultsGitHub(reset func() int64) *ciResultsGitHub {
	g := &ciResultsGitHub{mux: http.NewServeMux(), reset: reset, asked: map[string]bool{}}
	encode := func(w http.ResponseWriter, value any) { _ = json.NewEncoder(w).Encode(value) }
	notFound := func(w http.ResponseWriter) { http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound) }
	firstPage := func(r *http.Request) bool { page := r.URL.Query().Get("page"); return page == "" || page == "1" }
	created := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	run := func(id int, path, event, branch string, referenced []any) map[string]any {
		return map[string]any{"id": id, "run_attempt": 1, "path": path, "event": event, "status": "completed", "conclusion": "success",
			"head_branch": branch, "head_sha": ciResultsHead, "created_at": created, "updated_at": created,
			"repository": map[string]any{"full_name": ciResultsRepo}, "referenced_workflows": referenced}
	}
	runs := map[string]map[string]any{
		strconv.Itoa(ciResultsPushRun): run(ciResultsPushRun, contracts.CIResultsPushPath, "push", "topic", []any{map[string]any{
			"path": ciResultsRepo + "/" + contracts.CIResultsPath + "@refs/heads/main", "ref": "refs/heads/main", "sha": ciResultsHead,
		}}),
		strconv.Itoa(ciResultsScheduledRun): run(ciResultsScheduledRun, contracts.CIResultsPath, "schedule", "main", []any{}),
	}
	repo := "/repos/" + ciResultsRepo
	g.mux.HandleFunc("GET "+repo+"/actions/workflows/{file}/runs", func(w http.ResponseWriter, r *http.Request) {
		listed, total := []any{}, 0
		if r.PathValue("file") == contracts.CIResultsPath {
			total = 1
			if firstPage(r) {
				listed = append(listed, runs[strconv.Itoa(ciResultsScheduledRun)])
			}
		}
		encode(w, map[string]any{"total_count": total, "workflow_runs": listed})
	})
	g.mux.HandleFunc("GET "+repo+"/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		held, ok := runs[r.PathValue("id")]
		if !ok {
			notFound(w)
			return
		}
		encode(w, held)
	})
	g.mux.HandleFunc("GET "+repo+"/actions/runs/{id}/attempts/{attempt}/jobs", func(w http.ResponseWriter, r *http.Request) {
		jobs := []any{}
		if firstPage(r) {
			jobs = append(jobs, map[string]any{"id": ciResultsJob, "name": "go-checks", "status": "completed", "conclusion": "success", "run_attempt": 1,
				"head_sha": ciResultsHead, "check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", ciResultsRepo, ciResultsJob)})
		}
		encode(w, map[string]any{"total_count": 1, "jobs": jobs})
	})
	g.mux.HandleFunc("GET "+repo+"/actions/runs/{id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		artifacts := []any{}
		if firstPage(r) {
			artifacts = append(artifacts, map[string]any{"id": ciResultsArtifact, "name": "spec-report--go-checks--1", "size_in_bytes": 1024,
				"digest": "sha256:" + strings.Repeat("0", 64), "expired": false,
				"workflow_run": map[string]any{"id": ciResultsScheduledRun, "head_sha": ciResultsHead}})
		}
		encode(w, map[string]any{"total_count": 1, "artifacts": artifacts})
	})
	g.mux.HandleFunc("GET "+repo+"/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") != ciResultsHead+":"+specresults.Dir {
			notFound(w)
			return
		}
		entries := []any{}
		for name, content := range ciResultsSpecFiles {
			entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(content)})
		}
		encode(w, map[string]any{"sha": "tree-" + ciResultsHead, "truncated": false, "tree": entries})
	})
	g.mux.HandleFunc("GET "+repo+"/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		content, ok := ciResultsSpecFiles[strings.TrimPrefix(r.PathValue("sha"), "blob-")]
		if !ok {
			notFound(w)
			return
		}
		encode(w, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	})
	staging := "/repos/" + stagingRepo
	stagingAttempt := map[string]any{"id": stagingRun, "run_attempt": 1, "head_sha": stagingSHA, "head_branch": stagingRef, "event": "push",
		"path": ".github/workflows/ci.yaml", "status": "completed", "conclusion": "failure", "created_at": created, "run_started_at": created, "updated_at": created,
		"actor": map[string]any{"login": "example-app[bot]"}}
	g.mux.HandleFunc("GET "+staging+"/actions/workflows/ci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		listed := []any{}
		if firstPage(r) {
			listed = append(listed, stagingAttempt)
		}
		encode(w, map[string]any{"total_count": 1, "workflow_runs": listed})
	})
	g.mux.HandleFunc(fmt.Sprintf("GET %s/actions/runs/%d/attempts/1", staging, stagingRun), func(w http.ResponseWriter, _ *http.Request) {
		encode(w, stagingAttempt)
	})
	g.mux.HandleFunc(fmt.Sprintf("GET %s/actions/runs/%d/attempts/1/jobs", staging, stagingRun), func(w http.ResponseWriter, r *http.Request) {
		jobs := []any{}
		if firstPage(r) {
			jobs = append(jobs,
				map[string]any{"name": "test-arm64 (1)", "check_run_url": "https://api.github.com/repos/" + stagingRepo + "/check-runs/501", "status": "completed",
					"conclusion": "failure", "completed_at": created, "steps": []any{map[string]any{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": mergebot.CIOKCheck, "status": "completed", "conclusion": "failure",
					"steps": []any{map[string]any{"name": "Check every job", "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": mergebot.PrivateNamesCheck, "status": "completed", "conclusion": "success"})
		}
		encode(w, map[string]any{"total_count": 3, "jobs": jobs})
	})
	return g
}

// serve answers r where an installation token asks for a path of ciResultsRepo or stagingRepo,
// with the core budget's headers the fake GitHub's other answers carry, and reports whether it
// answered.
func (g *ciResultsGitHub) serve(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_") ||
		!strings.HasPrefix(r.URL.Path, "/repos/"+ciResultsRepo+"/") && !strings.HasPrefix(r.URL.Path, "/repos/"+stagingRepo+"/") {
		return false
	}
	g.mu.Lock()
	g.asked[r.URL.Path] = true
	g.mu.Unlock()
	header := w.Header()
	header.Set("X-RateLimit-Resource", githubrate.Core)
	header.Set("X-RateLimit-Limit", "5000")
	header.Set("X-RateLimit-Used", "250")
	header.Set("X-RateLimit-Remaining", "4750")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(g.reset(), 10))
	g.mux.ServeHTTP(w, r)
	return true
}

// saw reports whether an installation token asked for path.
func (g *ciResultsGitHub) saw(path string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[path]
}

// ciRepairCensusRepo is the repository of the CI repair row's head, which no other row reads.
const ciRepairCensusRepo = "acme/repaired"

// seedCIRepairNeeds stores, at the head of an open pull request of ciRepairCensusRepo, one object of
// each need whose reader the CI repair row drives, each owed since an hour before: an unresolved
// run (need 4, its read), a suite stored from a marker (need 5), a short completed suite (need 3,
// its runs' listing), a completed GitHub Actions suite with no workflow run (need 8, the run its
// run's URL names), a workflow run with attempts 1 and 3 (need 7, attempt 2), and a status context
// stored from a marker (need 5, the commit's status list). It answers the head.
func seedCIRepairNeeds(t *testing.T, pool *store.Pool) string {
	t.Helper()
	sha := strings.Repeat("e", 40)
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, state, event_at) values ($1, 21, $2, 'open', now())`,
		`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status,
			conclusion, html_url, unresolved, unresolved_at, first_stored_at, last_delivery_at, last_message_at, stream_seq,
			stream_epoch, delivery)
		values (9101, 1, $1, $2, 'flaky', 9999, 'other-ci', 9100, 'completed', 'failure', 'https://ci.example/9101', true,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 1, 1, 'r1'),
		(9301, 1, $1, $2, 'listed', 9999, 'other-ci', 9300, 'completed', 'success', 'https://ci.example/9301', false, null,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 2, 1, 'r2'),
		(9401, 1, $1, $2, 'actions', 15368, 'github-actions', 9400, 'completed', 'success',
			'https://github.com/' || $1 || '/actions/runs/9450/job/9401', false, null,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 3, 1, 'r3')`,
		`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
			latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, body_omitted, first_stored_at,
			last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (9200, 1, $1, $2, 9999, 'other-ci', 'queued', '', 0, true, now() - interval '1 hour', null, true,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 4, 1, 's1'),
		(9300, 1, $1, $2, 9999, 'other-ci', 'completed', 'success', 2, true, now() - interval '1 hour', 1, false,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 5, 1, 's2'),
		(9400, 1, $1, $2, 15368, 'github-actions', 'completed', 'success', 1, true, now() - interval '1 hour', 1, false,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 6, 1, 's3')`,
		`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion,
			run_started_at, updated_at, first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (9500, 1, 9510, $1, $2, '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', now() - interval '2 hours',
			now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours', 7, 1, 'w1'),
		(9500, 3, 9510, $1, $2, '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', now() - interval '1 hour',
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 8, 1, 'w3')`,
		`insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_delivery_at,
			last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, 'ci/marked', true, now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 9, 1, 'c1')`,
	} {
		if _, err := pool.Exec(t.Context(), statement, ciRepairCensusRepo, sha); err != nil {
			t.Fatalf("seed the CI repair row's needs: %v\n%s", err, statement)
		}
	}
	return sha
}
