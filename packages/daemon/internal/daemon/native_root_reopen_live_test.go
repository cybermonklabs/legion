package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABoardReopenGivesTheRootArchitectItsTurnBeforeAnotherClose(t *testing.T) {
	t.Parallel()
	t.Run("all-ended", func(t *testing.T) { exerciseBoardReopen(t, true, false, "") })
}

func TestABoardReopenWithARunningRetroGivesTheRootArchitectItsTurn(t *testing.T) {
	t.Parallel()
	exerciseBoardReopen(t, false, false, "")
}

func TestABoardReopenViaBacklogGivesTheRootArchitectItsTurnBeforeAnotherClose(t *testing.T) {
	t.Parallel()
	exerciseBoardReopen(t, true, true, "")
}

func TestAPersonCanCloseAReopenedRootDuringItsArchitectsTurn(t *testing.T) {
	t.Parallel()
	exerciseBoardReopen(t, true, false, record.DoneStatus)
}

func TestAPersonCanIceboxAReopenedRootDuringItsArchitectsTurn(t *testing.T) {
	t.Parallel()
	exerciseBoardReopen(t, true, false, "icebox")
}

func TestAReopenedRootStillRetriesWhenItsArchitectCannotReturn(t *testing.T) {
	t.Parallel()
	exerciseBoardReopen(t, true, false, "architect-died")
}

