package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// mergeQueueRemovalText is the text the daemon sent a merger before #14262, when it read the
// removal from GitHub (record.MergeQueueRemoval.Message at acbff2a2, Unread false). This test states
// it, rather than calling the record package, so the same test runs where that type does not exist.
func mergeQueueRemovalText(issue, repo string, number int, head string) string {
	return fmt.Sprintf("%s: pull request %s#%d left the merge queue at head %s."+
		" This message does not give the reason for the removal."+
		" Read the pull request and its removals on GitHub. Then act on what you read.", issue, repo, number, head)
}

// GitHub's dequeued delivery of a pull request reaches Dispatch's own intake on the bus. Dispatch
// decides the removal from that delivery alone and records it on the issue; the daemon, which
// reads no GitHub, hears Dispatch's event and tells the issue's current merger, at its launch's
// session, once. The same delivery sent again appends and wakes nothing; a later removal, a new
// delivery, wakes the merger again.
func TestAGitHubDequeueThroughDispatchWakesTheCurrentMergerOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo, number = "acme/widgets", 4711
	head := fmt.Sprintf("%040x", 0xc0ffee0000+number)
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.Gates.Design = config.DesignGateOff.Steps()
	wakes := make(chan listenerwire.SendRequest, 8)
	listener := newNoticeListener()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			listener.ServeHTTP(w, r)
			return
		}
		var message listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.Contains(message.Message, "left the merge queue") {
			wakes <- message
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
	provider, err := pgxpool.New(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provider.Close)
	if _, err := provider.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete,
		 title, url, event_at, checked_at, verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
		values ($1, $2, $3, $4, 'main', 'open', $5, 'title_body', true,
		 $5 || ' the work', $6, now(), now(), $1, $3, now())`, repo, number, head, claim.IssueBranch(key), key,
		fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)); err != nil {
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
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{{ID: "merge", Role: "merger",
			Agent: "merger", Needs: []string{}, Merges: new(true), Repository: repo, PullRequest: number}},
	}); err != nil {
		t.Fatalf("select the merge plan for %s: %v", key, err)
	}
	rt, mounted := fake.NewRuntime(), &built{}
	rt.InPod = true
	o := fakeRuntime(rt, mounted)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.outboxSweep = 100 * time.Millisecond
	d := startDaemon(t, cfg, o)
	setDispatchStatus(t, board.base, key, "todo")

	var saved store.SavedTaskLaunch
	var attempt string
	testwait.Eventually(t, "the merger's launch with a live process", func() bool {
		snapshot, err := client.WorkflowSnapshot(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID != "merge" || slot.Attempt == "" {
				continue
			}
			launch, found, err := mounted.store.LatestTaskLaunch(ctx, key, slot.Key, slot.Attempt)
			if err != nil {
				t.Fatal(err)
			}
			if found && launch.ProcessGeneration != 0 && slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == launch.Claim }) {
				saved, attempt = launch, slot.Attempt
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
	testwait.Eventually(t, "the merger's working claim and the session Dispatch holds for its launch", func() bool {
		worker, found, err := mounted.store.ReadClaim(ctx, saved.Claim)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := client.WorkflowSnapshot(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		a, held := taskAttemptOf(snapshot, attempt)
		return found && worker.State == supervise.StateWorking && held && len(a.Launches) > 0 &&
			a.Launches[len(a.Launches)-1].Session == session && a.Launches[len(a.Launches)-1].Placement != nil &&
			a.Launches[len(a.Launches)-1].Placement.Revision == head
	})

	conn := testnats.Connect(t, natsURL)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(repo, "/", "."), number)
	dequeued := func(delivery, reason string) {
		t.Helper()
		payload, err := json.Marshal(map[string]string{
			"kind": "pr", "action": "dequeued", "repo": repo, "number": strconv.Itoa(number), "title": key + " the work",
			"author": "author", "url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "head_sha": head,
			"sender": "github-merge-queue[bot]", "head_ref": claim.IssueBranch(key), "head_repo": repo, "base_ref": "main",
			"state": "open", "draft": "false", "stack_read": "true", "merged": "false",
			"updated_at": time.Now().UTC().Add(time.Second).Format(time.RFC3339), "reason": reason,
		})
		if err != nil {
			t.Fatal(err)
		}
		publishEnvelopeOn(t, js, subject, "github", delivery, string(payload))
	}
	wake := func(what string) listenerwire.SendRequest {
		t.Helper()
		select {
		case msg := <-wakes:
			return msg
		case <-time.After(90 * time.Second):
			t.Fatalf("%s: the merger's session was sent no word of the removal in 90s", what)
		}
		return listenerwire.SendRequest{}
	}
	want := mergeQueueRemovalText(key, repo, number, head)
	told := func(msg listenerwire.SendRequest, what string) {
		t.Helper()
		if msg.TargetSession != session || msg.Message != want || msg.IdempotencyKey == "" || msg.Handoff == nil || *msg.Handoff {
			t.Fatalf("%s: the dequeue notice was %+v, want one live-only notice %q to %s", what, msg, want, session)
		}
	}

	dequeued(key+"-dequeue-ci", "CI_FAILURE")
	first := wake("GitHub's CI_FAILURE removal")
	told(first, "GitHub's CI_FAILURE removal")
	dequeued(key+"-dequeue-ci", "CI_FAILURE")
	dequeued(key+"-dequeue-manual", "MANUAL")
	second := wake("GitHub's later MANUAL removal")
	told(second, "GitHub's later MANUAL removal")
	if second.IdempotencyKey == first.IdempotencyKey {
		t.Fatalf("the later removal reused the first notice's key %q", first.IdempotencyKey)
	}
	if testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool { return len(wakes) != 0 }) {
		t.Fatalf("a removal woke the merger a third time: %+v, want one wake per GitHub removal", <-wakes)
	}
	var appended int
	if err := provider.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = 'pull_request.dequeued'`, key).Scan(&appended); err != nil {
		t.Fatal(err)
	}
	if appended != 2 {
		t.Fatalf("Dispatch appended %d pull_request.dequeued events for two GitHub removals and one redelivery, want 2", appended)
	}
}

