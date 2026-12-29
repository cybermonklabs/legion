package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAGitHubDequeueThroughDispatchWakesTheCurrentMergerOnce(t *testing.T) {
	testNativeDequeue(t, "replay", nil)
}

func TestAGitHubDequeueKeepsItsSessionAfterALostAcknowledgement(t *testing.T) {
	testNativeDequeue(t, "lost acknowledgement", nil)
}

func TestAGitHubDequeueSkipsAStaleHead(t *testing.T) {
	testNativeDequeue(t, "stale head", nil)
}

func TestAGitHubDequeueSkipsAHeadChangedDuringAuthorization(t *testing.T) {
	testNativeDequeue(t, "head changes during authorization", nil)
}

func TestAGitHubDequeueSurvivesAReleaseThatClosesDuringAuthorization(t *testing.T) {
	testNativeDequeue(t, "release closes during authorization", nil)
}

func TestAGitHubDequeueSettlesAfterTheListenerRefusesAStoppedRecipient(t *testing.T) {
	testNativeDequeue(t, "listener refuses a stopped recipient", nil)
}

func TestAGitHubDequeueFinishesAfterADeclinedReopenAcrossTwoBoots(t *testing.T) {
	testNativeDequeue(t, "reopen declined across two boots", nil)
}

func TestAGitHubDequeueThroughDispatchHeldAcrossAProjectReleaseAndTheBootWakesTheCurrentMergerOnce(t *testing.T) {
	testNativeDequeue(t, "restart during release", nil)
}

func TestAGitHubDequeueDoesNotRetryToAReplacementMerger(t *testing.T) {
	testNativeDequeue(t, "replacement after first send", nil)
}

type dequeueListenerReply struct {
	status int
	body   string
	reason string
	retry  bool
}

func TestANativeMergersRemovalTheListenerRefusesAsAMessageEndsWithItsRefusalLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reply dequeueListenerReply
	}{
		{"400 required field", dequeueListenerReply{
			status: 400, body: `{"error":"message is required","expected":["message"]}`, reason: "message is required",
		}},
		{"413 message too large", dequeueListenerReply{
			status: 413, body: `{"error":"too large to publish whole: an envelope of 1573391 bytes against the server's max payload of 1048576 bytes"}`,
			reason: "too large to publish whole: an envelope of 1573391 bytes against the server's max payload of 1048576 bytes",
		}},
		{"404 missing session", dequeueListenerReply{
			status: 404, body: `{"error":"no such session"}`, reason: "no such session", retry: true,
		}},
		{"503 bus unavailable", dequeueListenerReply{
			status: 503, body: `{"error":"envoy: the message bus did not answer: context deadline exceeded"}`,
			reason: "envoy: the message bus did not answer: context deadline exceeded", retry: true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testNativeDequeue(t, "listener answers the dequeue send", &tc.reply)
		})
	}
}

