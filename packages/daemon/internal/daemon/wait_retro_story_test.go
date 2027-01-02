package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAParallelRetrosWaitLetsTheMergeAndTheCloseGoAndItsTimeReachesItsStillOpenRun runs one issue's plan
// of a merging implementation and its review on the daemon with its controlled runtime, a test clock
// and a scratch Dispatch. Once the review passes, Dispatch offers the generated retro and merger of
// the implementation. The retro's agent declares through the declared wait route a wait 30 seconds
// ahead on a text that holds a slash, and the daemon takes it as the task wait of the retro's own
// launch. While that wait stands, the merger starts, the pull request merges, the merger reports and
// Dispatch verifies the issue's close; the retro's wait stays open and nothing is delivered. The
// retro's run is still open after the close. When the clock reaches the wait's time, the retro's
// session is told once that its time came, and Dispatch ends the wait at its deadline.
func TestAParallelRetrosWaitLetsTheMergeAndTheCloseGoAndItsTimeReachesItsStillOpenRun(t *testing.T) {
	t.Parallel()
	const waitingOn = "deploy/after-merge: the numbers of the merged change"
	clock := new(hourClock)
	sent := make(chan acceptedWaitDelivery, 8)
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "retro-wait", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+reopenMergeSecret, "ENVOY_REVIEWER_APP_ID=1")
		upstream, err := url.Parse(listener.url)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(upstream)
		envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send" {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				var message listenerwire.SendRequest
				if json.Unmarshal(body, &message) == nil && strings.HasPrefix(message.Message, "The time of your wait ") {
					sent <- acceptedWaitDelivery{request: message, at: clock.Now()}
					_, _ = io.WriteString(w, `{}`)
					return
				}
				req.Body = io.NopCloser(bytes.NewReader(body))
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(envoy.Close)
		r.cfg.EnvoyURL = envoy.URL
		r.tune = func(o *overrides) {
			o.outboxNow = clock.Now
			o.outboxSweep = 100 * time.Millisecond
		}
	})
	noDelivery := func(when string) {
		t.Helper()
		select {
		case got := <-sent:
			t.Fatalf("%s the daemon delivered %+v, want no delivery", when, got)
		default:
		}
	}
	issue := r.key
	branch, base := claim.IssueBranch(issue), r.repo.Head(t, "main")
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "change\n"}, "Implement the change")
	provider, pull := attestationPull(r, branch, head, base)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review the change.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull)))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan = %d %s", status, body)
	}
	approveTypedPlan(r)
	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, pull)
	review.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()

	retro := takeAttestationTask(r, client, "generated/retro/1/"+work.saved.Task, claim.RoleRetro, head, pull)
	wakeAt := clock.Now().UTC().Add(30 * time.Second).Truncate(time.Second)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: retro.worker.token,
		SessionID: retro.worker.session, Secret: retro.worker.secret, WaitingOn: waitingOn, WakeAt: wakeAt.Format(time.RFC3339)}, false)
	var answer api.WaitResponse
	if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK || answer.Wait == nil {
		t.Fatalf("the retro's wait until %s = %d %s (%v), want it taken", wakeAt, status, body, err)
	}
	view := *answer.Wait
	if view.Kind != "task" || view.Issue != issue || view.Claim != retro.worker.token || view.Task != retro.saved.Task ||
		view.TaskAttempt != retro.start.Run || view.TaskLaunch != retro.start.Launch || view.WaitingOn != waitingOn || !view.WakeAt.Equal(wakeAt) {
		t.Fatalf("the retro's wait = %+v, want the task wait of launch %d of its own attempt %s until %s", view, retro.start.Launch, retro.start.Run, wakeAt)
	}
	standing := func(when string) report.TaskWait {
		t.Helper()
		wait := retroTaskWait(t, client, issue, view.ID)
		if !wait.Current || wait.EndedAt != nil || wait.Session != retro.worker.session || wait.Task != retro.saved.Task ||
			wait.Attempt != retro.start.Run || wait.Launch != retro.start.Launch || !wait.WakeAt.Equal(wakeAt) {
			t.Fatalf("%s Dispatch holds the retro's wait as %+v, want it open for launch %d of %s until %s", when, wait, retro.start.Launch, retro.start.Run, wakeAt)
		}
		noDelivery(when)
		return wait
	}
	standing("once the retro declared its wait,")

	merger := takeAttestationTask(r, client, "generated/merger/1/"+work.saved.Task, claim.RoleMerger, head, pull)
	standing("once the merger started,")
	finishReopenMerge(r, listener, client, merger, branch, head, pull)
	standing("once the merger reported the merge,")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to verify the close while the retro waits", func() bool {
		closed, err := client.ReadCloseState(t.Context(), issue)
		if err != nil {
			t.Fatal(err)
		}
		return closed.State == "closed" && closed.Disposition == "verified" && closed.Request != nil
	})
	before := standing("once Dispatch verified the close,")
	if held := r.d.claim(retro.worker.token); held.Locator == nil || held.Pending == nil || held.Pending.ID != retro.saved.BindingID {
		t.Fatalf("after the close the retro's claim is %s with its process %v and delivery %+v, want its run still open", held.State, held.Locator, held.Pending)
	}
	if attempt := attestationAttempt(t, readTypedPlan(t, client, issue), retro.start.Run); !attempt.Current || attempt.Report != nil {
		t.Fatalf("after the close the retro's attempt is %+v, want it current with no report", attempt)
	}

	clock.pass(max(0, wakeAt.Sub(clock.Now())))
	delivered := testwait.ReceiveWithin(t, taskCutoverObservation, "the deadline of the retro's wait "+view.ID, "the clock reached it after the close", sent)
	message := delivered.request
	if delivered.at.Before(wakeAt) || message.TargetSession != retro.worker.session || !strings.Contains(message.Message, "The time of your wait "+view.ID+" came.") ||
		!strings.Contains(message.Message, waitingOn) || message.IdempotencyKey == "" || message.Handoff == nil || *message.Handoff {
		t.Fatalf("the retro's deadline delivered %+v at %s, want wait %s told to its session %s at or after %s", message, delivered.at, view.ID, retro.worker.session, wakeAt)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to end the retro's wait at its deadline", func() bool {
		wait := retroTaskWait(t, client, issue, view.ID)
		return !wait.Current && wait.EndedAt != nil && wait.EndReason == report.WaitEndDeadline && wait.Session == before.Session &&
			wait.Attempt == before.Attempt && wait.Launch == before.Launch
	})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the retro's deadline to leave the outbox", func() bool {
		var queued bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1 and kind = 'wait_due' and payload->>'id' = $2)`,
			issue, view.ID).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return !queued
	})
	noDelivery("after the retro's deadline was delivered,")
}

func retroTaskWait(t *testing.T, client *dispatch.HTTPClient, issue, id string) report.TaskWait {
	t.Helper()
	for _, wait := range readTypedPlan(t, client, issue).TaskWaits() {
		if wait.ID == id {
			return wait
		}
	}
	t.Fatalf("Dispatch's workflow of %s holds no wait %s", issue, id)
	return report.TaskWait{}
}
