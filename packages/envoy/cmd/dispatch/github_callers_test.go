//go:build testhooks

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"

	dispatchapp "github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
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
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestEveryGitHubCallerCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cieventstest.ServeForTest(t, database.Pool)
	seedDeliverySettings(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		update delivery_settings set population_authors = array['octocat'];
		insert into projects (key, name, default_assignee) values ('CALL', 'CALL', 'alice'), ('ARCH', 'ARCH', 'alice');
		insert into projects (key, name, default_assignee, default_repo) values ('CIR', 'CIR', 'alice', '`+ciResultsRepo+`');
		insert into project_repository_ids (project, repo, repository_id) values ('CALL', 'acme/deploy', 4242);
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
	eventPublisher := connectEventPublisher(t, natsURL)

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
	tell := newTellGitHub()
	var answered, requests, checkRunListings, workflowReads atomic.Int64
	var repair ciRepairCensus
	var pathsMu sync.Mutex
	paths := map[string]int{}
	sentTo := func(path string) int {
		pathsMu.Lock()
		defer pathsMu.Unlock()
		return paths[path]
	}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !tell.serve(w, r) && !ciResults.serve(w, r) {
			fake.serve(w, r)
		}
	}, Record: func(r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/rate_limit" {
			answered.Add(1)
		}
		workflow, single := strings.CutPrefix(r.URL.EscapedPath(), "/repos/acme/deploy/actions/workflows/")
		if r.Method == http.MethodGet && single && !strings.Contains(workflow, "/") {
			workflowReads.Add(1)
		}
		pathsMu.Lock()
		paths[r.URL.Path]++
		pathsMu.Unlock()
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs") {
			checkRunListings.Add(1)
		}
		repair.record(r)
	}})
	kinds := &gitHubCallKinds{row: map[string]int{}, seen: map[string]bool{}}
	t.Cleanup(func() {
		for kind := range kinds.seen {
			if !slices.Contains(dispatchGitHubCallers, kind) {
				t.Errorf("a call counted under caller kind %q, which dispatchGitHubCallers does not list", kind)
			}
		}
	})
	counter := githubrate.NewCounter()
	counter.SetRecorder(kinds.record)
	settle := func(t *testing.T) {
		t.Helper()
		testwait.Until(t, "the counter to record every call the fake GitHub was sent", func() (string, bool) {
			sent, recorded := answered.Load(), kinds.total()
			return fmt.Sprintf("the fake was sent %d calls and the counter recorded %d", sent, recorded), sent == recorded
		})
	}

	_, pemText := githubtest.Key(t)
	app := &auth.AppConfig{ID: 5151, ClientID: "Iv1.callers", PEM: pemText}
	boot := resolveWith(t, map[string]string{"DISPATCH_GITHUB_API_BASE": server.URL})
	broker := events.NewBroker()
	attributor := delivery.NewAttributor()
	appCtx, err := appContextFor(t, boot, routes.AppContextOptions{
		Store: database, App: app, GitHubRate: counter, Events: broker, Lifetime: t.Context(),
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx, dispatchapp.MountAPI, roles.All)
	t.Cleanup(func() {
		testwait.Returns(t, "the router's background work to end once the test's lifetime ended", background.Wait)
	})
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
		with heads as (
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
			values ('acme/results', 4, $1, 'legion/bot-work', 'main', 'open', $2, now(), now()),
				('acme/bot-issue-results', 4, $1, 'legion/bot-work', 'main', 'open', $2, now(), now()),
				($3, 4, $1, 'legion/bot-work', 'main', 'open', $2, now(), now())
		)
		insert into design_gate_publications(issue,published_at,open,open_present) values($2,now(),true,true)
	`, botHead, botIssue.Key, stagingRepo); err != nil {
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

	intakeCtx, stopIntakeCtx := context.WithCancel(t.Context())
	stopIntakes, err := delivery.StartIntakes(intakeCtx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
		},
		Pool:       database.Pool,
		Leases:     intakeLeasesOf(t, database.Pool),
		GitHub:     appCtx.GitHub(),
		Broker:     broker,
		Pushes:     appCtx.Architecture(),
		Attributor: attributor,
	},
		delivery.WithMergedHeadClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		stopIntakeCtx()
		stopIntakes()
	})
	consumer := func(durable string) *natsgo.ConsumerInfo {
		info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable)
		if err != nil {
			return nil
		}
		return info
	}
	testwait.Eventually(t, "the GitHub intake's durable bound", func() bool {
		events := consumer(consumernames.DispatchDeliveryDurable)
		return events != nil && events.PushBound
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
	window := delivery.NewWindowReconcile(database.Pool, appCtx.GitHub(), cievents.StoreReader{Queryer: database.Pool}, []string{"acme/window"}, nil).
		WithHeads(attributor, broker)
	bot := newMergeBot(boot, database.Pool, appCtx.GitHub(), appCtx.APIDeps(), nil, mergeBotWriter{grants: censusGrants{}, gitHub: appCtx.GitHub()}, nil)
	seedTell := func(t *testing.T, repo string, number int) mergebot.StagingLeft {
		t.Helper()
		var now time.Time
		if err := database.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		head := fmt.Sprintf("%040d", number)
		group := mergebot.Group{Repo: repo, ID: uuid.Must(uuid.NewV7()), BaseSHA: strings.Repeat("c", 40), Mode: mergebot.ModeLand, Size: 4, PassAt: now,
			Judgement: storetest.Judgement(t, database.Pool, now), Members: []mergebot.Member{{Number: number, Head: head}}}
		records := mergebotstore.New(database.Pool)
		if ok, err := records.RecordGroup(t.Context(), group); err != nil || !ok {
			t.Fatalf("record the group of %s#%d: %t, %v", repo, number, ok, err)
		}
		staging := mergebot.Staging{Repo: repo, ID: uuid.Must(uuid.NewV7()), Group: group.ID, BaseSHA: group.BaseSHA, Members: group.Members}
		if ok, err := records.StartStaging(t.Context(), staging, nil); err != nil || !ok {
			t.Fatalf("start the staging of %s#%d: %t, %v", repo, number, ok, err)
		}
		return mergebot.StagingLeft{Repo: repo, Staging: staging.ID, Number: number, Head: head, Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	}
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
		stepped := newMergeBot(stepBoot, database.Pool, appCtx.GitHub(), appCtx.APIDeps(), conflicts.NewClient(refusingWorker.URL, nil), mergeBotWriter{}, nil)
		if stage {
			stepped.StagingGitHub = censusStagingReads{StagingReads: stepped.StagingGitHub}
		}
		reads := 0
		readResults := stepped.Results
		stepped.Results = func(ctx context.Context, issueKey, head, repo, base string, number int) (mergebot.IssueResults, error) {
			reads++
			answer, err := readResults(ctx, issueKey, head, repo, base, number)
			if err != nil || !answer.Read || len(answer.Failing) != 1 || answer.Failing[0] != "c2" {
				t.Errorf("gate results = %+v, %v; want the missing c2 at the stored head", answer, err)
			}
			return answer, err
		}
		var passAt time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
			t.Fatal(err)
		}
		const fingerprint = "census-window-input"
		if _, err := database.Pool.Exec(t.Context(), `insert into merge_window_passes(repo,completed) values($1,$2)`, repo, fingerprint); err != nil {
			t.Fatalf("record the window pass of %s: %v", repo, err)
		}
		pr := mergewindow.PullRequest{Number: 4, Head: botHead, FactsHead: botHead, ChecksHead: botHead, HeadRef: "legion/bot-work", BaseRef: "main",
			SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"},
			Rank:             mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: botIssue.Key}}
		base := strings.Repeat("c", 40)
		mergewindowtest.SetGitHubInputs(&pr, base)
		stepped.OnEvaluation(t.Context(), repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: base, EventCIEvidence: true,
			GitHubReadinessCompleteAt: &passAt, PullRequests: []mergewindow.PullRequest{pr}}, mergewindow.Evaluation{Judgement: storetest.Judgement(t, database.Pool, passAt), PassAt: passAt,
			InputFingerprint: fingerprint, Admissions: []mergewindow.Admission{{Number: 4, Head: botHead, Kind: mergewindow.Free}}})
		stepped.OnPass(t.Context(), repo)
		stepped.Step(t.Context())
		wantReads := 1
		if stage {
			wantReads = 2
		}
		if reads < wantReads {
			t.Fatalf("bot read the gate %d times, want at least %d", reads, wantReads)
		}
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
		{"api", "the delivery settings save and its GitHub access check and workflow reads", "api", func(t *testing.T) {
			before := workflowReads.Load()
			call(t, http.MethodPut, "/api/v2/settings/delivery", `{"deploy_repo":"acme/deploy",
				"deploy_workflow_path":".github/workflows/deploy.yaml","pr_checks_workflow_path":".github/workflows/pr.yaml",
				"production_job_names":["production"],"population_authors":["octocat"]}`, http.StatusOK)
			if read := workflowReads.Load() - before; read != 2 {
				t.Errorf("the delivery settings save read %d workflows, want two", read)
			}
		}},
		{"rate_reading", "the rate reading's pass", "rate_reading", func(t *testing.T) {
			readPasses(t, appCtx.GitHub(), &logtest.Buffer{}, &steppedClock{at: time.Now(), passes: 1})
		}},
		{"merge_state", "the merge-state reader's pass over a record that owes a read (mergeStateLoop)", "merge_state", func(t *testing.T) {
			if err := mergestate.Open(t.Context(), natsClient, 1); err != nil {
				t.Fatalf("open the merge-state bucket: %v", err)
			}
			owed := mergestate.Record{PullRequest: mergestate.PullRequest{Owner: "acme", Repo: "merge-state", Number: "7"}, Owed: true, OwedSeq: 1}
			value, err := json.Marshal(owed)
			if err != nil {
				t.Fatal(err)
			}
			bucket := &mergestate.Bound{Client: natsClient, Log: slog.New(slog.DiscardHandler)}
			if _, err := bucket.Create(mergestate.Key(owed.PullRequest), value); err != nil {
				t.Fatalf("store the record that owes a read: %v", err)
			}
			loop, err := mergeStateLoop(natsClient, database, app, server.URL, counter, nil)
			if err != nil || loop == nil {
				t.Fatalf("build the merge-state loop: %v, %v", loop, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			asked := sentTo("/graphql")
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				loop.Run(ctx)
			}()
			testwait.Eventually(t, "the merge-state loop to read the record's pull request", func() bool { return sentTo("/graphql") > asked })
			settle(t)
			cancel()
			testwait.Receive(t, "the merge-state loop to stop", ended)
		}},
		{"merge_window_pass", "the merge window reconcile's complete pass (delivery.WindowReconcile.Sweep)", "merge_window", func(t *testing.T) {
			_, _ = window.Sweep(t.Context(), true)
		}},
		{"merge_window_refresh", "the merge window reconcile's refresh (delivery.WindowReconcile.Refresh)", "merge_window", func(t *testing.T) {
			const url = "https://github.com/acme/window/pull/5"
			at := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: "acme/window", Number: 5, HeadSHA: fmt.Sprintf("%040d", 5), HeadRef: "work", BaseRef: "main",
				State: "open", URL: url, CheckedAt: &at, AttributionComplete: true, AttributionSource: "none",
			}); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				delivery.NewAttributor().WithMergeWindow([]string{"acme/window"}).QueueLinkedReads(b, []string{url})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			_ = window.Refresh(t.Context())
		}},
		{"merge_window_evaluator", "the merge window evaluator's pass (mergewindow.Evaluator.Pass)", "merge_window", func(t *testing.T) {
			if _, err := database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, github_readiness_complete_at)
				values ('acme/evaluated', 'main', $1, '{}', now(), now())`, strings.Repeat("c", 40)); err != nil {
				t.Fatalf("record readiness coverage for the evaluator: %v", err)
			}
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
				"pull_repository_id": "4242", "pull_request_id": "77",
				"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", 77),
			})
			testwait.Eventually(t, "the GitHub intake to handle and acknowledge the merged pull request", func() bool {
				events := consumer(consumernames.DispatchDeliveryDurable)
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
				events := consumer(consumernames.DispatchDeliveryDurable)
				return ciResults.saw(callerFile) && events != nil && events.AckFloor.Consumer >= 2 && events.NumAckPending == 0
			})
			stopIntakeCtx()
			stopIntakes()
		}},
		{"architecture_import", "the architecture import's leased pass", "architecture_import", func(t *testing.T) {
			importer := appCtx.Architecture()
			architectureLeases := leases(t, "architecture import")
			leasedPass(t, "the architecture import", func(ctx context.Context, record githubreads.Recorder) {
				importer.GitHubReads = record
				architecture.RunFromStart(ctx, importer, architectureLeases, 0)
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
			const fork, parent = "acme/parent-pull-requests-fork", "acme-upstream/widgets"
			readAt := time.Now().Add(-2 * time.Hour)
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: parent, Number: 7, HeadSHA: fmt.Sprintf("%040d", 7), HeadRef: "legion/work", BaseRef: "main", State: "open",
				AttributionSource: "none", AttributionComplete: true, Title: "the parent's work",
				URL: "https://github.com/" + parent + "/pull/7", ReadVia: fork, EventAt: &readAt, CheckedAt: &readAt,
			}); err != nil {
				t.Fatalf("store the head row of %s#7: %v", parent, err)
			}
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
		{"ci_results_repair", "the CI-results repair of the delivery reconcile's leased pass with no delivery settings row (delivery.Reconcile.WithCIResults): its check of the App's installations and its read of the CI-results run an event missed (delivery.CIResults.Read)", delivery.CIResultsRepairCaller, func(t *testing.T) {
			repairDatabase := storetest.Open(t)
			if _, err := repairDatabase.Pool.Exec(t.Context(), `
				insert into projects (key, name, default_assignee, default_repo) values ('CIR', 'CIR', 'alice', $1)`, ciResultsRepo); err != nil {
				t.Fatalf("seed the project whose default repository the repair reads: %v", err)
			}
			repairCallers, err := repairDatabase.Pool.Leases()
			if err != nil {
				t.Fatalf("open the lease pool of the row's database: %v", err)
			}
			repairLeases, err := repairCallers.For("delivery reconcile")
			if err != nil {
				t.Fatalf("reserve the lease pool for the delivery reconcile: %v", err)
			}
			leasedPass(t, "the delivery reconcile with the CI-results repair", func(ctx context.Context, record githubreads.Recorder) {
				delivery.NewReconcile(repairDatabase.Pool, appCtx.GitHub(), broker, attributor).
					WithCIResults(delivery.NewCIResultsRepair(repairDatabase.Pool, appCtx.GitHub())).
					RecordGitHubReads(record).FirstPassAtStart().Run(ctx, repairLeases)
			})
			download := fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", ciResultsRepo, ciResultsArtifact)
			if !ciResults.saw(download) {
				t.Fatalf("the repair's read of CI-results run %d asked for no download of its report (%s)", ciResultsScheduledRun, download)
			}
		}},
		{"ci_repair", "the CI repair step's pass (cievents.RepairStep.Run), built as startup_delivery.go builds it (ciRepairStep)", cievents.RepairCaller, func(t *testing.T) {
			repair.drive(t, natsClient, database, app, server.URL, counter)
		}},
		{"webhook_redelivery", "the webhook redelivery sweep", "webhook_redelivery", func(t *testing.T) {
			sweeper, err := webhookSweeper(natsClient, database, app, server.URL, boot.NATSReplicas, "", 0, counter, nil)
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
			client, err := cancelBoot.mergeGroupCancelClient(ratelimit.New(database.Pool), counter, nil)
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
			_, _ = bot.Writes.PostCheck(t.Context(), "acme/bot-post-check", githubapp.CheckRunPost{}, nil)
		}},
		{"merge_bot_squash_merge", "the landing's squash merge of a pull request at its tested head (Bot.Writes.SquashMerge)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.Writes.SquashMerge(t.Context(), "acme/bot-squash-merge", 34, fmt.Sprintf("%040d", 34), "", false)
		}},
		{"merge_bot_merge_stack", "the landing's merge of a GitHub stack through its top layer (Bot.Writes.MergeStack)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.Writes.MergeStack(t.Context(), "acme/bot-merge-stack", 38, fmt.Sprintf("%040d", 38), "", false)
		}},
		{"merge_bot_stack_merge", "the landing's read of a stack merge request (Bot.Writes.StackMerge)", mergebot.GitHubCaller, func(t *testing.T) {
			_, _ = bot.Writes.StackMerge(t.Context(), "acme/bot-stack-merge", 39, "0b3d5f7e-0000-4000-8000-000000000039")
		}},
		{"merge_bot_tell_read_comments", "the departure tell's read of a pull request's comments, for a member with no issue (Bot.Teller.Tell)", mergebot.GitHubCaller, func(t *testing.T) {
			left := seedTell(t, tellReadRepo, 41)
			path := "/repos/" + tellReadRepo + "/issues/41/comments"
			read := sentTo(path)
			if told, err := bot.Teller.Tell(t.Context(), left); told || err != nil {
				t.Fatalf("the tell over a list of comments GitHub answered 404 = %t, %v; want that refusal recorded, with no comment and no error", told, err)
			}
			var refused int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_tells where repo=$1 and number=41 and comment_id is null and told_at is not null`, tellReadRepo).Scan(&refused); err != nil || refused != 1 {
				t.Fatalf("merge_bot_tells holds %d rows of %s#41 with no comment (%v); want the refused departure recorded as told", refused, tellReadRepo, err)
			}
			if sentTo(path) == read {
				t.Fatalf("the tell sent GitHub no read of %s#41's comments", tellReadRepo)
			}
		}},
		{"merge_bot_tell_post_comment", "the departure tell's write of its comment on a pull request with no issue (Bot.Teller.Tell)", mergebot.GitHubCaller, func(t *testing.T) {
			left := seedTell(t, tellPostRepo, 42)
			if told, err := bot.Teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("the tell of %s#42 = %t, %v; want its comment written", tellPostRepo, told, err)
			}
			if posts := tell.posted(); posts != 1 {
				t.Fatalf("the tell wrote %d comments on %s#42; want one", posts, tellPostRepo)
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
	for _, row := range []struct {
		name  string
		drive func(t *testing.T)
	}{
		{"merge_bot_issue_results", func(t *testing.T) {
			stepBot(t, "acme/bot-issue-results", false)
		}},
		{"merge_bot_staging_readiness", func(t *testing.T) {
			id := uuid.MustParse(stagingID)
			stagings := mergebotstore.New(database.Pool)
			if ok, err := stagings.StartStaging(t.Context(), mergebot.Staging{Repo: stagingRepo, ID: id, Group: id, BaseSHA: strings.Repeat("c", 40),
				Members: []mergebot.Member{{Number: 4, Head: botHead}}}, nil); err != nil || !ok {
				t.Fatalf("seed the staging: %t, %v", ok, err)
			}
			if ok, err := stagings.RecordStagingBuild(t.Context(), stagingRepo, id, stagingSHA, strings.Repeat("b", 40), []string{stagingSHA}); err != nil || !ok {
				t.Fatalf("seed the staging's build: %t, %v", ok, err)
			}
			if _, err := database.Pool.Exec(t.Context(), `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at,run,completed_at)
				values ($1,$2,1,$3,'first',now(),$4,now())`, stagingRepo, stagingID, stagingRef, stagingRun); err != nil {
				t.Fatalf("seed the staging's completed push: %v", err)
			}
			stepBot(t, stagingRepo, true)
			var ended bool
			if err := database.Pool.QueryRow(t.Context(), `select ended_at is not null from merge_bot_stagings where repo=$1 and id=$2`,
				stagingRepo, stagingID).Scan(&ended); err != nil || !ended {
				t.Fatalf("the step did not end the staging at its run's conclusion: ended %t, %v", ended, err)
			}
		}},
		{"merge_bot_results", func(t *testing.T) {
			reader := apiMoveDelivery.NewGateReader(appCtx.APIDeps(), nil)
			ctx := githubrate.WithCaller(t.Context(), mergebot.GitHubCaller)
			answer, err := reader.ResultsAt(ctx, botIssue.Key, botHead, "acme/results", "", 4)
			if err != nil || !answer.Read || len(answer.Failing) != 1 || answer.Failing[0] != "c2" {
				t.Fatalf("gate results = %+v, %v; want the missing c2 at the stored head", answer, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			settle(t)
			kinds.take()
			before := requests.Load()
			row.drive(t)
			settle(t)
			if calls, counted := requests.Load()-before, kinds.take(); calls != 0 || len(counted) != 0 {
				t.Errorf("%s made %d GitHub requests, counted as %v; want none", row.name, calls, counted)
			}
		})
	}
}

type gitHubCallKinds struct {
	mu       sync.Mutex
	row      map[string]int
	seen     map[string]bool
	recorded int
}

func (k *gitHubCallKinds) record(call githubrate.Call) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.row[call.Caller]++
	k.seen[call.Caller] = true
	k.recorded++
}

func (k *gitHubCallKinds) take() map[string]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	row := k.row
	k.row = map[string]int{}
	return row
}

func (k *gitHubCallKinds) rowTotal() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	total := 0
	for _, count := range k.row {
		total += count
	}
	return total
}

func (k *gitHubCallKinds) total() int64 {
	k.mu.Lock()
	defer k.mu.Unlock()
	return int64(k.recorded)
}

type censusStagingReads struct{ mergebot.StagingReads }

func (censusStagingReads) EventRuns(_ context.Context, repo, sha, event string) ([]mergebot.StagingRun, error) {
	if repo != stagingRepo || sha != stagingSHA || event != mergebot.StagingRunEvent {
		return nil, fmt.Errorf("unexpected staging run read: %s %s %s", repo, sha, event)
	}
	return []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: stagingRun, Completed: true, Conclusion: "failure"}, Branch: stagingRef}}, nil
}

func (censusStagingReads) RunJobs(_ context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	if repo != stagingRepo || run != stagingRun {
		return nil, fmt.Errorf("unexpected staging jobs read: %s %d", repo, run)
	}
	return []mergebot.RunJob{
		{Name: "test-arm64 (1)", HeadSHA: stagingSHA, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1, FailedInGroupsStep: true},
		{Name: mergebot.CIOKCheck, HeadSHA: stagingSHA, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: mergebot.PrivateNamesCheck, HeadSHA: stagingSHA, Status: "completed", Conclusion: "success"},
	}, nil
}

const (
	ciResultsRepo         = "acme/ciresults"
	ciResultsHead         = "7100710071007100710071007100710071007100"
	ciResultsPushRun      = 7101
	ciResultsScheduledRun = 7102
	ciResultsJob          = 601
	ciResultsArtifact     = 7102001
)

const (
	stagingRepo = "acme/bot-staging"
	stagingID   = "019404f0-0000-7000-8000-000000000098"
	stagingRef  = "automation/merge-bot/" + stagingID + "/1"
	stagingSHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	stagingRun  = 99
)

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
	g.mux.HandleFunc("GET "+repo+"/actions/workflows/{file}", func(w http.ResponseWriter, r *http.Request) {
		encode(w, map[string]any{"path": r.PathValue("file"), "state": "active"})
	})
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
	return g
}

func (g *ciResultsGitHub) serve(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_") ||
		!strings.HasPrefix(r.URL.Path, "/repos/"+ciResultsRepo+"/") {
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

func (g *ciResultsGitHub) saw(path string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[path]
}

const (
	tellReadRepo     = "acme/bot-tell-read"
	tellPostRepo     = "acme/bot-tell-post"
	tellInstallation = 7
)

type tellGitHub struct {
	mux   *http.ServeMux
	mu    sync.Mutex
	posts int
}

func newTellGitHub() *tellGitHub {
	g := &tellGitHub{mux: http.NewServeMux()}
	encode := func(w http.ResponseWriter, status int, value any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}
	installation := map[string]any{"id": tellInstallation, "app_slug": "example-app", "account": map[string]any{"login": "acme"},
		"permissions": map[string]string{"metadata": "read", "pull_requests": "write"}}
	installationPath := "/app/installations/" + strconv.Itoa(tellInstallation)
	g.mux.HandleFunc("GET /repos/"+tellPostRepo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		encode(w, http.StatusOK, installation)
	})
	g.mux.HandleFunc("GET "+installationPath, func(w http.ResponseWriter, _ *http.Request) {
		encode(w, http.StatusOK, installation)
	})
	g.mux.HandleFunc("POST "+installationPath+"/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			RepositoryIDs []int64 `json:"repository_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		if len(asked.RepositoryIDs) == 0 {
			encode(w, http.StatusCreated, map[string]any{"token": "ghs_tell_reader", "expires_at": expires})
			return
		}
		encode(w, http.StatusCreated, map[string]any{"token": "ghs_tell_writer", "expires_at": expires, "repository_selection": "selected",
			"permissions":  map[string]string{"pull_requests": "write", "metadata": "read"},
			"repositories": []any{map[string]any{"id": 4242, "full_name": tellPostRepo}}})
	})
	g.mux.HandleFunc("GET /repos/"+tellPostRepo, func(w http.ResponseWriter, _ *http.Request) {
		encode(w, http.StatusOK, map[string]any{"id": 4242, "full_name": tellPostRepo})
	})
	g.mux.HandleFunc("GET /repos/"+tellPostRepo+"/issues/{number}/comments", func(w http.ResponseWriter, _ *http.Request) {
		encode(w, http.StatusOK, []any{})
	})
	g.mux.HandleFunc("POST /repos/"+tellPostRepo+"/issues/{number}/comments", func(w http.ResponseWriter, r *http.Request) {
		var comment struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&comment)
		g.mu.Lock()
		g.posts++
		g.mu.Unlock()
		encode(w, http.StatusCreated, map[string]any{"id": 9042, "body": comment.Body, "created_at": time.Now().UTC().Format(time.RFC3339),
			"user": map[string]any{"login": "example-app[bot]"}, "performed_via_github_app": map[string]any{"id": 4242}})
	})
	return g
}

func (g *tellGitHub) serve(w http.ResponseWriter, r *http.Request) bool {
	if _, pattern := g.mux.Handler(r); pattern == "" {
		return false
	}
	g.mux.ServeHTTP(w, r)
	return true
}

func (g *tellGitHub) posted() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.posts
}