func exerciseBoardReopen(t *testing.T, endRetro, viaBacklog bool, exit string) {
	t.Helper()
	var listener *idleRigListener
	var workflowReads, closeReads, closeRechecks atomic.Uint64
	checkQuiet := endRetro && !viaBacklog && exit == ""
	nextChange := func(prompt shimwire.Prompt) bool {
		return strings.Contains(prompt.Message, "is open again. Record the next change")
	}
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "root-reopen", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+reopenMergeSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
		r.holdArchitectPrompt = nextChange
		if exit == "architect-died" {
			r.cfg.LaunchFailureLimit = 2
		}
		// No controller tick comes while the test runs, so no periodic roster pass can start the reopened
		// architect or apply the person's stop for an event the daemon dropped.
		r.tune = func(o *overrides) { o.controllerFirstWake = time.Hour }
		if checkQuiet {
			issueKey := r.key
			holdTick := r.tune
			r.tune = func(o *overrides) {
				holdTick(o)
				var queue *taskIssueQueue
				o.taskQueue = func(q *taskIssueQueue) { queue = q }
				supervising := o.supervising
				o.supervising = func(s *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
					if supervising != nil {
						supervising(s, apply)
					}
					outbox := queue.work.outbox
					checkClose := outbox.checkAutomaticClose
					outbox.checkAutomaticClose = func(ctx context.Context, issue dispatch.Issue) (bool, bool, error) {
						return checkClose(context.WithValue(ctx, reopenCloseReadKey{}, struct{}{}), issue)
					}
					wakeIssue := outbox.wakeFoldTasks
					outbox.wakeFoldTasks = func(issue string) {
						if issue == issueKey {
							closeRechecks.Add(1)
						}
						wakeIssue(issue)
					}
				}
				o.beforeTaskSnapshot = func(ctx context.Context, issue string) {
					if issue == issueKey {
						workflowReads.Add(1)
						if ctx.Value(reopenCloseReadKey{}) != nil {
							closeReads.Add(1)
						}
					}
				}
			}
		}
	})
	issue := r.key
	architect := r.worker(claim.RoleArchitect)
	r.keepSessionFile(issue, architect.session)
	branch, base := claim.IssueBranch(issue), r.repo.Head(t, "main")
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "change\n"}, "Implement the change")
	provider, pull := attestationPull(r, branch, head, base)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	form := fmt.Sprintf(`:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review the change.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull))
	artifact := r.document("plan.md", form)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan = %d %s", status, body)
	}
	approveTypedPlan(r)
	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	workReceipt := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, pull)
	review.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	generated := func(role claim.Role) attestationTask {
		return takeAttestationTask(r, client, fmt.Sprintf("generated/%s/1/%s", role, work.saved.Task), role, head, pull)
	}
	merger, retro := generated(claim.RoleMerger), generated(claim.RoleRetro)
	merged := finishReopenMerge(r, listener, client, merger, branch, head, pull)
	var closed dispatch.CloseState
	var oldGeneration uint64
	var closeReadFailed pollFailure
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the verified close to reach the daemon", func() bool {
		var err error
		closed, err = client.ReadCloseState(t.Context(), issue)
		if err != nil {
			closeReadFailed.note(t, "read the close state of %s: %v; the poll reads it again", issue, err)
			return false
		}
		local := recordOf(t, r.st.Pool(), r.records, issue)
		oldGeneration = local.Generation
		return local.VerifiedClosedRoot() && closed.State == "closed" && closed.Disposition == "verified" && closed.Request != nil
	})
	if endRetro {
		retro.submit(t, client, report.Facts{Summary: "Finished the retrospective.", Rating: new(4),
			RatingReason: new("The plan gave the work an independent review.")})
		retro.worker.endTurn()
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the closed root to stop its architect", func() bool {
		root := r.d.claim(architect.token)
		return root.Locator == nil && (!endRetro || r.d.claim(retro.worker.token).Locator == nil)
	})
	if held := r.d.claim(retro.worker.token); !endRetro && (held.Locator == nil || held.Pending == nil || held.Pending.ID != retro.saved.BindingID) {
		t.Fatalf("the bound retro was not working just before the board move: state=%s, pending=%+v", held.State, held.Pending)
	}
	architect.closeConn()
	r.ended[architect.token] = true
	t.Logf("verified close at revision %d in generation %d; retro ended=%t", closed.Revision, oldGeneration, endRetro)
	var since int64
	assertNoClose := func() {
		t.Helper()
		var asks int
		if err := provider.QueryRow(t.Context(), `select count(*) from issue_close_requests where issue_key = $1 and expected_revision >= $2`,
			issue, since).Scan(&asks); err != nil {
			t.Fatal(err)
		}
		if asks == 0 {
			return
		}
		for _, event := range scratchEventsOf(t, r.dispatch.base, issue) {
			if event.Seq >= since && event.status() != "" {
				t.Logf("status event %s seq=%d actor=%+v status=%s", event.Type, event.Seq, event.Actor, event.status())
			}
		}
		state, err := client.ReadCloseState(t.Context(), issue)
		if err == nil && state.Request != nil {
			t.Logf("Dispatch's newest close request: %+v", *state.Request)
		}
		t.Fatalf("the daemon asked Dispatch to close the reopened root %d times before its architect could act", asks)
	}
	if viaBacklog {
		var parked scratchIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "backlog"}, http.StatusOK, &parked)
		if parked.Status != "backlog" || parked.LastSeq <= closed.Revision {
			t.Fatalf("the person did not reopen the closed root into backlog: %+v", parked)
		}
		since = parked.LastSeq
		t.Logf("the person reopened to backlog at sequence %d", since)
	}
	var moved scratchIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "todo"}, http.StatusOK, &moved)
	if moved.Status != "todo" || moved.LastSeq <= max(since, closed.Revision) {
		t.Fatalf("the person did not move the reopened root to todo: %+v", moved)
	}
	if since == 0 {
		since = moved.LastSeq
	}
	t.Logf("the person wrote bare todo at sequence %d", moved.LastSeq)
	todoAt := time.Now()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the retrospective process from the first change to end", func() bool {
		assertNoClose()
		held, found, err := r.st.ReadClaim(t.Context(), retro.worker.token)
		if err != nil {
			t.Fatal(err)
		}
		return !found || held.Locator == nil || held.Generation > retro.saved.ProcessGeneration
	})
	retro.worker.closeConn()
	r.ended[retro.worker.token] = true
	var prompt shimwire.Prompt
	var reopened *stepClaimant
	// The reopened architect starts only after the issue worker reads the person's todo, admission gives
	// the root its slot again and the daemon launches the architect. Each step waits on Dispatch and
	// Postgres, which answer slowly under load, so this waits as long as the rig's other daemon steps. No
	// controller tick comes in the test (controllerFirstWake above), so only the todo's events can start it.
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the reopened architect's turn", func() bool {
		assertNoClose()
		r.attach()
		local := recordOf(t, r.st.Pool(), r.records, issue)
		if local.Generation <= oldGeneration {
			return false
		}
		reopened = r.worker(claim.RoleArchitect)
		select {
		case seen := <-reopened.prompts:
			if nextChange(seen) {
				prompt = seen
				return true
			}
			if begun, ok := reopened.begunAt(seen); ok {
				reopened.awaitTurn(seen, begun)
			} else {
				reopened.startTurn(seen)
			}
			reopened.endTurn()
		default:
		}
		return false
	})
	if begun, ok := reopened.begunAt(prompt); ok {
		reopened.awaitTurn(prompt, begun)
	} else {
		reopened.startTurn(prompt)
	}
	t.Logf("the reopened architect %s reached its next-change turn %s after the person moved the root to todo",
		reopened.session, time.Since(todoAt).Round(time.Millisecond))
	var touched scratchIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"title": "Next change to the widget"}, http.StatusOK, &touched)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the issue worker to hold close while the architect works", func() bool {
		assertNoClose()
		for line := range strings.Lines(r.logs.String()) {
			if !strings.Contains(line, "issue worker: reopened root waits for its architect before automatic close") {
				continue
			}
			var event struct {
				Issue    string `json:"issue"`
				Revision int64  `json:"revision"`
			}
			if json.Unmarshal([]byte(line), &event) == nil && event.Issue == issue && event.Revision >= touched.LastSeq {
				return true
			}
		}
		return false
	})
	assertNoClose()
	if checkQuiet {
		wantCloseReadStaysQuiet(r, &closeReads, &closeRechecks)
		assertNoClose()
	}
	if exit == "architect-died" {
		wantReopenedArchitectRetry(r, reopened, assertNoClose)
		return
	}
	if exit != "" {
		var stopped scratchIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": exit}, http.StatusOK, &stopped)
		if stopped.Status != exit || stopped.LastSeq <= touched.LastSeq {
			t.Fatalf("the person did not move the reopened root to %s: %+v", exit, stopped)
		}
		// The stop must come from the person's event: no controller tick comes in the test, and the daemon's
		// other timed read of an issue again (retainedRelist) waits five minutes after a dropped listing. The
		// bound is as long as the rig's other daemon steps, since the stop waits on Dispatch and Postgres too.
		stopAsked := time.Now()
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the person's stop to end the reopened architect's process", func() bool {
			assertNoClose()
			local := recordOf(t, r.st.Pool(), r.records, issue)
			return local.Status == exit && local.LastDispatchSeq >= stopped.LastSeq && r.d.claim(reopened.token).Locator == nil
		})
		assertNoClose()
		t.Logf("the person moved the issue to %s at revision %d and its architect stopped %s later", exit, stopped.LastSeq,
			time.Since(stopAsked).Round(time.Millisecond))
		return
	}
	if endRetro {
		beforeTurnEnd := workflowReads.Load()
		reopened.endTurn()
		var after dispatch.CloseState
		var closeReadFailed pollFailure
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to verify the close after the reopened architect ends its turn", func() bool {
			var err error
			after, err = client.ReadCloseState(t.Context(), issue)
			if err != nil {
				closeReadFailed.note(t, "read the close state of %s: %v; the poll reads it again", issue, err)
				return false
			}
			return after.State == "closed" && after.Disposition == "verified" &&
				after.Request != nil && after.Request.ExpectedRevision >= touched.LastSeq
		})
		requireReopenPreservedDelivery(t, readTypedPlan(t, client, issue), work.saved.Task, workReceipt)
		t.Logf("after the reopened architect ended its turn, Dispatch verified the close at revision %d",
			after.Request.ExpectedRevision)
		if checkQuiet {
			if workflowReads.Load() <= beforeTurnEnd {
				t.Fatal("ending the architect's turn did not trigger a new workflow read")
			}
			t.Logf("the end of the architect's turn brought the workflow reads to %d", workflowReads.Load())
		}
		return
	}
	updateTypedPlan(r, artifact, 2, form+`
:::plan_task{#next role="implementer" merges="false" workspace="worktree"}
Make the requested next change.
:::
`, http.StatusOK)
	next := takeAttestationTask(r, client, "next", claim.RoleImplementer, merged, 0)
	requireReopenPreservedDelivery(t, readTypedPlan(t, client, issue), work.saved.Task, workReceipt)
	reopened.endTurn()
	t.Logf("the reopened architect selected the next work; attempt %s started at the delivered merge %s", next.start.Run, merged)
}

type reopenCloseReadKey struct{}

func wantCloseReadStaysQuiet(r *tasksRig, reads, rechecks *atomic.Uint64) {
	t := r.t
	t.Helper()
	pool, issue := r.st.Pool(), r.key
	lastRead, lastRecheck := reads.Load(), rechecks.Load()
	local := recordOf(t, pool, r.records, issue)
	row := mustOutboxRow(t, issue, record.CloseRequest(local.DispatchStatus, "", local.Generation), time.Now())
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue an automatic close while the root architect works: %v", err)
	}
	testwait.WithinPolling(t, 6*time.Second, testwait.Poll, "the queued close to read the active architect and finish", func() bool {
		return reads.Load() > lastRead && statusRowsOf(t, pool, issue) == 0
	})
	quietSince := time.Now()
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the close to leave the issue worker quiet through another outbox sweep", func() bool {
		if got := reads.Load(); got != lastRead+1 {
			t.Fatalf("the held close made %d workflow reads, want one and no recheck", got-lastRead)
		}
		if got := rechecks.Load() - lastRecheck; got != 0 {
			t.Fatalf("the held close requested %d workflow rechecks, want none", got)
		}
		return time.Since(quietSince) >= 1200*time.Millisecond
	})
	t.Logf("the queued close made one workflow read (%d to %d), then stayed quiet while the architect worked", lastRead, reads.Load())
}

func requireReopenPreservedDelivery(t *testing.T, view dispatch.WorkflowSnapshot, key string, receipt report.Receipt) {
	t.Helper()
	slot := typedPlanSlot(t, view, "work")
	attempt := attestationAttempt(t, view, receipt.Run)
	if slot.Key != key || slot.Ready || slot.LaunchReady || slot.Attempt != receipt.Run && (slot.Attempt != "" || slot.ReleaseID == "") ||
		!attempt.PassStands || !attempt.Delivered || len(attempt.Launches) != 1 || attempt.Report == nil ||
		attempt.Report.ID != receipt.ID || !attempt.Report.Facts.SameAs(receipt.Facts) {
		t.Fatalf("the reopen replaced or restarted the delivered work %s: slot %+v, attempt %+v", receipt.ID, slot, attempt)
	}
	for _, other := range view.Attempts {
		if other.TaskKey == key && other.ID != receipt.Run {
			t.Fatalf("the reopen made another attempt %s for delivered work %s", other.ID, key)
		}
	}
}

func wantReopenedArchitectRetry(r *tasksRig, architect *stepClaimant, assertNoClose func()) {
	t := r.t
	t.Helper()
	process := r.d.claim(architect.token)
	if process.Locator == nil {
		t.Fatal("the reopened architect has no process to lose")
	}
	const refused = "the architect process cannot start"
	startFailure := fake.SpawnResult{Err: errors.New(refused)}
	r.rt.ScriptResume(startFailure, startFailure, startFailure)
	r.rt.ScriptSpawn(startFailure, startFailure, startFailure)
	r.rt.Emit(runtime.Observation{Locator: *locatorFromView(process.Locator), Kind: runtime.Gone, Detail: "the architect process ended"})
	testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "the daemon to retry the dead architect without starting it", func() bool {
		assertNoClose()
		current, found, err := r.st.ReadClaim(t.Context(), architect.token)
		if err != nil {
			t.Fatal(err)
		}
		return found && current.State == supervise.StateLaunching && current.Locator == nil &&
			current.Budgets.LaunchFailures >= 2 && strings.Contains(current.LastStartFailure, refused)
	})
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the death notice to wait for the architect", func() bool {
		assertNoClose()
		var queued int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2
			and payload->>'kind' = 'worker-died' and payload->'failure'->>'detail' = $3`,
			r.key, string(record.OutboxKindNotice), record.ArchitectLaunchesFailing).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued > 0
	})
	var told int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source = $1 and event_id = $2`,
		record.PodTroubleToldSource, r.key).Scan(&told); err != nil {
		t.Fatal(err)
	}
	if got := controllerNoticeRows(t, r.st.Pool()); told != 1 || got > 1 {
		t.Fatalf("the root architect's failed restart was told to the controller %d times and has %d controller notices in the outbox, want it told once", told, got)
	}
	assertNoClose()
	t.Log("the root architect died, its launch was retried and refused, its notice waited for it, and the controller was told once")
}

const reopenMergeSecret = "reopen-merge-fixture"

func finishReopenMerge(r *tasksRig, listener *idleRigListener, client *dispatch.HTTPClient, merger attestationTask, branch, head string, number int) string {
	t := r.t
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var pull map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(r, "main", branch)
	r.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merged
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]string{"login": "fixture-worker", "type": "User"}
	body, err := json.Marshal(map[string]any{
		"action": "closed", "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(reopenMergeSecret))
	mac.Write(body)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.url+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-GitHub-Delivery", "merge-"+r.key)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("publish the merged pull request = %d %s", response.StatusCode, body)
	}
	var eventsReadFailed pollFailure
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record the protected finalization", func() bool {
		status, answer := dispatchAnswerAs(t, r.dispatch.base, http.MethodGet, "/api/v1/issues/"+r.key+"/events", nil, asSession)
		if status != http.StatusOK {
			eventsReadFailed.note(t, "read the events of %s = %d %s; the poll reads them again", r.key, status, answer)
			return false
		}
		var events []scratchEvent
		if err := json.Unmarshal(answer, &events); err != nil {
			t.Fatalf("decode the events of %s from %s: %v", r.key, answer, err)
		}
		for _, event := range events {
			if event.Type == "pull_request.finalized" && strings.Contains(string(event.Payload), merged) &&
				strings.Contains(string(event.Payload), `"protected":true`) {
				return true
			}
		}
		return false
	})
	merger.submit(t, client, report.Facts{Summary: "Merged the change.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number, MergeCommit: merged}})
	merger.worker.endTurn()
	return merged
}

func TestTheRigDefersARefusedBootTokenOnlyForALaunchThatEndedBeforeItAsked(t *testing.T) {
	t.Parallel()
	const bootToken = "boot-token"
	asked := time.Now()
	retired := supervise.Claim{State: supervise.StateQueued, Generation: 2, BootTokenHash: supervise.HashBootToken(bootToken),
		EndCause: supervise.EndCause{Kind: supervise.EndRequested, Generation: 2, At: asked.Add(-time.Millisecond)}}
	for _, tc := range []struct {
		name   string
		change func(*supervise.Claim)
		want   bool
	}{
		{"its launch was ended before it asked", func(*supervise.Claim) {}, true},
		{"its launch goes on", func(c *supervise.Claim) { c.State, c.EndCause = supervise.StateLaunching, supervise.EndCause{} }, false},
		{"its launch goes on after an earlier one was ended", func(c *supervise.Claim) { c.State, c.Generation = supervise.StateLaunching, 3 }, false},
		{"its launch was ended only after it asked", func(c *supervise.Claim) { c.EndCause.At = asked.Add(time.Millisecond) }, false},
		{"its launch failed and nobody ended it", func(c *supervise.Claim) { c.EndCause.Kind = supervise.EndFailedStart }, false},
		{"its claim waits for a start, and the end was of an earlier launch", func(c *supervise.Claim) { c.Generation = 3 }, false},
		{"its claim holds the token of another launch", func(c *supervise.Claim) { c.BootTokenHash = supervise.HashBootToken("another") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := retired
			tc.change(&held)
			if got := launchRetiredBefore(asked, held, bootToken); got != tc.want {
				t.Errorf("deferred=%t, want %t", got, tc.want)
			}
		})
	}
}

// pollFailure logs a failed read inside a poll only when its text differs from the last one it logged,
// so a poll that reads again does not repeat the same line on each try.
type pollFailure struct{ last string }

func (p *pollFailure) note(t *testing.T, format string, args ...any) {
	t.Helper()
	if text := fmt.Sprintf(format, args...); text != p.last {
		p.last = text
		t.Log(text)
	}
}
