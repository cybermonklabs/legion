package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
