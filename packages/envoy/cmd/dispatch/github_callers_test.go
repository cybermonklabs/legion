package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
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
//	git grep -n -E '\b(client|github|GitHub)\.(AppIdentity|ArtifactZip|Branch|CheckRun|CheckSource|ClosePullRequest|CommitCheckRuns|CommitCheckSuites|CommitOnBranch|CommitStatuses|CreateCheckRun|CreateIssueComment|DefaultBranch|Deliveries|DeliveryPermissions|Dir|DirFiles|File|GraphQL|HasCommit|Installation|Installed|ListInstallationRepositoriesByID|ListInstallations|ListIssueCommentsSince|NewestIssueCloseEventSince|Read|ReadConditionalWithin|ReadInstallations|ReadPastHold|ReadWithin|Redeliver|Ref|RepositoryChecksToken|RepositoryContentsToken|RepositoryPullRequestsToken|RepositoryToken|RepositoryTokenWithStatuses|Token|UpdateCheckRunOutput)\b' -- 'packages/envoy/internal/dispatch/*.go' 'packages/envoy/cmd/dispatch/*.go' ':!*_test.go' ':!packages/envoy/internal/dispatch/githubapp/*'
//
// finds them; each call site that no path of the server reaches is named below with its reason.
// Two of the call sites are method values, the token mints the merge window evaluator hands its
// token cache (mergewindow/evaluator.go), and two matching lines are comments
// (delivery/github_prs.go and redeliver/doc.go). The methods are every exported githubapp.Client
// method that sends a request: each `func (c *Client)` of the package but RequestDeadline,
// TokenScope, RateBucket, OwnCalls, AppJWTCalls and SecondaryUntil, which read the client's own
// state. The reached call sites are grouped by the code path that reaches each one, one row for
// each path a tag of its own covers:
//
//   - results: api/results_ci.go, from both results routes (deriveCIResults).
//   - proxy: githubapi/proxy.go, from the proxy's mount (routes/router.go).
//   - api: api/settings_delivery.go, api/architecture_source.go, api/github_app_installation.go,
//     specresults and the delivery reads a route makes (branch.go, commit_held.go, merges.go,
//     pull_request_heads.go), all under the route table's one tag; the delivery settings save
//     stands for them.
//   - merge_window: delivery/window_reconcile.go, from its pass and its refresh, and the head row
//     a pass writes (pull_request_heads.go); and mergewindow/evaluator.go and evaluator_state.go,
//     from the evaluator's pass (mergewindow.Run and Evaluator.Pass), whose first call, the check
//     token's mint, stands for its contents token's mint, its App identity read, its check-run
//     reads and its check-run writes.
//   - webhook_intake: delivery/intake.go, github_prs.go, github_runs.go and github_pages.go, from
//     the GitHub intake and the job intake.
//   - architecture_import: architecture/importer.go and flight.go, from the leased pass and the
//     import a push starts.
//   - delivery_reconcile: delivery/reconcile.go, the delivery reads it shares with the intakes,
//     and prclose/close.go and records.go, the close of stale pull requests that a pass runs on
//     its own context after its head refresh (delivery.Reconcile.ClosePullRequests), which the
//     row leaves off.
//   - ci_reconcile: cireconcile/pass.go, apps.go and heads.go, from the leased pass.
//   - ci_verify: cireconcile/verify.go and heads.go, from the verify loop's answers to a verify
//     request and to a read request.
//   - webhook_redelivery: redeliver/sweep.go.
//   - rate_reading: cmd/dispatch/ratereading.go.
//
// Reached by no path of the server yet (so no row drives them):
//
//   - delivery/ci_results.go (RepositoryToken and File in CIResults.readCaller) and
//     delivery/github_runs.go's ReadArtifactFile (RepositoryToken and ArtifactZip, called only
//     from delivery/ci_results.go): only CIResults.Read reaches them, and only that package's
//     own test builds a CIResults (NewCIResults). The other three sites in
//     delivery/github_runs.go (fetchWorkflowRunsPage, FetchWorkflowRun and readRunPages) are
//     reached by webhook_intake and delivery_reconcile above.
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
	// read, and an approval no writers-only read has answered, which the merge window's refresh
	// reads.
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('CALL', 'CALL', 'alice'), ('ARCH', 'ARCH', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('ARCH', 'acme/arch', 'main', 1, '{"kind":"session","id":"test"}');
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ('acme/window', 5, 'alice', 1, 'APPROVED', 'sha5', now());
	`); err != nil {
		t.Fatalf("seed the projects, the architecture source and the approval: %v", err)
	}
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	natsClient := startDispatchStream(t, []string{natsURL}, nil)

	// A core reset set from the start keeps every caller from waiting for the rate reading's first
	// read (serverRateGitHub.serve), and that read closes coreResetReady once.
	fake := &serverRateGitHub{
		graphQLReset:   time.Now().Add(time.Hour).Unix(),
		coreReset:      time.Now().Add(time.Hour).Unix(),
		coreResetReady: make(chan struct{}),
	}
	var answered atomic.Int64
	server := githubtest.Serve(t, githubtest.Spec{Handle: fake.serve, Record: func(r *http.Request) {
		// GET /rate_limit costs nothing, and the Counter records no call to it.
		if r.URL.Path != "/rate_limit" {
			answered.Add(1)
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

	_, pemText := githubapptest.Key(t)
	app := &auth.AppConfig{ID: 4242, ClientID: "Iv1.callers", PEM: pemText}
	boot := resolveWith(t, map[string]string{"DISPATCH_GITHUB_API_BASE": server.URL})
	broker := events.NewBroker()
	attributor := delivery.NewAttributor(refs.Renames{})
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

	// The results read's issue: a check CI proves, read at the head of the issue's open pull
	// request.
	var issue struct{ Key string }
	if err := json.Unmarshal(call(t, http.MethodPost, "/api/v1/issues", `{"project":"CALL","title":"Callers","spec":"A spec\n"}`, http.StatusCreated), &issue); err != nil {
		t.Fatalf("decode the issue: %v", err)
	}
	verification, err := json.Marshal(map[string]string{"name": "verification.md", "content": ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
		"The server builds at the head.\n:::\n"})
	if err != nil {
		t.Fatal(err)
	}
	call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", string(verification), http.StatusCreated)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ('acme/results', 3, $1, 'legion/work', 'main', 'open', $2, now(), now())
	`, fmt.Sprintf("%040d", 3), issue.Key); err != nil {
		t.Fatalf("store the head of the issue's pull request: %v", err)
	}

	// Both delivery intakes, idle until a row publishes their event: the GitHub intake hands a
	// push to the architecture importer, as main's does.
	intakeCtx, stopIntakeCtx := context.WithCancel(t.Context())
	stopIntakes, err := delivery.StartIntakes(intakeCtx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, database.Pool, intakeLeasesOf(t, database.Pool), appCtx.GitHub(), broker, nil, appCtx.Architecture(), attributor, nil)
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
		reconciler, err := ciReconciler(natsClient, database, app, server.URL, "", time.Minute, &registeredInstance{}, counter, requests, refs.Renames{})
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
	window := delivery.NewWindowReconcile(database.Pool, appCtx.GitHub(), &windowCIRecords{client: natsClient}, []string{"acme/window"}, nil).
		WithHeads(attributor, broker)

	for _, row := range []struct {
		name, caller, kind string
		drive              func(t *testing.T)
	}{
		{"results_v1", "the results read of GET /api/v1/issues/{key}/results", "results", func(t *testing.T) {
			call(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", "", http.StatusOK)
		}},
		{"results_v2", "the results read of GET /api/v2/issues/{key}/checks", "results", func(t *testing.T) {
			call(t, http.MethodGet, "/api/v2/issues/"+issue.Key+"/checks", "", http.StatusOK)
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
					return delivery.LoadWindowSnapshot(ctx, database.Pool, repo, now)
				},
			}
			evaluator.Pass(t.Context())
		}},
		{"github_intake", "the GitHub intake's handling of a merged pull request", "webhook_intake", func(t *testing.T) {
			publishGitHubEvent(t, natsClient, contracts.GithubResourceSubject("acme", "deploy", "pr", "77"), map[string]string{
				"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/deploy", "number": "77", "author": "octocat",
				"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", 77),
			})
			testwait.Eventually(t, "the GitHub intake to handle and acknowledge the merged pull request", func() bool {
				events := consumer(bus.DispatchDeliveryDurable)
				return events != nil && events.AckFloor.Consumer >= 1 && events.NumAckPending == 0 && kinds.rowTotal() > 0
			})
		}},
		{"job_intake", "the job intake's read of a tracked deploy run's jobs", "webhook_intake", func(t *testing.T) {
			before := answered.Load()
			publishGitHubEvent(t, natsClient, "notifications.github.acme.deploy.job.9001.completed", map[string]string{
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
		{"ci_reconcile", "the CI reconcile's leased pass (cireconcile.Reconciler.Pass)", "ci_reconcile", func(t *testing.T) {
			ciReconcilerFor(t).Pass(t.Context())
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
		{"webhook_redelivery", "the webhook redelivery sweep", "webhook_redelivery", func(t *testing.T) {
			sweeper, err := webhookSweeper(natsClient, database, app, server.URL, boot.NATSReplicas, counter)
			if err != nil || sweeper == nil {
				t.Fatalf("build the webhook redelivery sweep: %v, %v", sweeper, err)
			}
			sweepLeases := leases(t, "webhook redelivery")
			leasedPass(t, "the webhook redelivery sweep", func(ctx context.Context, record githubreads.Recorder) {
				sweeper.GitHubReads = record
				sweeper.Run(ctx, time.Hour, sweepLeases)
			})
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