func testNativeDequeue(t *testing.T, scenario string, reply *dequeueListenerReply) {
	t.Parallel()
	ctx := t.Context()
	const repo, pull, head = "acme/widgets", 4711, "000000000000000000000000000000c0ffee1267"
	const repositoryID, pullID int64 = 79184, 9406711
	natsURL := testnats.URL(t)
	githubOrigin, err := url.Parse(blockersGitHub(t))
	if err != nil {
		t.Fatal(err)
	}
	githubProxy := httputil.NewSingleHostReverseProxy(githubOrigin)
	githubReads := map[string]string{"metadata": "read", "pull_requests": "read"}
	var githubPull atomic.Pointer[map[string]any]
	var pullReads atomic.Int32
	githubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/" + repo + "/installation", "GET /app/installations/1":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "account": map[string]string{"login": "acme"}, "permissions": githubReads,
			}); err != nil {
				t.Errorf("answer the GitHub App installation: %v", err)
			}
			return
		case "POST /app/installations/1/access_tokens":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, "ghs_native_dequeue_fixture", githubReads)
			return
		}
		if answer := githubPull.Load(); answer != nil && r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/4711" {
			pullReads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(*answer); err != nil {
				t.Errorf("answer the current pull request: %v", err)
			}
			return
		}
		githubProxy.ServeHTTP(w, r)
	}))
	t.Cleanup(githubServer.Close)
	github := githubServer.URL
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.Gates.Design = config.DesignGateOff.Steps()

	wakes := make(chan listenerwire.SendRequest, 8)
	var hold atomic.Bool
	hold.Store(scenario == "stale head" || scenario == "restart during release" || scenario == "reopen declined across two boots")
	var acceptedMu sync.Mutex
	accepted := make(map[string]listenerwire.SendRequest)
	firstSend := make(chan listenerwire.SendRequest, 1)
	var stoppedSends atomic.Int64
	stoppedRequest := make(chan listenerwire.SendRequest, 1)
	var replySends atomic.Int64
	answerFirstSend := make(chan struct{})
	answerSend := sync.OnceFunc(func() { close(answerFirstSend) })
	defer answerSend()
	dropFirstResponse := make(chan struct{})
	dropResponse := sync.OnceFunc(func() { close(dropFirstResponse) })
	defer dropResponse()
	var dropped atomic.Bool
	loseAck := scenario == "lost acknowledgement" || scenario == "replacement after first send"
	listener := newNoticeListener()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			listener.ServeHTTP(w, r)
			return
		}
		var sent listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !strings.Contains(sent.Message, "left the merge queue") {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if scenario == "listener refuses a stopped recipient" {
			if stoppedSends.Add(1) == 1 {
				stoppedRequest <- sent
			}
			http.Error(w, `{"error":"the session is stopped"}`, http.StatusConflict)
			return
		}
		if reply != nil {
			if replySends.Add(1) != 1 {
				<-r.Context().Done()
				return
			}
			firstSend <- sent
			select {
			case <-answerFirstSend:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(reply.status)
				_, _ = io.WriteString(w, reply.body)
			case <-r.Context().Done():
			}
			return
		}
		acceptedMu.Lock()
		_, replay := accepted[sent.IdempotencyKey]
		if !replay {
			accepted[sent.IdempotencyKey] = sent
		}
		acceptedMu.Unlock()
		if loseAck && dropped.CompareAndSwap(false, true) {
			firstSend <- sent
			select {
			case <-dropFirstResponse:
			case <-r.Context().Done():
				return
			}
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("lose the listener's acknowledgement: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		select {
		case wakes <- sent:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL

	scratchProject(t, board.base, cfg.Project, repo)
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": cfg.Project, "title": "A merger whose pull request leaves the merge queue", "labels": []string{"legion"}}, &issue)
	key := issue.Key
	branch := claim.IssueBranch(key)
	pullURL := "https://github.com/acme/widgets/pull/4711"
	repository := map[string]any{"id": repositoryID, "full_name": repo}
	githubPull.Store(new(map[string]any{
		"id": pullID, "number": pull, "state": "open", "merged": false,
		"title": key + " the work", "html_url": pullURL, "user": map[string]any{"login": "author"},
		"head": map[string]any{"sha": head, "ref": branch, "repo": repository},
		"base": map[string]any{"ref": "main", "repo": repository},
		"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
	}))
	provider, err := pgxpool.New(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provider.Close)
	if _, err := provider.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		values ($1, $2, $3) on conflict (project, repo) do update set repository_id = excluded.repository_id`,
		cfg.Project, repo, repositoryID); err != nil {
		t.Fatalf("record the test project's GitHub repository ID: %v", err)
	}
	if _, err := provider.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete,
		 title, url, event_at, checked_at, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
		 pull_repository_id, pull_request_id)
		values ($1, $2, $3, $4, 'main', 'open', $5, 'title_body', true,
		 $5 || ' the work', $6, now(), now(), $1, $3, now(), $7, $8)`,
		repo, pull, head, branch, key, pullURL, repositoryID, pullID); err != nil {
		t.Fatal(err)
	}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "", quietLogger())
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutTaskPlan(ctx, key, workflow.PlanID(key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner",
		Tasks: []dispatch.WorkflowTask{{ID: "merge", Role: "merger", Agent: "merger", Needs: []string{}, Merges: new(true), Repository: repo, PullRequest: pull}},
	}); err != nil {
		t.Fatalf("select the native merger task for %s: %v", key, err)
	}
	var boundTask, boundHead string
	var boundRepositoryID, boundPullID int64
	if err := provider.QueryRow(ctx, `select b.task_key, h.head_sha, h.pull_repository_id, h.pull_request_id
		from workflow_task_pull_requests b join pull_request_heads h on h.repo = b.repo and h.number = b.number
		where b.repo = $1 and b.number = $2 and b.issue_key = $3`, repo, pull, key).
		Scan(&boundTask, &boundHead, &boundRepositoryID, &boundPullID); err != nil {
		t.Fatalf("read Dispatch's binding for %s#%d on %s: %v", repo, pull, key, err)
	}
	if boundTask == "" || boundHead != head || boundRepositoryID != repositoryID || boundPullID != pullID {
		t.Fatalf("Dispatch bound task %q at head %s with GitHub IDs %d/%d, want a task at %s with IDs %d/%d",
			boundTask, boundHead, boundRepositoryID, boundPullID, head, repositoryID, pullID)
	}
	t.Logf("Dispatch bound %s#%d at head %s with GitHub IDs %d/%d to issue %s task %s",
		repo, pull, boundHead, boundRepositoryID, boundPullID, key, boundTask)
	headRace := scenario == "head changes during authorization"
	staleBeforeRead := scenario == "stale head"
	declinedReopen := scenario == "reopen declined across two boots"
	var closeReply atomic.Int32
	releaseRace := scenario == "release closes during authorization"
	racedRead := make(chan string, 1)
	racedStatus := make(chan int, 1)
	continueRead := make(chan struct{})
	forwardRead := sync.OnceFunc(func() { close(continueRead) })
	defer forwardRead()
	var captureRead atomic.Bool
	var staleAuthorizations atomic.Int64
	bootOutcome := make(chan error, 1)
	var bootBeforeOpen atomic.Pointer[func(context.Context) error]
	if headRace || releaseRace || staleBeforeRead || declinedReopen || scenario == "restart during release" {
		origin, err := url.Parse(board.base)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(origin)
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if code := closeReply.Load(); code != 0 && r.Method == http.MethodPost &&
				strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+key+"/tasks/") && strings.HasSuffix(r.URL.Path, "/release/close") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(int(code))
				if code == http.StatusConflict {
					_, _ = io.WriteString(w, `{"code":"RUN_REPORT_CONFLICT","error":"the run or launch is not current"}`)
				} else {
					_, _ = io.WriteString(w, `{"error":"the task service is unavailable"}`)
				}
				return
			}
			if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+key+"/tasks/") &&
				strings.HasSuffix(r.URL.Path, "/release/open") {
				if check := bootBeforeOpen.Swap(nil); check != nil {
					bootOutcome <- (*check)(r.Context())
				}
			}
			isLaunchRead := r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+key+"/runs/") &&
				strings.Contains(r.URL.Path, "/launches/") && r.Header.Get("X-Dispatch-Task-Session") != ""
			if staleBeforeRead && isLaunchRead && r.URL.Query().Has("pull_head") {
				staleAuthorizations.Add(1)
			}
			if !isLaunchRead || !captureRead.CompareAndSwap(true, false) {
				proxy.ServeHTTP(w, r)
				return
			}
			racedRead <- r.URL.Path
			select {
			case <-continueRead:
			case <-r.Context().Done():
				return
			}
			replied := httptest.NewRecorder()
			proxy.ServeHTTP(replied, r)
			racedStatus <- replied.Code
			for name, values := range replied.Header() {
				w.Header()[name] = values
			}
			w.WriteHeader(replied.Code)
			_, _ = w.Write(replied.Body.Bytes())
		}))
		t.Cleanup(front.Close)
		board.acceptProofsAt(front.URL)
		cfg.DispatchURL = front.URL
	}
	rt, mounted := fake.NewRuntime(), &built{}
	rt.InPod = true
	o := fakeRuntime(rt, mounted)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.outboxSweep = 100 * time.Millisecond
	o.holdOutbox = func(row record.OutboxRow) bool {
		return row.Issue == key && row.Kind == record.OutboxKindTaskPullDequeued && hold.Load()
	}
	d := startDaemon(t, cfg, o)
	pool := openGuardedPool(t, cfg.PostgresDSN)
	recordOutboxWrites(t, pool)
	setDispatchStatus(t, board.base, key, "todo")

	startMerger := func(previous string) (store.SavedTaskLaunch, string) {
		t.Helper()
		var saved store.SavedTaskLaunch
		testwait.Eventually(t, "the native merger task's saved launch and spawned process", func() bool {
			snapshot, err := client.WorkflowSnapshot(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			for _, slot := range snapshot.Tasks {
				if slot.ID != "merge" || slot.Key != boundTask || slot.Attempt == "" || slot.Attempt == previous {
					continue
				}
				launch, found, err := mounted.store.LatestTaskLaunch(ctx, key, slot.Key, slot.Attempt)
				if err != nil {
					t.Fatal(err)
				}
				if found && launch.ProcessGeneration != 0 && slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == launch.Claim }) {
					saved = launch
					return true
				}
			}
			return false
		})
		spec := lastLaunch(t, rt, saved.Claim)
		sh := dialShim(t, mounted.address, spec.BootToken)
		session, secret := registerLaunch(t, d, spec)
		status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: saved.Claim, SessionID: session, Secret: secret, Generation: spec.Generation,
		}, false)
		if status != http.StatusNoContent {
			t.Fatalf("ready %s = %d %s", saved.Claim, status, body)
		}
		prompt := sh.prompt()
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		testwait.Eventually(t, "the current merger's working session bound to the exact pull and head", func() bool {
			worker, found, err := mounted.store.ReadClaim(ctx, saved.Claim)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := client.WorkflowSnapshot(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			attempt, held := taskAttemptOf(snapshot, saved.Attempt)
			if !found || worker.State != supervise.StateWorking || !held || !attempt.Current ||
				attempt.Definition.Role != "merger" || len(attempt.Launches) == 0 {
				return false
			}
			launch := attempt.Launches[len(attempt.Launches)-1]
			return launch.Number == saved.Launch && launch.Session == session && !launch.Retired && launch.EndedAt == nil &&
				launch.Placement != nil && launch.Placement.Repository == repo && launch.Placement.PullRequest == pull && launch.Placement.Revision == head
		})
		t.Logf("Dispatch holds task %s attempt %s launch %d session %s at %s#%d %s", saved.Task, saved.Attempt, saved.Launch, session, repo, pull, head)
		return saved, session
	}
	saved, session := startMerger("")

	js, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	const githubSubject = "notifications.github.acme.widgets.pr.4711"
	testwait.Eventually(t, "Dispatch's GitHub delivery push consumer to bind", func() bool {
		consumer, err := stream.PushConsumer(ctx, consumernames.DispatchDeliveryDurable)
		return err == nil && consumer.CachedInfo().PushBound
	})
	if _, err := stream.Consumer(ctx, consumernames.DispatchDeliveryDurable); !errors.Is(err, jetstream.ErrNotPullConsumer) {
		t.Fatalf("Dispatch's bound GitHub intake consumer is observable only as push: pull lookup returned %v", err)
	}
	t.Log("Dispatch bound the GitHub delivery push consumer; the pull lookup returned ErrNotPullConsumer")
	dequeue := func(delivery, reason string, at time.Time) []byte {
		t.Helper()
		payload, err := json.Marshal(map[string]string{
			"kind": "pr", "action": "dequeued", "repo": repo, "number": "4711", "title": key + " the work",
			"author": "author", "url": pullURL, "head_sha": head, "sender": "github-merge-queue[bot]",
			"head_ref": branch, "head_repo": repo, "base_ref": "main", "state": "open",
			"draft": "false", "stack_read": "true", "merged": "false", "updated_at": at.Format(time.RFC3339), "reason": reason,
			"pull_repository_id": fmt.Sprint(repositoryID), "pull_request_id": fmt.Sprint(pullID),
		})
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := json.Marshal(map[string]any{
			"event_id": delivery, "source": "github", "source_event_id": delivery, "topic": githubSubject,
			"dedupe_key": "github." + delivery, "issued_at": at.UnixMilli(), "payload_summary": githubSubject,
			"payload": string(payload), "trace_id": delivery,
		})
		if err != nil {
			t.Fatal(err)
		}
		return envelope
	}
	publish := func(subject string, data []byte) uint64 {
		t.Helper()
		ack, err := js.Publish(ctx, subject, data)
		if err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
		if ack.Duplicate || ack.Sequence == 0 {
			t.Fatalf("publish %s returned %+v, want a new stream delivery", subject, ack)
		}
		return ack.Sequence
	}
	deliverGitHub := func(delivery string, data []byte) {
		t.Helper()
		seq := publish(githubSubject, data)
		testwait.Eventually(t, fmt.Sprintf("Dispatch to acknowledge GitHub delivery %s at stream sequence %d", delivery, seq), func() bool {
			consumer, err := stream.PushConsumer(ctx, consumernames.DispatchDeliveryDurable)
			return err == nil && consumer.CachedInfo().AckFloor.Stream >= seq
		})
		var applied int
		if err := provider.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = $1 and effect = 'pull_request_head'`, delivery).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		if applied != 1 {
			t.Fatalf("GitHub delivery %s has %d Dispatch head-write receipts, want one", delivery, applied)
		}
	}
	countDequeues := func(want int, label string) {
		t.Helper()
		var count int
		if err := provider.QueryRow(ctx, `select count(*) from events where type = 'pull_request.dequeued'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Fatalf("%s: Dispatch appended %d pull_request.dequeued events, want %d", label, count, want)
		}
	}
	readsBefore := pullReads.Load()
	at := time.Now().UTC().Add(time.Second)
	mergeDelivery := key + "-dequeue-merge"
	deliverGitHub(mergeDelivery, dequeue(mergeDelivery, "MERGE", at))
	countDequeues(0, "GitHub removal with reason MERGE")
	if got := pullReads.Load() - readsBefore; got != 0 {
		t.Fatalf("reported MERGE read GitHub for the pull %d times, want zero", got)
	}
	select {
	case sent := <-wakes:
		t.Fatalf("GitHub removal with reason MERGE sent %+v", sent)
	default:
	}
	t.Log("Dispatch committed the MERGE control without recording a dequeue event")
	captureRead.Store(headRace || releaseRace)

	delivery := key + "-dequeue-ci"
	removal := dequeue(delivery, "CI_FAILURE", at.Add(time.Second))
	deliverGitHub(delivery, removal)
	countDequeues(1, "GitHub CI_FAILURE removal with a committed head-write receipt")
	if got := pullReads.Load() - readsBefore; got != 1 {
		t.Fatalf("ambiguous dequeue read GitHub for the pull %d times, want one", got)
	}
	var event int64
	var gotRepo, gotHead, gotReason string
	var gotPull int
	if err := provider.QueryRow(ctx, `select id, payload->>'repository', (payload->>'number')::int, payload->>'head', payload->>'reason'
		from events where issue_key = $1 and type = 'pull_request.dequeued'`, key).Scan(&event, &gotRepo, &gotPull, &gotHead, &gotReason); err != nil {
		t.Fatal(err)
	}
	if gotRepo != repo || gotPull != pull || gotHead != head || gotReason != "CI_FAILURE" {
		t.Fatalf("issue %s dequeue event %d = %s#%d %s %s, want %s#%d %s CI_FAILURE", key, event, gotRepo, gotPull, gotHead, gotReason, repo, pull, head)
	}
	issueSubject := "notifications.dispatch.issue." + key + ".pull_request.dequeued"
	var published *jetstream.RawStreamMsg
	testwait.Eventually(t, "Dispatch's outbox to publish the issue's dequeue event", func() bool {
		msg, err := stream.GetLastMsgForSubject(ctx, issueSubject)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		published = msg
		return true
	})
	dispatchHandled(t, js, cfg.Project, published.Sequence)

	outboxRows := func() (written, outstanding int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*), count(o.id) from outbox_written w left join outbox o on o.id = w.id
			where w.issue = $1 and w.payload->>'event' = $2`, key, fmt.Sprint(event)).Scan(&written, &outstanding); err != nil {
			t.Fatal(err)
		}
		return written, outstanding
	}
	waitForRow := func(want int, when string) {
		t.Helper()
		testwait.Eventually(t, when, func() bool {
			written, outstanding := outboxRows()
			if written > 1 {
				t.Fatalf("Dispatch event %d wrote %d daemon outbox entries, want one", event, written)
			}
			return written == 1 && outstanding == want
		})
	}
	requireAccepted := func(want int) {
		t.Helper()
		acceptedMu.Lock()
		defer acceptedMu.Unlock()
		if len(accepted) != want {
			t.Fatalf("listener accepted %d wakes, want %d: %+v", len(accepted), want, accepted)
		}
	}
	if scenario == "listener refuses a stopped recipient" {
		sent := testwait.Receive(t, "the exact send the listener refuses because the session stopped", stoppedRequest)
		if sent.TargetSession != session || sent.IdempotencyKey == "" ||
			sent.Handoff == nil || *sent.Handoff || !sent.ConnectedOnly {
			t.Errorf("the dequeue send to a stopped recipient = %+v, want the exact session %q, a key, connected-only and handoff disabled", sent, session)
		}
		waitForRow(0, "the refused dequeue to finish")
		if stoppedSends.Load() != 1 {
			t.Fatalf("listener refused %d attempts to send the same wake, want one", stoppedSends.Load())
		}
		requireAccepted(0)
		return
	}
	if reply != nil {
		sent := testwait.Receive(t, "the first dequeue send before the listener answers", firstSend)
		var rowID int64
		var created time.Time
		var attempts int
		var firstJSON string
		if err := pool.QueryRow(ctx, `select id, created_at, attempts, first_publish::text from outbox
			where issue=$1 and kind='task_pull_dequeued' and payload->>'event'=$2`, key, fmt.Sprint(event)).
			Scan(&rowID, &created, &attempts, &firstJSON); err != nil {
			t.Fatalf("read the queued dequeue with its saved first delivery: %v", err)
		}
		wantKey := fmt.Sprintf("legion-outbox:%d:%d", rowID, created.UnixMicro())
		if sent.TargetSession != session || sent.Role != "" || sent.IdempotencyKey != wantKey ||
			sent.Handoff == nil || *sent.Handoff || !sent.ConnectedOnly {
			t.Fatalf("dequeue send = %+v, want a connected direct send to %s with key %s and handoff disabled", sent, session, wantKey)
		}
		var first record.FirstPublish
		if err := json.Unmarshal([]byte(firstJSON), &first); err != nil {
			t.Fatalf("decode the saved first delivery: %v", err)
		}
		var binding struct {
			Launch      claim.TaskLaunch `json:"launch"`
			Binding     string           `json:"binding"`
			TeamRun     string           `json:"team_run"`
			Session     string           `json:"session"`
			Generation  uint64           `json:"generation"`
			Incarnation string           `json:"incarnation"`
		}
		if err := json.Unmarshal([]byte(first.Payload), &binding); err != nil {
			t.Fatalf("decode the saved launch binding: %v", err)
		}
		launch, err := mounted.store.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
		if err != nil || launch.Session != session || launch.BindingID == "" || launch.ProcessGeneration == 0 ||
			launch.ProcessLocator == nil || launch.ProcessLocator.Incarnation == "" {
			t.Fatalf("read the exact registered merger launch: %+v, %v", launch, err)
		}
		if first.DedupeKey != wantKey || first.Message != sent.Message || binding.Launch != saved.TaskLaunch ||
			binding.Binding != launch.BindingID || binding.TeamRun != launch.TeamRun || binding.Session != session ||
			binding.Generation != launch.ProcessGeneration || binding.Incarnation != launch.ProcessLocator.Incarnation {
			t.Fatalf("first delivery = %+v with binding %+v, want message and key from %+v for launch %+v", first, binding, sent, launch)
		}

		answerSend()
		var kept bool
		var retried int
		var retainedJSON, lastError string
		testwait.Eventually(t, "the dequeue send to finish or record its retry", func() bool {
			if err := pool.QueryRow(ctx, `select o.id is not null, coalesce(o.attempts, 0),
				coalesce(o.first_publish::text, ''), coalesce(o.last_error, '')
				from outbox_written w left join outbox o on o.id=w.id where w.id=$1`, rowID).
				Scan(&kept, &retried, &retainedJSON, &lastError); err != nil {
				t.Fatal(err)
			}
			return !kept || retried > attempts
		})
		if written, _ := outboxRows(); written != 1 {
			t.Errorf("dequeue event %d wrote %d rows, want one", event, written)
		}
		if !reply.retry {
			d.stop()
		}
		var rowErrors, refusals, failed []map[string]any
		for _, line := range loggedLines(t, d.logs.String(), `"row":`) {
			if line["row"] != float64(rowID) {
				continue
			}
			if line["level"] == "ERROR" {
				rowErrors = append(rowErrors, line)
			}
			message, _ := line["msg"].(string)
			switch {
			case strings.Contains(strings.ToLower(message), "refus"):
				refusals = append(refusals, line)
			case strings.Contains(message, "row failed"):
				failed = append(failed, line)
			}
		}
		if reply.retry {
			if !kept || retried != attempts+1 || retainedJSON != firstJSON || !strings.Contains(lastError, reply.reason) {
				t.Errorf("HTTP %d left row %d kept=%t with %d attempts, first delivery %q and last error %q. Want a retained row with %d attempts, first delivery %q and reason %q",
					reply.status, rowID, kept, retried, retainedJSON, lastError, attempts+1, firstJSON, reply.reason)
			}
			if len(refusals) != 0 {
				t.Errorf("HTTP %d recorded a terminal refusal for retriable row %d: %v", reply.status, rowID, refusals)
			}
			return
		}
		if sends := replySends.Load(); kept || sends != 1 {
			t.Errorf("HTTP %d left row %d kept=%t after %d sends, want the row finished after one send", reply.status, rowID, kept, sends)
		}
		if len(failed) != 0 {
			t.Errorf("HTTP %d logged a generic failure for terminal row %d: %v", reply.status, rowID, failed)
		}
		if len(rowErrors) != 1 || len(refusals) != 1 || refusals[0]["level"] != "ERROR" {
			t.Fatalf("HTTP %d logged errors %v and refusals %v for row %d, want one refusal at error level",
				reply.status, rowErrors, refusals, rowID)
		}
		line := rowErrors[0]
		for field, want := range map[string]any{"kind": "task_pull_dequeued", "issue": key, "attempts": float64(attempts)} {
			if line[field] != want {
				t.Errorf("refusal field %s = %v, want %v", field, line[field], want)
			}
		}
		reason, _ := line["error"].(string)
		if !strings.Contains(reason, session) || !strings.Contains(reason, reply.reason) {
			t.Errorf("refusal error = %q, want session %s and reason %q", reason, session, reply.reason)
		}
		return
	}
	var first listenerwire.SendRequest
	if loseAck {
		first = testwait.Receive(t, "the listener to accept the first wake before losing its response", firstSend)
		if first.TargetSession != session || first.IdempotencyKey == "" {
			t.Fatalf("first send targeted %q with key %q, want %q with a key", first.TargetSession, first.IdempotencyKey, session)
		}
		var pinnedKey, pinnedSession string
		if err := pool.QueryRow(ctx, `select coalesce(first_publish->>'dedupe_key', ''),
			coalesce(((first_publish->>'payload')::jsonb)->>'session', '')
			from outbox where issue=$1 and payload->>'event'=$2`, key, fmt.Sprint(event)).Scan(&pinnedKey, &pinnedSession); err != nil {
			t.Fatal(err)
		}
		if pinnedKey != first.IdempotencyKey || pinnedSession != session {
			t.Fatalf("at the first send the outbox held key %q and session %q, want %q and %q",
				pinnedKey, pinnedSession, first.IdempotencyKey, session)
		}
		if scenario == "replacement after first send" {
			hold.Store(true)
		}
		dropResponse()
	}
	if headRace || releaseRace {
		actual := testwait.Receive(t, "the exact merger eligibility request after the outbox's first snapshot", racedRead)
		want := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d", key, saved.Attempt, saved.Launch)
		if actual != want {
			t.Fatalf("captured launch authorization %q, want %q", actual, want)
		}
		t.Logf("held Dispatch authorization of the original launch at %s", actual)
	}
	if staleBeforeRead || headRace {
		waitForRow(1, "the queued wake to remain pending before the pull request moves")
		const moved = "4444444444444444444444444444444444444444"
		if _, err := provider.Exec(ctx, `update pull_request_heads
			set head_sha = $1, verified_repository_head_sha = $1, verified_repository_event_at = event_at
			where repo=$2 and number=$3`, moved, repo, pull); err != nil {
			t.Fatal(err)
		}
		view, err := client.WorkflowSnapshot(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if p := taskLaunchPull(view, repo, pull, nil); p == nil || p.Head != moved {
			t.Fatalf("Dispatch did not read the new pull head %s: %+v", moved, p)
		}
		if headRace {
			if eligible, err := client.TaskLaunchEligible(ctx, saved.TaskLaunch, session, saved.TaskLaunchProof); err != nil || !eligible {
				t.Fatalf("moving the pull head also changed the original launch's ordinary eligibility: %t, %v", eligible, err)
			}
			forwardRead()
			status := testwait.Receive(t, "Dispatch's response to the raced launch-authorization request", racedStatus)
			t.Logf("after verification of the changed head, Dispatch answered launch authorization with status %d", status)
		}
		hold.Store(false)
		waitForRow(0, "the stale dequeue wake to settle")
		requireAccepted(0)
		if staleBeforeRead && staleAuthorizations.Load() != 0 {
			t.Fatalf("the daemon asked Dispatch to authorize %d sends for a head it already knew was stale", staleAuthorizations.Load())
		}
		return
	}

	if scenario == "restart during release" || scenario == "replacement after first send" || releaseRace || declinedReopen {
		waitForRow(1, "the queued wake to remain pending before the project release")
		oldLaunch, oldSession := saved, session
		var slot dispatch.WorkflowTaskSlot
		view, err := client.WorkflowSnapshot(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range view.Tasks {
			if candidate.Key == oldLaunch.Task && candidate.Attempt == oldLaunch.Attempt && candidate.TeamRun == oldLaunch.TeamRun {
				slot = candidate
				break
			}
		}
		if slot.Key == "" || slot.ClosedAt != nil {
			t.Fatalf("no open slot for the registered merger: %+v", slot)
		}
		st := mounted.store
		release, _, err := st.StartProjectRelease(ctx, cfg.Project, time.Now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		releaseID := taskReleaseID("project", release.ID, key, key, slot)
		closed, err := client.CloseTaskRelease(ctx, key, slot.Key, dispatch.TaskReleaseClose{
			ReleaseID: releaseID, TeamRun: slot.TeamRun, Attempt: slot.Attempt,
		})
		if err != nil || closed.ClosedAt == nil || closed.ReleaseID != releaseID {
			t.Fatalf("close the merger for the project release: %+v, %v", closed, err)
		}
		if releaseRace {
			forwardRead()
			if status := testwait.Receive(t, "Dispatch's authorization response after the release closed the slot", racedStatus); status != http.StatusConflict {
				t.Fatalf("eligibility after release close answered %d, want %d", status, http.StatusConflict)
			}
		}
		if !loseAck {
			hold.Store(false)
			testwait.Eventually(t, "the real outbox to hold the wake while the task is closed for release", func() bool {
				var outstanding int
				var held bool
				if err := pool.QueryRow(ctx, `select count(*), coalesce(bool_or(last_error like '%project release to reopen%'), false)
					from outbox where issue=$1 and payload->>'event'=$2`, key, fmt.Sprint(event)).Scan(&outstanding, &held); err != nil {
					t.Fatal(err)
				}
				if outstanding == 0 {
					t.Fatalf("the daemon discarded the unpublished dequeue wake while release %s still owed reopening", releaseID)
				}
				return held
			})
			requireAccepted(0)
		}
		d.stop()
		if declinedReopen {
			hold.Store(true)
			closeReply.Store(http.StatusConflict)
			rebindHeldPorts(t, &cfg)
			d = startDaemon(t, cfg, o)
			testwait.Eventually(t, "the daemon to record the exact release's lost custody at boot", func() bool {
				var declined bool
				if err := pool.QueryRow(ctx, `select exists (select 1 from processed_events
					where source='project-task-reopen-declined' and event_id=$1)`, releaseID).Scan(&declined); err != nil {
					t.Fatal(err)
				}
				return declined
			})
			waitForRow(1, "the wake to still be pending after the declined reopen")
			d.stop()
			closeReply.Store(http.StatusServiceUnavailable)
			hold.Store(false)
			rebindHeldPorts(t, &cfg)
			d = startDaemon(t, cfg, o)
			waitForRow(0, "the second boot to settle the exact refused release's wake while custody reads are unavailable")
			requireAccepted(0)
			return
		}
		if !loseAck {
			var rowID int64
			if err := pool.QueryRow(ctx, `update outbox set next_at=now(), last_error=''
				where issue=$1 and payload->>'event'=$2 returning id`, key, fmt.Sprint(event)).Scan(&rowID); err != nil {
				t.Fatalf("make the unpublished wake due on the next boot: %v", err)
			}
			check := func(ctx context.Context) error {
				var ended bool
				if err := pool.QueryRow(ctx, `select ended_at is not null from project_releases where id=$1`, release.ID).Scan(&ended); err != nil || !ended {
					return fmt.Errorf("before opening task custody the daemon had ended the release = %t: %v", ended, err)
				}
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				for {
					var held bool
					if err := pool.QueryRow(ctx, `select first_publish is null and last_error like '%project release to reopen%'
						from outbox where id=$1`, rowID).Scan(&held); err != nil {
						return fmt.Errorf("before reopening the task, the restarted outbox no longer held wake %d: %w", rowID, err)
					}
					if held {
						return nil
					}
					select {
					case <-ticker.C:
					case <-ctx.Done():
						return fmt.Errorf("the restarted outbox did not hold wake %d while reopening was blocked: %w", rowID, ctx.Err())
					}
				}
			}
			bootBeforeOpen.Store(&check)
		}
		rebindHeldPorts(t, &cfg)
		d = startDaemon(t, cfg, o)
		if !loseAck {
			if err := testwait.Receive(t, "the boot outbox to hold the wake until the release opens the task", bootOutcome); err != nil {
				t.Fatal(err)
			}
			requireAccepted(0)
		}
		saved, session = startMerger(oldLaunch.Attempt)
		if saved.Attempt == oldLaunch.Attempt || saved.BindingID == "" || saved.BindingID == oldLaunch.BindingID ||
			saved.ProcessLocator == nil || oldLaunch.ProcessLocator == nil ||
			saved.ProcessLocator.Incarnation == oldLaunch.ProcessLocator.Incarnation ||
			saved.ProcessGeneration == 0 || session != oldSession {
			t.Fatalf("reopened task has launch %+v and session %s, want a new attempt, binding and process reusing session %s",
				saved, session, oldSession)
		}
		t.Logf("reopened the merger in the same session %s with a different attempt, binding and process", session)
		hold.Store(false)
		if loseAck {
			waitForRow(0, "the first wake to settle after its recipient was replaced")
			select {
			case unexpected := <-wakes:
				t.Fatalf("retried the already accepted wake to a replacement: %+v", unexpected)
			default:
			}
			requireAccepted(1)
			return
		}
	}

	sent := testwait.Receive(t, "the wake to the current merger's session", wakes)
	wantText := key + ": pull request acme/widgets#4711 left the merge queue at head " + head + "." +
		" This message does not give the reason for the removal." +
		" Read the pull request and its removals on GitHub. Then act on what you read."
	if sent.TargetSession != session || sent.Role != "" || sent.Message != wantText || sent.IdempotencyKey == "" || sent.Handoff == nil || *sent.Handoff {
		t.Fatalf("dequeue wake = %+v, want one direct notice %q to %s with an idempotency key and handoff disabled", sent, wantText, session)
	}
	if loseAck && sent.IdempotencyKey != first.IdempotencyKey {
		t.Fatalf("retry used %q after the lost acknowledgement, want the original key %q", sent.IdempotencyKey, first.IdempotencyKey)
	}
	waitForRow(0, "the persisted dequeue wake to finish before exact replay")
	requireAccepted(1)

	deliverGitHub(delivery, removal)
	countDequeues(1, "after replaying the exact GitHub delivery")
	replayed := publish(issueSubject, published.Data)
	if replayed <= published.Sequence {
		t.Fatalf("Dispatch event %d replay sequence = %d, want a new stream position after %d", event, replayed, published.Sequence)
	}
	dispatchHandled(t, js, cfg.Project, replayed)
	if written, outstanding := outboxRows(); written != 1 || outstanding != 0 {
		t.Fatalf("Dispatch event %d after exact replay wrote %d daemon outbox entries with %d outstanding, want one finished entry", event, written, outstanding)
	}
	select {
	case duplicate := <-wakes:
		t.Fatalf("exact replay sent a second dequeue wake: %+v", duplicate)
	case <-time.After(time.Second):
	}
	for _, msg := range listener.acceptedOn(notify.RoleTopicPrefix + string(saved.Claim)) {
		if strings.Contains(msg.Message, "left the merge queue") {
			t.Fatalf("dequeue also published to the merger's role: %+v", msg)
		}
	}
	t.Logf("After both replays, Dispatch event %d still has one finished daemon action and one wake to %s", event, session)
}
