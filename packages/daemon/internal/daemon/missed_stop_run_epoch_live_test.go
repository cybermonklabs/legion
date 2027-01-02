//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const missedStopPlan = `:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change.
:::

:::plan_task{#hold role="tester"}
Test the main line.
:::
`

// TestAMissedStopEndsTheOriginalWriterBeforeOneReplacementTakesTheTask cuts the daemon off from
// Dispatch and the bus while a person moves the issue to backlog. There the webhook of a merged
// pull request reaches Dispatch, which records the merge, starts no attempt and keeps the stopped
// run's report historical. After the move back to todo and the reconnect, a connection held at the
// receipt of its first prompt is refused, the writer begins no write after the daemon's first read
// that shows the stop while its current write ends, the runtime stops the agent, the task stays
// closed while the writer lives, and only after both exit does one new attempt get its prompt and
// receipt; the architect started after the resume reads the merge's record under its own session.
func TestAMissedStopEndsTheOriginalWriterBeforeOneReplacementTakesTheTask(t *testing.T) {
	t.Parallel()
	paused := &missedStopPause{}
	m := newMissedStopWriterRig(t, claim.RoleImplementer, func(o *overrides) { o.beforeStartCut = paused.wait })
	branch := claim.IssueBranch(m.key)
	head := m.repo.Commit(t, branch, map[string]string{"change.txt": "change\n"}, "Implement the change")
	_, number, _ := m.openPull(branch, head)
	m.givePlan(missedStopPlan)

	work := m.takeTask("work", claim.RoleImplementer)
	work.agent.startTurn(work.prompt)
	hold := m.takeTask("hold", claim.RoleTester)
	old := m.holdReceipt(hold)
	original := m.procs.runsOf(work.agent.token)
	if len(original) != 1 {
		t.Fatalf("the work task has %d runs of its agent, want the one launch", len(original))
	}
	run := original[0]
	writer := m.procs.startWriter(run)
	writer.awaitWord(t, "end", time.Now())
	t.Logf("task %s, attempt %s, launch %d, agent %s (pid %d), writer pid %d; old connection of task %s attempt %s held at its last byte",
		work.prompt.TaskLaunch.Task, work.identity.Run, work.identity.Launch, run.loc.Claim, run.agent.cmd.Process.Pid,
		writer.cmd.Process.Pid, hold.prompt.TaskLaunch.Task, hold.identity.Run)

	paused.pause(hold.agent.token)
	holdClose := newMissedStopValve()
	aligned := newMissedStopValve()
	var checkOnce sync.Once
	m.link.holdAnswers(func(e missedStopExchange) {
		if e.method == http.MethodPost && strings.Contains(e.path, "/tasks/"+hold.prompt.TaskLaunch.Task+"/release/close") {
			holdClose.await()
		}
		if e.revealsStop(m.key) {
			checkOnce.Do(func() {
				writer.nextWord("start", time.Now(), 1500*time.Millisecond)
				aligned.open()
			})
		}
	})

	cut := m.disconnect()
	t.Cleanup(func() {
		if t.Failed() {
			m.explain(t, cut)
		}
	})
	m.move("backlog")
	backlog := m.bus.hold("backlog")
	merge := m.deliverMergedPull(branch, head, number)
	var finalized int64
	if !testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool {
		seq, found := m.protectedFinalization(merge)
		finalized = seq
		return found
	}) {
		t.Errorf("before the resume Dispatch holds no protected merge %s of #%d, want it recorded while the issue is stopped", merge.merge, number)
	}
	recorded, _ := missedStopFinalized(scratchEventsOf(t, m.dispatch.base, m.key), merge)
	if status := m.issueStatus(); status != "backlog" {
		t.Errorf("before the resume the issue is %q, want it still stopped in backlog", status)
	}
	if started := m.procs.launchesSince(cut); len(started) != 0 {
		t.Errorf("while stopped the runtime started %v, want no attempt's first turn", started)
	}
	for _, claimant := range m.claims {
		if n := len(claimant.prompts); n != 0 {
			t.Errorf("while stopped the %s of %s holds %d undelivered prompts, want none", claimant.role, claimant.issue, n)
		}
	}
	if attempts := missedStopAttempts(readTypedPlan(t, m.client, m.key), work.prompt.TaskLaunch.Task); len(attempts) != 1 || attempts[0] != work.identity.Run {
		t.Errorf("while stopped Dispatch holds attempts %v of the work task, want only %s", attempts, work.identity.Run)
	}
	if receipt, err := m.client.SubmitRunReport(t.Context(), m.key, work.identity.Run, report.Submission{
		Launch: work.identity.Launch, BindingID: work.identity.BindingID, Session: work.agent.session,
		Facts: report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}"},
	}); err == nil && receipt.Status != "historical" {
		t.Errorf("the stopped run's report was taken as %s work (%+v), want Dispatch to refuse it or keep it historical", receipt.Status, receipt)
	}
	if slot := typedPlanSlot(t, readTypedPlan(t, m.client, m.key), "work"); slot.CompletedWithoutCommit || slot.State == "done" {
		t.Errorf("the stopped run's session request changed the work task to %+v", slot)
	}
	t.Logf("while stopped Dispatch recorded the protected merge %s of #%d at sequence %d", merge.merge, number, finalized)

	m.move("todo")
	todo := m.bus.hold("todo")
	last := writer.words("start")
	restored := m.reconnect()
	aligned.await()
	var check missedStopExchange
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		var found bool
		check, found = m.link.firstRevealing(restored)
		return found
	}) {
		t.Fatalf("the daemon made no successful read that reveals the stop after the reconnect at %s", restored.Format(time.RFC3339Nano))
	}
	reached := m.awaitDaemonLog(t, "workflow: a stop reached an issue")
	if at, err := time.Parse(time.RFC3339Nano, reached["time"].(string)); err != nil || at.Before(check.at) {
		t.Errorf("the daemon applied the stop at %v, before the read at %s that revealed it (%v)", reached["time"], check.at.Format(time.RFC3339Nano), err)
	}
	status, body, sent := old.finish(t)
	if status != http.StatusConflict || !strings.Contains(string(body), "TASK_DELIVERY_STALE") ||
		!strings.Contains(string(body), "Dispatch could not confirm this task delivery for the claim's session") {
		t.Errorf("the old connection's receipt was answered %d %s, want 409 TASK_DELIVERY_STALE since Dispatch no longer confirms its launch", status, body)
	}
	var asked []missedStopExchange
	for _, e := range m.link.exchanges() {
		if e.checksLaunch(*hold.prompt.TaskLaunch) && !e.at.Before(sent) {
			asked = append(asked, e)
		}
	}
	if len(asked) != 1 || asked[0].status == http.StatusOK && missedStopEligible(asked[0].body) {
		var answers []string
		for _, e := range asked {
			answers = append(answers, strconv.Itoa(e.status)+" "+string(e.body))
		}
		t.Errorf("after the resume the daemon asked Dispatch about the old launch %+v %d times (%v), want one answer that does not make it eligible",
			*hold.prompt.TaskLaunch, len(asked), answers)
	}
	holdClose.open()
	paused.resume()
	m.bus.redeliver(backlog, todo)

	lastBefore := last[len(last)-1]
	if gap := restored.Sub(lastBefore.at); lastBefore.at.Before(cut) || gap > 1100*time.Millisecond {
		t.Errorf("the writer's last write before the reconnect started at %s, %s before it, want it writing through the disconnect up to the reconnect",
			lastBefore.at.Format(time.RFC3339Nano), gap)
	}
	idle := writer.awaitWord(t, "idle", check.at)
	var inProgress *missedStopTraceLine
	for _, start := range writer.words("start") {
		if start.at.After(check.at) {
			t.Errorf("the original job started write %d at %s, %s after the first successful read that revealed the stop at %s",
				start.n, start.at.Format(time.RFC3339Nano), start.at.Sub(check.at), check.at.Format(time.RFC3339Nano))
		}
		if !start.at.After(check.at) {
			inProgress = &start
		}
	}
	finished := false
	for _, end := range writer.words("end") {
		if inProgress != nil && end.n == inProgress.n && end.at.After(check.at) {
			finished = true
		}
	}
	if inProgress == nil || !finished {
		t.Errorf("the write in progress at the revealing read (%+v) did not finish after it, want it to end before the writer idles at %s",
			inProgress, idle.at.Format(time.RFC3339Nano))
	}
	stopped := missedStopFirstCall(m.procs, run, check.at)
	agentTerm := run.agent.awaitWord(t, "term", check.at)
	if stopped.method == "" || stopped.at.After(agentTerm.at) {
		t.Errorf("the launcher's stop of the original agent is %+v, want a Stop or Release of %s after the read and before its TERM at %s",
			stopped, run.loc.Claim, agentTerm.at.Format(time.RFC3339Nano))
	}
	agentExit := run.agent.awaitWord(t, "exit", check.at)

	handedOver := func(entry map[string]any) bool {
		return entry["task"] == work.prompt.TaskLaunch.Task && strings.Contains(entry["why"].(string), "no observed end")
	}
	for heldUntil := time.Now().Add(3 * time.Second); time.Now().Before(heldUntil); time.Sleep(200 * time.Millisecond) {
		attempts := missedStopAttempts(readTypedPlan(t, m.client, m.key), work.prompt.TaskLaunch.Task)
		if !writer.alive() || missedStopStartsAfter(writer, check.at) != 0 || len(m.procs.runsOf(work.agent.token)) != 1 || len(attempts) != 1 {
			t.Errorf("while the original writer was held the writer alive=%t, its writes after the read %d, the work task's runs %v and attempts %v; want it alive and idle, one attempt and no replacement",
				writer.alive(), missedStopStartsAfter(writer, check.at), missedStopRunTimes(m.procs.runsOf(work.agent.token)), attempts)
			break
		}
	}
	handoff := m.daemonLogged("task release: the stopped task stays closed", handedOver)
	if len(handoff) == 0 {
		t.Errorf("while the original writer was held the daemon logged no try to hand %s over that waits for the launch's end", work.prompt.TaskLaunch.Task)
	} else {
		t.Logf("the daemon tried the handoff of %s while the writer lived: %v", work.prompt.TaskLaunch.Task, handoff[0]["why"])
	}
	writer.release()
	var writerExit time.Time
	testwait.Eventually(t, "the original writer to exit", func() bool {
		at, exited := writer.exitedAt()
		writerExit = at
		return exited
	})

	m.endedAgents()
	next, notices := m.takeRelaunchedTask("work", claim.RoleImplementer)
	if next.prompt.TaskLaunch.Task != work.prompt.TaskLaunch.Task || next.identity.Run == work.identity.Run {
		t.Errorf("the replacement works on %+v, want a new attempt of task %s besides %s", *next.prompt.TaskLaunch, work.prompt.TaskLaunch.Task, work.identity.Run)
	}
	for _, notice := range notices {
		if strings.Contains(notice.Message, "Work on task ") {
			t.Errorf("before its task the replacement was told %q with no task launch, want only the daemon's own notice of what ended", notice.Message)
		}
	}
	runs := m.procs.runsOf(work.agent.token)
	if len(runs) != 2 || runs[1].at.Before(writerExit) || runs[1].at.Before(agentExit.at) {
		t.Errorf("the work task's agent has runs %v after the writer exited at %s and the agent at %s, want one replacement after both",
			missedStopRunTimes(runs), writerExit.Format(time.RFC3339Nano), agentExit.at.Format(time.RFC3339Nano))
	}
	confirmed, answer, _ := m.holdReceipt(next).finish(t)
	if confirmed != http.StatusOK || !strings.Contains(string(answer), next.prompt.DeliveryID) {
		t.Errorf("the replacement's first-work receipt was answered %d %s, want 200 for delivery %s", confirmed, answer, next.prompt.DeliveryID)
	}
	if !missedStopStays(time.Second, func() bool {
		return len(next.agent.prompts) == 0 && len(m.procs.runsOf(work.agent.token)) == 2 &&
			len(missedStopAttempts(readTypedPlan(t, m.client, m.key), work.prompt.TaskLaunch.Task)) == 2
	}) {
		t.Errorf("after its receipt the replacement holds %d more prompts, the work task %v runs and attempts %v; want its work once, of one new attempt",
			len(next.agent.prompts), missedStopRunTimes(m.procs.runsOf(work.agent.token)),
			missedStopAttempts(readTypedPlan(t, m.client, m.key), work.prompt.TaskLaunch.Task))
	}
	if seq, kept := m.protectedFinalization(merge); !kept || seq != finalized {
		t.Errorf("after the replacement Dispatch holds the protected merge %s of #%d %t at sequence %d, want it kept at %d", merge.merge, number, kept, seq, finalized)
	}
	architect, started := m.architectStartedAfter(t, restored)
	read := m.readAs(t, architect.session)
	status, raw := read("/api/v2/issues/" + m.key + "/events?limit=200")
	var record struct {
		Items []scratchEvent `json:"items"`
	}
	var held scratchEvent
	var found bool
	if err := json.Unmarshal(raw, &record); status == http.StatusOK && err == nil {
		held, found = missedStopFinalized(record.Items, merge)
	}
	if !found || held.ID != recorded.ID || held.Seq != finalized {
		t.Errorf("the architect started at %s reads as session %s the protected merge %s of #%d in event %d at sequence %d (found %t, HTTP %d); want event %d at sequence %d, recorded while the issue was stopped",
			started.Format(time.RFC3339Nano), architect.session, merge.merge, number, held.ID, held.Seq, found, status, recorded.ID, finalized)
	}
	status, raw = read("/api/v2/issues/" + m.key + "/pull-requests")
	type creditedPull struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
		State  string `json:"state"`
	}
	var credited struct {
		Items []creditedPull `json:"items"`
	}
	if err := json.Unmarshal(raw, &credited); status != http.StatusOK || err != nil ||
		!slices.Contains(credited.Items, creditedPull{Repo: liveRepo, Number: number, State: "merged"}) {
		t.Errorf("the architect started at %s reads as session %s the issue's pull requests %d %s, want #%d merged", started.Format(time.RFC3339Nano), architect.session, status, raw, number)
	}
	status, raw = read("/api/v2/issues/" + m.key + "/workflow")
	var snapshot dispatch.WorkflowSnapshot
	_ = json.Unmarshal(raw, &snapshot)
	_, listed := m.retainedMerge(snapshot, merge)
	t.Logf("read at %s revealed the stop; last write started %s before it; the writer idled at %s and exited at %s; the replacement attempt %s started at %s; the architect started at %s as session %s reads the merge in event %d at sequence %d, and its workflow read (HTTP %d) lists it %t among %d pull requests",
		check.at.Format(time.RFC3339Nano), check.at.Sub(inProgress.at), idle.at.Format(time.RFC3339Nano),
		writerExit.Format(time.RFC3339Nano), next.identity.Run, runs[len(runs)-1].at.Format(time.RFC3339Nano),
		started.Format(time.RFC3339Nano), architect.session, held.ID, held.Seq, status, listed, len(snapshot.PullRequests))
}

const missedStopPodPlan = `:::plan_task{#work role="implementer" workspace="worktree"}
Implement the change.
:::
`

// TestALauncherCutOffFromTheDaemonHoldsTheReplacementUntilTheAgentAndItsWriterEnd runs the work
// agent and its writer under the product's launcher process, which reaches the daemon's worker
// stream through a link the test can cut, while the daemon keeps Dispatch and the bus. With the link
// cut a person moves the issue to backlog: the daemon sees the stop, its stop cannot reach the
// launcher, and the writer goes on for more than ten seconds. Still cut off, the person moves the
// issue back to todo: the old launch's task request is refused, its report stays out of current
// work, and no run of the task starts. When the link returns the launcher sends TERM to the agent
// within a second and the writer starts no later write. The link drops again at once; while the
// daemon cannot see the agent end, the task stays closed and no second run starts. The agent then
// exits while the launcher cannot list what it left, so the writer lives on alone with the task still
// closed. Only after the writer exits too, and the launcher has told the daemon that nothing of the
// run is left, does one new attempt of the task get its prompt, and no second run of the task began
// before both processes ended.
func TestALauncherCutOffFromTheDaemonHoldsTheReplacementUntilTheAgentAndItsWriterEnd(t *testing.T) {
	t.Parallel()
	m := newMissedStopPodRig(t, claim.RoleImplementer)
	m.givePlan(missedStopPodPlan)
	work := m.takeTask("work", claim.RoleImplementer)
	m.pod.tie(m.claims)
	work.agent.startTurn(work.prompt)
	token := work.agent.token
	original := m.pod.runsOf(token)
	if len(original) != 1 {
		t.Fatalf("the work task has %d runs of its agent, want the one launch", len(original))
	}
	run := original[0]
	writer := m.pod.startWriter(t, run)
	writer.awaitWord(t, "end", time.Now())

	cut := m.pod.cut()
	t.Cleanup(func() {
		if t.Failed() {
			m.explain(t, cut)
		}
	})
	m.move("backlog")
	reached := m.awaitDaemonLog(t, "workflow: a stop reached an issue")
	seen, err := time.Parse(time.RFC3339Nano, reached["time"].(string))
	if err != nil {
		t.Fatal(err)
	}
	quiet := func() bool {
		return writer.alive() && len(m.pod.runsOf(token)) == 1 && len(run.agent.words("term")) == 0 && len(m.pod.launchesOf(token, cut)) == 0
	}
	if !missedStopStays(time.Until(seen.Add(10500*time.Millisecond)), quiet) {
		t.Errorf("while the launcher link was cut the writer alive=%t, the work task's runs %v, the agent's TERM lines %d, launches %v; want the writer on, no stop reaching the agent and no launch",
			writer.alive(), m.pod.runTimes(token), len(run.agent.words("term")), m.pod.launchesOf(token, cut))
	}
	if n := missedStopStartsAfter(writer, seen); n < 10 {
		t.Errorf("the writer started %d writes in the ten seconds after the daemon saw the stop at %s, want at least ten", n, seen.Format(time.RFC3339Nano))
	}
	if tried := m.pod.stopsAsked(run.loc, seen); tried == 0 {
		t.Errorf("after it saw the stop the daemon asked the cut-off launcher to stop %s 0 times, want its stop tried", run.loc.Claim)
	}

	m.move("todo")
	status, body, _ := m.holdReceipt(work).finish(t)
	if status == http.StatusOK {
		t.Errorf("after the resume the old launch's request for its task was answered %d %s, want it refused", status, body)
	}
	if receipt, err := m.client.SubmitRunReport(t.Context(), m.key, work.identity.Run, report.Submission{
		Launch: work.identity.Launch, BindingID: work.identity.BindingID, Session: work.agent.session,
		Facts: report.Facts{Summary: "Implemented the change.", Body: "{}"},
	}); err == nil && receipt.Status != "historical" {
		t.Errorf("after the resume the old launch's report was taken as %s work (%+v), want Dispatch to refuse it or keep it historical", receipt.Status, receipt)
	}
	if !missedStopStays(time.Second, func() bool { return quiet() && len(work.agent.prompts) == 0 }) {
		t.Errorf("after the resume with the launcher link cut the writer alive=%t, the work task's runs %v, launches %v, prompts to the old agent %d; want the writer on, no launch and no prompt",
			writer.alive(), m.pod.runTimes(token), m.pod.launchesOf(token, cut), len(work.agent.prompts))
	}

	restored := m.pod.restore()
	agentTerm, stopped := run.agent.nextWord("term", restored, 5*time.Second)
	if !stopped {
		t.Fatalf("5s after the launcher link returned no stop reached the original agent of %s, which is alive=%t with its writer alive=%t",
			run.loc.Claim, run.agent.alive(), writer.alive())
	}
	dropped := m.pod.cut()
	if late := agentTerm.at.Sub(restored); late > time.Second {
		t.Errorf("the launcher stopped the original agent %s after the launcher link returned at %s, want it within 1s", late, restored.Format(time.RFC3339Nano))
	}
	writerTerm := writer.awaitWord(t, "term", restored)
	idle := writer.awaitWord(t, "idle", restored)
	if n := missedStopStartsAfter(writer, agentTerm.at); n != 0 {
		t.Errorf("the writer started %d writes after the stop at %s, want none", n, agentTerm.at.Format(time.RFC3339Nano))
	}
	task := work.prompt.TaskLaunch.Task
	if !missedStopStays(1200*time.Millisecond, func() bool {
		return run.agent.alive() && writer.alive() && len(m.pod.runsOf(token)) == 1 && len(missedStopReopens(m.link, task, cut)) == 0
	}) {
		t.Errorf("while the launcher link was down again after the stop the agent alive=%t, the writer alive=%t, the work task's runs %v and its reopens %v; want both alive, no reopen and no replacement",
			run.agent.alive(), writer.alive(), m.pod.runTimes(token), missedStopStamps(missedStopReopens(m.link, task, cut)))
	}
	m.pod.restore()

	sees := m.pod.blind(t)
	run.agent.release()
	agentExit := run.agent.awaitWord(t, "exit", agentTerm.at)
	agentEnd := run.agentEnd.await(t)
	if !missedStopStays(1500*time.Millisecond, func() bool {
		return writer.alive() && len(m.pod.runsOf(token)) == 1 && missedStopStartsAfter(writer, agentTerm.at) == 0 &&
			len(missedStopReopens(m.link, task, cut)) == 0
	}) {
		t.Errorf("after the agent exited the writer alive=%t, its writes after the stop %d, the work task's runs %v and its reopens %v; want the writer alone, idle, no reopen and no replacement",
			writer.alive(), missedStopStartsAfter(writer, agentTerm.at), m.pod.runTimes(token), missedStopStamps(missedStopReopens(m.link, task, cut)))
	}
	writer.release()
	writerEnd := run.writerEnd.await(t)
	var writerExit time.Time
	testwait.Eventually(t, "the original writer to exit", func() bool {
		at, exited := writer.exitedAt()
		writerExit = at
		return exited
	})
	sees()
	for _, reopened := range missedStopReopens(m.link, task, cut) {
		if reopened.Before(writerExit) || reopened.Before(agentExit.at) {
			t.Errorf("the daemon reopened task %s at %s, before the agent exited at %s and the writer at %s",
				task, reopened.Format(time.RFC3339Nano), agentExit.at.Format(time.RFC3339Nano), writerExit.Format(time.RFC3339Nano))
		}
	}

	m.endedAgents()
	next, _ := m.takeRelaunchedTask("work", claim.RoleImplementer)
	if next.prompt.TaskLaunch.Task != work.prompt.TaskLaunch.Task || next.identity.Run == work.identity.Run {
		t.Errorf("the replacement works on %+v, want a new attempt of task %s besides %s", *next.prompt.TaskLaunch, work.prompt.TaskLaunch.Task, work.identity.Run)
	}
	runs := m.pod.runsOf(token)
	for _, later := range runs[1:] {
		if later.at.Before(agentEnd) || later.at.Before(writerEnd) {
			t.Errorf("the daemon started a second run of task %s (%s at %s) while the original agent (ended %s) or its writer (ended %s) still lived",
				task, later.method, later.at.Format(time.RFC3339Nano), agentEnd.Format(time.RFC3339Nano), writerEnd.Format(time.RFC3339Nano))
		}
	}
	if len(runs) != 2 || runs[1].at.Before(writerExit) || runs[1].at.Before(agentExit.at) {
		t.Errorf("the work task's agent has runs %v after the agent exited at %s and the writer at %s, want one replacement after both",
			m.pod.runTimes(token), agentExit.at.Format(time.RFC3339Nano), writerExit.Format(time.RFC3339Nano))
	}
	confirmed, answer, _ := m.holdReceipt(next).finish(t)
	if confirmed != http.StatusOK || !strings.Contains(string(answer), next.prompt.DeliveryID) {
		t.Errorf("the replacement's request for its task was answered %d %s, want 200 for delivery %s", confirmed, answer, next.prompt.DeliveryID)
	}
	if !missedStopStays(time.Second, func() bool { return len(m.pod.runsOf(token)) == 2 }) {
		t.Errorf("the work task's agent has runs %v, want the one replacement", m.pod.runTimes(token))
	}
	t.Logf("the daemon saw the stop at %s; the link returned at %s and the launcher (pid %d) sent TERM to the agent (pid %d) %s later (writer TERM at %s, idle at %s); the link dropped again at %s; the agent ended at %s and the writer (pid %d) at %s while the launcher could not list processes; the replacement %s started at %s",
		seen.Format(time.RFC3339Nano), restored.Format(time.RFC3339Nano), m.pod.launcherPid(), run.agentEnd.pidOf(), agentTerm.at.Sub(restored),
		writerTerm.at.Format(time.RFC3339Nano), idle.at.Format(time.RFC3339Nano), dropped.Format(time.RFC3339Nano), agentEnd.Format(time.RFC3339Nano),
		run.writerEnd.pidOf(), writerEnd.Format(time.RFC3339Nano), next.identity.Run, runs[len(runs)-1].at.Format(time.RFC3339Nano))
}

type missedStopPause struct {
	mu    sync.Mutex
	token claim.Token
	gate  chan struct{}
}

func (p *missedStopPause) pause(token claim.Token) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.token, p.gate = token, make(chan struct{})
}

func (p *missedStopPause) resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate != nil {
		close(p.gate)
		p.gate = nil
	}
}

func (p *missedStopPause) wait(ctx context.Context, request supervise.RequestEnd) {
	p.mu.Lock()
	gate := p.gate
	held := request.Claim == p.token
	p.mu.Unlock()
	if held && gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
}

type missedStopValve struct {
	once sync.Once
	ch   chan struct{}
}

func newMissedStopValve() *missedStopValve { return &missedStopValve{ch: make(chan struct{})} }

func (v *missedStopValve) open() { v.once.Do(func() { close(v.ch) }) }

func (v *missedStopValve) await() { <-v.ch }

func missedStopAttempts(snapshot dispatch.WorkflowSnapshot, task string) []string {
	var ids []string
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey == task {
			ids = append(ids, attempt.ID)
		}
	}
	return ids
}

func missedStopEligible(body []byte) bool {
	var answer report.TaskLaunchEligibility
	return json.Unmarshal(body, &answer) == nil && answer.Eligible
}

func missedStopFirstCall(p *missedStopRuntime, run *missedStopRun, after time.Time) missedStopCall {
	var first missedStopCall
	for _, call := range append(p.callsOf("Release", run.loc), p.callsOf("Stop", run.loc)...) {
		if !call.refused && call.at.After(after) && (first.method == "" || call.at.Before(first.at)) {
			first = call
		}
	}
	return first
}

func missedStopStamps(times []time.Time) []string {
	var stamps []string
	for _, at := range times {
		stamps = append(stamps, at.Format(time.RFC3339Nano))
	}
	return stamps
}

func missedStopReopens(l *missedStopLink, task string, after time.Time) []time.Time {
	var reopened []time.Time
	for _, e := range l.exchanges() {
		if e.method == http.MethodPost && strings.Contains(e.path, "/tasks/"+task+"/release/open") && e.at.After(after) {
			reopened = append(reopened, e.at)
		}
	}
	return reopened
}

func missedStopStartsAfter(process *missedStopProcess, after time.Time) int {
	n := 0
	for _, start := range process.words("start") {
		if start.at.After(after) {
			n++
		}
	}
	return n
}

func missedStopRunTimes(runs []*missedStopRun) []string {
	var times []string
	for _, run := range runs {
		times = append(times, run.method+"@"+run.at.Format(time.RFC3339Nano))
	}
	return times
}

func missedStopStays(span time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(span)
	for time.Now().Before(deadline) {
		if !condition() {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return condition()
}
