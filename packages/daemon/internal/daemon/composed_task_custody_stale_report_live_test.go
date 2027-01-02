//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestComposedTaskCustodyStaleReportLive proves, on real Dispatch with two project daemons whose runtimes
// start real processes, that after a team released a task and another team took it and its worker reported
// the result at a commit, a report of the released launch at that same commit, sent with the released
// worker's own session credential, is kept as history: the current result, the holder and the custody of the
// task stay as the new holder's report left them.
//
//nolint:paralleltest // The case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyStaleReportLive(t *testing.T) {
	liveCustodySelected(t)
	c := newLiveCustodyRig(t, "custody-stale-report")
	source, open := c.openTask("Original task whose released launch reports late")
	taken := testwait.Receive(t, "the first team's take", c.daemonTake(c.first, source.Key, open.Key))
	if taken.status/100 != 2 || taken.taken.Attempt == "" {
		t.Fatalf("stale-report: the first team's take of %s answered HTTP %d %s (%v), want its grant", open.Key, taken.status, taken.body, taken.err)
	}
	former := taken.taken.Attempt
	first := c.requireOneStart("stale-report: the first team", c.first, c.second, source.Key, former, 0)
	formerWorker, oldLaunch := c.connectTaskWorker("stale-report: the first team", c.first, source.Key, former, first)

	release := uuid.NewString()
	taskPath := "/api/v2/issues/" + source.Key + "/tasks/" + url.PathEscape(open.Key)
	if status, answer, _ := c.send(c.clients[c.first.rig], "release-close", http.MethodPost, taskPath+"/release/close", "",
		dispatch.TaskReleaseClose{TeamRun: c.first.run, Attempt: former, ReleaseID: release}); status/100 != 2 {
		t.Fatalf("stale-report: the first team's close of %s answered HTTP %d %s, want it closed", open.Key, status, answer)
	}
	c.settle("stale-report: after the close", source.Key)
	testwait.WithinPolling(t, liveCustodyStartBound, testwait.Poll, "the first team's daemon to end the released launch", func() bool {
		state, _ := c.custody(source.Key, open.Key).attemptOf(former)
		return len(state.Launches) == 1 && state.Launches[0].ScopeEnded
	})
	ended := []dispatch.TaskLaunchEnd{{Attempt: former, Number: uint64(oldLaunch.Number), BindingID: oldLaunch.BindingID}}
	if status, answer, _ := c.send(c.clients[c.first.rig], "release-open", http.MethodPost, taskPath+"/release/open", uuid.NewString(),
		dispatch.TaskReleaseOpen{TeamRun: c.first.run, ReleaseID: release, Ended: ended}); status/100 != 2 {
		t.Fatalf("stale-report: the first team's release of %s answered HTTP %d %s, want it open", open.Key, status, answer)
	}
	next := testwait.Receive(t, "the other team's take", c.daemonTake(c.second, source.Key, open.Key))
	if next.status/100 != 2 || next.taken.Attempt == "" {
		t.Fatalf("stale-report: the other team's take of %s answered HTTP %d %s (%v), want its grant", open.Key, next.status, next.body, next.err)
	}
	holder := next.taken.Attempt
	second := c.requireOneStart("stale-report: the other team", c.second, c.first, source.Key, holder, 0)
	holderWorker, _ := c.connectTaskWorker("stale-report: the other team", c.second, source.Key, holder, second)
	if retired, _ := c.custody(source.Key, open.Key).attemptOf(former); len(retired.Launches) != 1 || !retired.Launches[0].Retired {
		t.Fatalf("stale-report: the released launch of %s is not retired before its report: %+v", former, retired)
	}

	head := c.gitHome.Commit(t, "stale-report", map[string]string{"work.txt": "result\n"}, "Produce the task's result")
	accepted := c.report(holderWorker, report.Facts{Summary: "Result of the new holder", Commit: head, Body: `{}`})
	c.settle("stale-report: after the new holder's report", source.Key)
	before := c.results(source.Key, open.Key, former, holder)
	if before.Holder != holder || before.Attempts[holder].Accepted != accepted.ID || before.Attempts[former].Accepted != "" {
		t.Fatalf("stale-report: the current result of %s is %+v, want the new holder %s with its report %s", open.Key, before, holder, accepted.ID)
	}

	stale := c.workerReport(formerWorker, report.Facts{Summary: "Report of the released launch", Commit: head, Body: `{}`})
	after := c.results(source.Key, open.Key, former, holder)
	if now, was := after.current(), before.current(); now != was {
		t.Fatalf("stale-report: the stale report of launch %d of %s changed the current holder or its result: before %+v, after %+v", oldLaunch.Number, former, was, now)
	}
	if stale.Status != report.Historical || !stale.ForLaunch(source.Key, former, uint64(oldLaunch.Number), formerWorker.start.Session) {
		t.Fatalf("stale-report: Dispatch answered the stale report of launch %d of %s at %s with status %s (%+v), want it kept as history", oldLaunch.Number, former, head, stale.Status, stale)
	}
	if now, was := after.Attempts[former], before.Attempts[former]; now != was {
		t.Fatalf("stale-report: the stale report of launch %d of %s changed the result of its retired attempt: before %+v, after %+v", oldLaunch.Number, former, was, now)
	}
	if final := c.custody(source.Key, open.Key); final.Attempt != holder || final.Closed {
		t.Fatalf("stale-report: the stale report of %s left %s as %+v, want the new holder %s", former, open.Key, final, holder)
	}
	t.Logf("Dispatch kept the stale report %s of %s as %s; the current result stays the report %s of the new holder %s",
		stale.ID, former, stale.Status, accepted.ID, holder)
}