// dequeueReconciled is the daemon intake's reconcile of one pull_request.dequeued notification:
// the hint the Dispatch consumer handed the task issue queue, and the reconcile's result.
type dequeueReconciled struct {
	hint intake.IssueHint
	err  error
}

// GitHub's dequeued delivery reaches the merger's current launch session once, through each real
// step of the ingress, while a project release holds the merger's task closed across the daemon's
// boot. Dispatch hears the delivery on the bus and its writer appends pull_request.dequeued on the
// issue; the daemon intake (the Dispatch consumer, then the task issue queue's reconcile) queues one
// removal. The outbox holds it while the release runs, and in the boot's window: the boot ends the
// release before attach, attach builds the outbox with the record of the releases the boot ended,
// and only a reconcile after attach reopens the task. The boot's reconcile reopens it, the next
// merger attempt launches, and the outbox tells that launch's session once. The same Dispatch
// event reconciled again tells nobody.
func TestAGitHubDequeueThroughDispatchHeldAcrossAProjectReleaseAndTheBootWakesTheCurrentMergerOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	natsURL := testnats.URL(t)
	f := newMergeWakeOn(t, true, scratchDispatchOptions{natsURL: natsURL, github: blockersGitHub(t)})
	const repo, reason = startedAgainRepo, "CI_FAILURE"
	number, head := f.removal.Number, f.removal.Head

	release, _, err := f.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	f.closeTask(t, func(slot dispatch.WorkflowTaskSlot) string {
		return taskReleaseID("project", release.ID, f.key, f.key, slot)
	})

	// The daemon intake: the Dispatch consumer hands each issue notification to the task issue
	// queue (HandoffIssue, as configureIntake sets it), whose reconcile queues the removal of a
	// pull_request.dequeued event (queueMergeQueueRemoval) and runs the boot's reopen pass
	// (resumeProjectTaskReleases). The queue's prepare and apply, the import's report forwarding and
	// the task launch reconcile, are left out: currentSession launches the merger below.
	queue, err := newTaskIssueQueue(f.work, f.client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.life = ctx
	dequeues := make(chan dequeueReconciled, 8)
	var intakeMu sync.Mutex
	intakeOpen := true
	handoff := func(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
		intakeMu.Lock()
		defer intakeMu.Unlock()
		if !intakeOpen {
			return false
		}
		if hint.Kind != intake.PullRequestDequeuedEvent {
			return queue.offer(ctx, hint, complete)
		}
		return queue.offer(ctx, hint, func(err error) {
			if complete != nil {
				complete(err)
			}
			dequeues <- dequeueReconciled{hint: hint, err: err}
		})
	}
	js, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatal(err)
	}
	consumers, err := intake.OpenConsumers(ctx, js, f.st.Pool(), intake.ConsumerSpec{
		Project: "LEGION", AckWait: time.Minute, NakDelay: time.Second, Logger: quietLogger(),
		ReadDispatchEvent: f.client.IssueEvent, ReadDispatchProjectEvent: f.client.ProjectEvent, HandoffIssue: handoff,
	})
	if err != nil {
		t.Fatal(err)
	}
	closeIntake := sync.OnceFunc(consumers.Close)
	t.Cleanup(closeIntake)
	if err := consumers.StartDispatch(ctx); err != nil {
		t.Fatal(err)
	}

	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "dequeued", "repo": repo, "number": strconv.Itoa(number), "title": f.key + " the work",
		"author": "author", "url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "head_sha": head,
		"sender": "github-merge-queue[bot]", "head_ref": claim.IssueBranch(f.key), "head_repo": repo, "base_ref": "main",
		"state": "open", "draft": "false", "stack_read": "true", "merged": "false",
		"updated_at": time.Now().UTC().Add(time.Second).Format(time.RFC3339), "reason": reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	publishEnvelopeOn(t, js, fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(repo, "/", "."), number),
		"github", f.key+"-dequeue-ci", string(payload))
	heard := testwait.Receive(t, "the daemon intake's reconcile of Dispatch's pull_request.dequeued event", dequeues)
	for heard.err != nil {
		t.Logf("the daemon intake's reconcile of Dispatch event %d failed and runs again on its redelivery: %v", heard.hint.Event, heard.err)
		heard = testwait.Receive(t, "the redelivered reconcile of Dispatch's pull_request.dequeued event", dequeues)
	}
	hint := heard.hint
	// The intake stops here, so no reconcile of another notification runs beside the boot's steps.
	intakeMu.Lock()
	intakeOpen = false
	intakeMu.Unlock()
	closeIntake()
	testwait.Eventually(t, "the task issue queue to finish each reconcile the intake handed it", func() bool {
		queue.mu.Lock()
		defer queue.mu.Unlock()
		return len(queue.issues) == 0
	})

	var appended int
	if err := f.provider.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = 'pull_request.dequeued'`, f.key).Scan(&appended); err != nil {
		t.Fatal(err)
	}
	var event, seq int64
	var written record.MergeQueueRemoval
	if err := f.provider.QueryRow(ctx, `select id, seq, payload->>'repository', (payload->>'number')::int, payload->>'head', payload->>'reason'
		from events where issue_key = $1 and type = 'pull_request.dequeued' order by id limit 1`, f.key).Scan(
		&event, &seq, &written.Repo, &written.Number, &written.Head, &written.Reason); err != nil {
		t.Fatal(err)
	}
	written.Event = event
	want := record.MergeQueueRemoval{Event: event, Repo: repo, Number: number, Head: head, Reason: reason}
	if appended != 1 || written != want {
		t.Fatalf("Dispatch appended %d pull_request.dequeued events, the first %+v, for one GitHub removal; want one %+v", appended, written, want)
	}
	if hint.Issue != f.key || hint.Kind != intake.PullRequestDequeuedEvent || hint.Event != event || hint.Revision != seq || hint.Reload {
		t.Fatalf("the Dispatch consumer handed %+v, want Dispatch event %d at revision %d of %s", hint, event, seq, f.key)
	}
	queued := f.queuedRemovals(t)
	if len(queued) != 1 || queued[0].removal != want {
		t.Fatalf("the daemon intake queued %+v for Dispatch event %d, want one removal %+v", queued, event, want)
	}
	row := queued[0].row
	f.removal = want

	err = runRemoval(t, f.out, row)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "project release that closed its merger's task") {
		t.Fatalf("the removal while the project release holds the task closed = %v, want it held for that release", err)
	}
	f.requireNothingSent(t, "while the project release holds the task closed")

	if ended, err := f.st.EndProjectReleasesAtBoot(ctx, f.out.project, time.Now()); err != nil || ended != 1 {
		t.Fatalf("the boot ended %d project releases, %v, want release %d ended", ended, err, release.ID)
	}
	booted := f.bootedOutbox()
	// The running outbox first sees the record after attach; the executor built before attach,
	// without it, holds the removal too.
	f.requireHeldForTheBootsReopen(t, runRemoval(t, booted, row), "after the boot ended the release and before attach")
	f.attachReleaseRecord(t, booted)
	f.requireHeldForTheBootsReopen(t, runRemoval(t, booted, row), "after attach and before the boot's reopen pass")

	reconcile := func(handed intake.IssueHint, what string) {
		t.Helper()
		done := make(chan error, 1)
		if !queue.offer(ctx, handed, func(err error) { done <- err }) {
			t.Fatalf("the task issue queue refused %s", what)
		}
		if err := testwait.Receive(t, what, done); err != nil {
			t.Fatalf("%s = %v", what, err)
		}
	}
	reconcile(intake.IssueHint{Issue: f.key, Reload: true}, "the boot's reconcile of the issue after attach")
	if reopened := f.slot(t); reopened.ClosedAt != nil || reopened.Attempt == mergeWakeAttempt {
		t.Fatalf("the boot's reopen pass left the merge task %+v, want it open for a next merger attempt", reopened)
	}
	err = runRemoval(t, booted, row)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its current merger to launch") {
		t.Fatalf("the removal before the reopened task's merger launched = %v, want it held for that launch", err)
	}
	f.requireNothingSent(t, "before the reopened task's merger launched")
	session := f.currentSession(t, "ses-merger-after-release")
	if launch := f.latestLaunch(t); launch.Attempt == mergeWakeAttempt || launch.Session != session {
		t.Fatalf("the merger's launch after the release is %+v, want the next attempt's launch at %s", launch, session)
	}
	if err := runRemoval(t, booted, row); err != nil {
		t.Fatalf("the held removal after the boot reopened the task = %v, want it delivered", err)
	}
	text := mergeQueueRemovalText(f.key, repo, number, head)
	if msg := f.requireToldOnce(t, session); msg.Message != text || msg.TargetSession != session ||
		msg.IdempotencyKey == "" || msg.IdempotencyKey != record.OutboxPublishKey(row.ID, row.CreatedAt) || msg.Handoff == nil || *msg.Handoff {
		t.Fatalf("the dequeue notice was %+v, want one live-only notice %q to %s at row %d's key %q",
			msg, text, session, row.ID, record.OutboxPublishKey(row.ID, row.CreatedAt))
	}
	if left := f.queuedRemovals(t); len(left) != 0 {
		t.Fatalf("the delivered removal is still queued: %+v, want its row finished", left)
	}

	reconcile(hint, fmt.Sprintf("the daemon intake's second reconcile of Dispatch event %d", event))
	replayed := f.queuedRemovals(t)
	for _, again := range replayed {
		_ = runRemoval(t, booted, again.row)
	}
	f.requireNothingSent(t, fmt.Sprintf("after the daemon intake reconciled Dispatch event %d again", event))
	if len(replayed) != 0 {
		t.Fatalf("the second reconcile of Dispatch event %d queued %+v, want nothing", event, replayed)
	}
}
