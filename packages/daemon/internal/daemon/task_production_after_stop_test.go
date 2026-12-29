package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAWorkflowStartStartsAStoppedWorkerAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const (
		repository   = "acme/widgets"
		pull         = 42
		repositoryID = 101
		pullID       = 241
		testerAgent  = "merge-tester"
		production   = "generated/production/1/default/input"
	)
	head, merge := strings.Repeat("a", 40), strings.Repeat("b", 40)
	w := newAcceptedTaskWorkflow(t, dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", ProductionCheckRole: new("tester"),
		Tasks: []dispatch.WorkflowTask{
			{ID: "input", Role: "implementer", Agent: "merge-input", Needs: []string{}, Merges: new(true)},
			{ID: "verify", Role: "tester", Type: "testing", Agent: testerAgent, Needs: []string{"input"},
				Attests: []string{"input"}, Merges: new(false)},
		},
	}, false)
	provider, err := pgx.Connect(ctx, w.board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Close(testwait.Context(t)) })
	if _, err := provider.Exec(ctx, `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
		repository, strings.Repeat("c", 40)); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
		event_at, checked_at, attribution_source, attribution_complete, verified_head_repository, verified_repository_head_sha,
		verified_repository_event_at, pull_repository_id, pull_request_id)
		values ($1, $2, $3, $4, 'main', 'open', $5, now(), now(), 'title_body', true, $1, $3, now(), $6, $7)`,
		repository, pull, head, claim.IssueBranch(w.issue), w.issue, repositoryID, pullID); err != nil {
		t.Fatal(err)
	}
	w.start()
	submit := func(worker waitWorker, facts report.Facts) report.Receipt {
		t.Helper()
		saved := worker.launch
		receipt, err := w.client.SubmitRunReport(ctx, w.issue, saved.Attempt, report.Submission{
			Launch: saved.Launch, BindingID: saved.BindingID, Session: saved.Session, Facts: facts,
		})
		if err != nil || receipt.ID == "" || !receipt.ForLaunch(w.issue, saved.Attempt, saved.Launch, saved.Session) {
			t.Fatalf("record %s's bound result: receipt %+v error %v", saved.Task, receipt, err)
		}
		worker.shim.send(shimwire.AgentEnd{})
		worker.shim.send(shimwire.PromptResult{ID: worker.prompt.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
		return receipt
	}
	input := w.startWorker("input")
	workReceipt := submit(input, report.Facts{Summary: "Publish the merge input.", Body: `{}`, Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: repository, Number: pull, RepositoryID: repositoryID, PullID: pullID}})
	old := w.startWorker("verify")
	beforeStop, beforeStopAt := w.snapshot().Revision, time.Now().UTC()
	testReceipt := submit(old, report.Facts{Summary: "The pull request passes its pre-merge check.", Body: `{}`, Commit: head, Verdict: "pass"})
	hasBoundLaunch := func(worker waitWorker) bool {
		saved, found, err := w.mounted.store.LatestTaskLaunch(ctx, w.issue, worker.launch.Task, worker.launch.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		return found && saved.Claim == worker.launch.Claim && saved.Session == worker.launch.Session &&
			saved.Launch == worker.launch.Launch && saved.ProcessGeneration == worker.launch.ProcessGeneration &&
			saved.BindingID != "" && saved.BindingID == worker.launch.BindingID && saved.BindingID == worker.prompt.DeliveryID
	}
	originalTester := func(snapshot dispatch.WorkflowSnapshot) (dispatch.WorkflowAttempt, bool) {
		got, found := taskAttemptOf(snapshot, old.launch.Attempt)
		if !found || got.TaskKey != old.launch.Task || got.Report == nil || got.Report.ID != testReceipt.ID ||
			got.Report.Commit != head || !got.Report.ForLaunch(w.issue, old.launch.Attempt, old.launch.Launch, old.launch.Session) ||
			len(got.Launches) != 1 {
			return got, false
		}
		launch := got.Launches[0]
		return got, launch.Agent == testerAgent && launch.Number == old.launch.Launch &&
			launch.Session == old.launch.Session && hasBoundLaunch(old)
	}
	available := func(tester dispatch.WorkflowAttempt) bool {
		return tester.PassStands && slices.Contains(tester.Independent, input.launch.Task) && !tester.Launches[0].Retired
	}
	var idle supervise.Claim
	testwait.Eventually(t, "the independent tester's accepted report to stand and its original turn to be settled", func() bool {
		tester, original := originalTester(w.snapshot())
		worker, found, err := w.mounted.store.ReadClaim(ctx, old.launch.Claim)
		if err != nil {
			t.Fatal(err)
		}
		idle = worker
		return original && available(tester) && found && worker.State == supervise.StateIdle && worker.Pending == nil && worker.Locator != nil &&
			worker.Session == old.launch.Session && worker.SessionFile != "" && worker.Generation == old.launch.ProcessGeneration
	})
	if live, err := w.runtime.Probe(ctx, *idle.Locator); err != nil || live.Kind != runtime.Alive {
		t.Fatalf("the prior tester could not have run new work before the stop: %+v, %v", live, err)
	}
	theOperatorStops(t, w.d, old.launch.Claim)
	stopped, found, err := w.mounted.store.ReadClaim(ctx, old.launch.Claim)
	if err != nil || !found || !stopped.StopHolds() || stopped.Locator != nil || stopped.Generation != idle.Generation ||
		stopped.Session != idle.Session || stopped.SessionFile != idle.SessionFile {
		t.Fatalf("the stopped tester has no durable fence and saved session: %+v found=%t error=%v", stopped, found, err)
	}
	if dead, err := w.runtime.Probe(ctx, *idle.Locator); err != nil || dead.Kind != runtime.Gone {
		t.Fatalf("the operator did not stop the original tester process: %+v, %v", dead, err)
	}
	if err := old.shim.conn.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the stopped tester's stream to disconnect", func() bool {
		return !w.mounted.connected(old.launch.Claim)
	})

	js := workflowJetStream(t, w.board.natsURL)
	publish := func(event busEvent) {
		t.Helper()
		subject := strings.Join([]string{"notifications.dispatch.issue", w.d.cfg.Project, w.issue, event.Type}, ".")
		body, err := json.Marshal(dispatchEnvelope(subject, event.ID, event.raw()))
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(ctx, subject, body)
		if err != nil {
			t.Fatal(err)
		}
		dispatchHandled(t, js, w.d.cfg.Project, ack.Sequence)
	}
	stale := busEvent{ID: 1 << 40, Key: w.issue, Seq: beforeStop, Type: report.TaskChangedEvent, At: beforeStopAt,
		Actor: map[string]any{"kind": "system", "id": "workflow"}, Payload: map[string]any{"task": old.launch.Task}}
	publish(stale)
	if calls := launchesOf(w.runtime, old.launch.Claim); len(calls) != 1 {
		t.Fatalf("a pre-stop notification started the stopped tester: %d launches", len(calls))
	}
	open := w.snapshot()
	if got, original := originalTester(open); !original || !available(got) {
		t.Fatalf("the stopped tester ceased to be a concrete candidate before the merge: %+v", got)
	}
	if slices.ContainsFunc(open.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == production }) {
		t.Fatal("Dispatch offered the production task before the protected merge")
	}

	if tag, err := provider.Exec(ctx, `update pull_request_heads set state = 'merged', merged_at = now(), merge_commit_sha = $3,
		event_at = now(), checked_at = now(), verified_repository_event_at = now()
		where repo = $1 and number = $2 and state = 'open'`, repository, pull, merge); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the exact pull request's protected merge: %d updated rows, %v", tag.RowsAffected(), err)
	}
	merged := w.snapshot()
	if !slices.ContainsFunc(merged.PullRequests, func(got dispatch.WorkflowPull) bool {
		return got.Repository == repository && got.Number == pull && got.RepositoryID == repositoryID && got.PullID == pullID &&
			got.Head == head && got.Merge == merge && got.State == "merged" && got.Base == "main" && got.Protected
	}) {
		t.Fatalf("Dispatch did not verify the protected merge %s for pull %d: %+v", merge, pull, merged.PullRequests)
	}
	source, found := taskAttemptOf(merged, input.launch.Attempt)
	if !found || !source.Delivered || source.Report == nil || source.Report.ID != workReceipt.ID {
		t.Fatalf("the reported input was not delivered by this merge: %+v", source)
	}
	if !slices.ContainsFunc(merged.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Key == production && slot.Role == "tester" && slot.Serves != nil && *slot.Serves == input.launch.Task &&
			slot.MergeOccurrence != nil && *slot.MergeOccurrence != "" && (slot.Ready || slot.Attempt != "")
	}) {
		t.Fatalf("the protected merge offered no configured production task %s", production)
	}
	prior, original := originalTester(merged)
	if !original {
		t.Fatalf("the verified merge changed the identity of the old tester's accepted report or launch: %+v", prior)
	}
	finalized := busEvent{ID: stale.ID + 1, Key: w.issue, Seq: merged.Revision, Type: "pull_request.finalized", At: time.Now().UTC(),
		Actor: map[string]any{"kind": "system", "id": "pull-request-finalized"},
		Payload: map[string]any{"repository": repository, "number": pull, "head": head, "merge": merge,
			"state": "merged", "base": "main", "protected": true}}
	publish(finalized)
	current := w.startWorker(production)
	currentSpec := lastLaunch(t, w.runtime, current.launch.Claim)
	if current.launch.Attempt == old.launch.Attempt || current.launch.Task != production || current.launch.Launch != 1 ||
		currentSpec.ReviewHead != merge || currentSpec.Repository.String() != repository ||
		current.prompt.DeliveryID != current.launch.BindingID || current.prompt.DeliveryID == old.prompt.DeliveryID {
		t.Fatalf("the finalized merge did not send one fresh production assignment: old=%+v current=%+v review head=%s prompt=%q",
			old.launch.TaskLaunch, current.launch.TaskLaunch, currentSpec.ReviewHead, current.prompt.DeliveryID)
	}
	logTesterSelection := func() {
		t.Helper()
		var storedAgent string
		err := provider.QueryRow(ctx, `select coalesce(task->>'agent', '') from workflow_task_attempts
			where issue_key = $1 and task_key = $2 and id = $3::uuid`,
			w.issue, production, current.launch.Attempt).Scan(&storedAgent)
		t.Logf("production task %s attempt %s: agent stored at take=%q, read error=%v", production, current.launch.Attempt, storedAgent, err)
		position, positionErr := w.mounted.store.TaskTakePosition(ctx, w.issue, production, current.launch.TeamRun, current.launch.Attempt)
		oldClaim, found, claimErr := w.mounted.store.ReadClaim(ctx, old.launch.Claim)
		t.Logf("prior claim %s: stop held at row %d after operator stop; after production start found=%t stop holds=%t stop row=%d last start=%d locator present=%t generation=%d; production take row=%d; read errors=%v, %v",
			old.launch.Claim, stopped.StoppedStartRow, found, oldClaim.StopHolds(), oldClaim.StoppedStartRow, oldClaim.LastStartRow,
			oldClaim.Locator != nil, oldClaim.Generation, position, positionErr, claimErr)
		t.Logf("prior tester at merged revision %d: attempt=%s definition agent=%q decision=%s pass stands=%t independent inputs=%v launches=%+v",
			merged.Revision, prior.ID, prior.Definition.Agent, prior.Decision, prior.PassStands, prior.Independent, prior.Launches)
		after, err := w.client.WorkflowSnapshot(ctx, w.issue)
		if err != nil {
			t.Logf("read Dispatch after the production start: %v", err)
			return
		}
		generated, generatedFound := taskAttemptOf(after, current.launch.Attempt)
		previous, priorFound := taskAttemptOf(after, old.launch.Attempt)
		t.Logf("Dispatch at revision %d: production found=%t definition=%+v previous attempt=%q launches=%+v",
			after.Revision, generatedFound, generated.Definition, generated.Previous, generated.Launches)
		t.Logf("prior tester after production starts: found=%t decision=%s pass stands=%t independent inputs=%v launches=%+v",
			priorFound, previous.Decision, previous.PassStands, previous.Independent, previous.Launches)
	}
	reused := current.launch.Claim == old.launch.Claim
	if available(prior) {
		if !reused || current.launch.Session != idle.Session || current.launch.ProcessGeneration <= idle.Generation ||
			(currentSpec.ResumeSessionID != idle.Session && currentSpec.ResumeSessionFile != idle.SessionFile) {
			logTesterSelection()
			t.Fatalf("production task used claim %s session %s, want the standing independent tester %s in %s", current.launch.Claim,
				current.launch.Session, idle.Token, idle.Session)
		}
	} else {
		if reused || current.launch.Session == idle.Session || currentSpec.ResumeSessionID != "" || currentSpec.ResumeSessionFile != "" {
			logTesterSelection()
			t.Fatalf("production task did not use a fresh tester after the prior candidate became unavailable: prior=%+v claim=%s session=%s",
				prior, current.launch.Claim, current.launch.Session)
		}
		t.Logf("the merge left the old tester unavailable: pass stands=%t independent inputs=%v launch retired=%t",
			prior.PassStands, prior.Independent, prior.Launches[0].Retired)
	}

	publish(finalized)
	finalized.ID++
	publish(finalized)
	requireNoAdditionalWorkerPrompt(t, current.shim, "replaying the finalized merge must leave the original production prompt in flight")
	snapshot := w.snapshot()
	attempts := 0
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey != production {
			continue
		}
		attempts++
		if attempt.ID != current.launch.Attempt || !attempt.Current || attempt.Definition.Type != "production" ||
			attempt.Definition.Role != "tester" || !slices.Equal(attempt.Inputs, []dispatch.WorkflowInput{{Attempt: input.launch.Attempt}}) || len(attempt.Launches) != 1 {
			t.Fatalf("wrong production attempt after finalized event replay: %+v", attempt)
		}
		launch := attempt.Launches[0]
		if launch.Number != current.launch.Launch || launch.Retired || !hasBoundLaunch(current) ||
			launch.Session != current.launch.Session || launch.Placement == nil || launch.Placement.Repository != repository ||
			launch.Placement.PullRequest != pull || launch.Placement.Revision != merge {
			t.Fatalf("production attempt is not bound to the observed prompt for pull %d at %s: %+v", pull, merge, launch)
		}
	}
	if attempts != 1 {
		t.Fatalf("the protected merge and its replay yielded %d production attempts, want one", attempts)
	}
	wantOld := 1
	if reused {
		wantOld = 2
	} else if calls := launchesOf(w.runtime, current.launch.Claim); len(calls) != 1 {
		t.Fatalf("production and its replay launched the new tester %d times, want once", len(calls))
	}
	if calls := launchesOf(w.runtime, old.launch.Claim); len(calls) != wantOld {
		t.Fatalf("production and its replay left %d launches of the old tester, want %d", len(calls), wantOld)
	}
}