func (c *liveCustodyRig) connectTaskWorker(stage string, team composedTeam, issue, attempt string, started liveCustodyExec) (composedWorker, liveCustodyLaunch) {
	c.t.Helper()
	worker := c.workerFor(team.rig, issue, started.Role, started.Task)
	if worker.start.Attempt != attempt || worker.start.Claim != started.Claim {
		c.t.Fatalf("%s: the worker of %s received %+v, want attempt %s under %s", stage, team.issue, worker.start, attempt, started.Claim)
	}
	held, _ := c.custody(issue, started.Task).attemptOf(attempt)
	launch, ok := held.launch(int64(worker.start.Launch))
	if !ok || launch.Session != worker.start.Session || launch.BindingID != worker.start.BindingID {
		c.t.Fatalf("%s: Dispatch holds the launches %+v of %s, want launch %d with the worker session %s", stage, held, attempt, worker.start.Launch, worker.start.Session)
	}
	return worker, launch
}

func (c *liveCustodyRig) workerReport(w composedWorker, facts report.Facts) report.Receipt {
	c.t.Helper()
	transport, err := composedRoleTransport(c.broker.URL, w.role.session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: w.role.subject, cipherclient.KeyDirVar: w.role.keyDir,
	}))
	if err != nil {
		c.t.Fatal(err)
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	write := report.Submission{Launch: w.start.Launch, BindingID: w.start.BindingID, Facts: facts}
	status, answer, _ := c.send(client, "report-"+w.start.Attempt, http.MethodPut,
		"/api/v2/issues/"+w.start.Issue+"/runs/"+w.start.Attempt+"/reports", uuid.NewString(), write)
	var receipt report.Receipt
	if err := json.Unmarshal(answer, &receipt); status != http.StatusOK || err != nil || receipt.ID == "" {
		c.t.Fatalf("Dispatch answered the report of launch %d of %s by session %s with HTTP %d %s (%v), want a receipt",
			w.start.Launch, w.start.Attempt, w.start.Session, status, answer, err)
	}
	c.t.Logf("Dispatch answered the report of launch %d of %s by session %s with HTTP %d %s", w.start.Launch, w.start.Attempt, w.start.Session, status, answer)
	return receipt
}

type liveCustodyResult struct {
	Holder, TeamRun string
	Attempts        map[string]liveCustodyAttemptResult
}

type liveCustodyCurrent struct {
	Holder, TeamRun string
	Result          liveCustodyAttemptResult
}

func (r liveCustodyResult) current() liveCustodyCurrent {
	return liveCustodyCurrent{Holder: r.Holder, TeamRun: r.TeamRun, Result: r.Attempts[r.Holder]}
}

type liveCustodyAttemptResult struct {
	Accepted   string
	Decision   string
	Current    bool
	PassStands bool
	Delivered  bool
}

func (c *liveCustodyRig) results(issue, task string, attempts ...string) liveCustodyResult {
	c.t.Helper()
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal(c.call("results", http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK), &snapshot); err != nil {
		c.t.Fatal(err)
	}
	result := liveCustodyResult{Attempts: map[string]liveCustodyAttemptResult{}}
	for _, slot := range snapshot.Tasks {
		if slot.Key == task {
			result.Holder, result.TeamRun = slot.Attempt, slot.TeamRun
		}
	}
	for _, id := range attempts {
		a, ok := taskAttemptOf(snapshot, id)
		if !ok {
			c.t.Fatalf("the workflow of %s lost attempt %s", issue, id)
		}
		held := liveCustodyAttemptResult{Decision: a.Decision, Current: a.Current, PassStands: a.PassStands, Delivered: a.Delivered}
		if a.Report != nil && a.Report.Status == report.Accepted {
			held.Accepted = a.Report.ID
		}
		result.Attempts[id] = held
	}
	return result
}
