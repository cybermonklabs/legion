//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The existing composed rig owns its isolated services and evidence directory.
func TestComposedFoldStopsLocalWorkAndKeepsOriginalOutsideAttempts(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "r36-fold-outside")
	f.sourceApp(f.other)
	f.home.boot()
	f.other.boot()
	parent := f.team(f.home, "Parent with its own architect")
	executing := f.team(f.other, "The outside team continues its own work")
	child := f.issue(f.home, "One child with local work and two outside grants", "backlog", parent.issue)
	f.home.approve(child.PrimaryArtifactID)
	f.ownerPlan("r36-child-plan", child.Key, f.document(child.Key, "local", "outside-report", "outside-stop"), 1,
		composedOutsideTask("local"), composedOutsideTask("outside-report"), composedOutsideTask("outside-stop"))
	take := func(id string, excluding ...claim.Token) composedWorker {
		t.Helper()
		slot := f.workflow("before-take-"+id, child.Key).slot(t, id)
		if !slot.Ready || slot.Attempt != "" {
			t.Fatalf("%s was not available to the outside team: %+v", id, slot)
		}
		grant := f.requireDaemonTaskTake("real-take-"+id, executing, child.Key, slot)
		worker := f.worker(f.other, child.Key, claim.RoleImplementer, excluding...)
		if worker.start.Attempt != grant.Attempt || worker.start.Task != slot.Key || worker.start.TeamIssue != executing.issue {
			t.Fatalf("real %s worker started in a different grant: %+v / %+v", id, grant, worker.start)
		}
		return worker
	}
	reporter := take("outside-report")
	stopped := take("outside-stop", reporter.start.Claim)
	f.admitPlannedChild(f.home, child)
	local := f.worker(f.home, child.Key, claim.RoleImplementer)
	if local.start.TeamIssue != child.Key || local.start.Task != f.workflow("local-taken", child.Key).slot(t, "local").Key {
		t.Fatalf("the local worker does not belong to the same source child: %+v", local.start)
	}
	f.home.setStatus(child.Key, "testing")
	before := r36FoldSnapshot(f, "before-fold", child.Key)
	_, localAttempt := r36FoldCustody(t, before, local)
	reportSlot, reportAttempt := r36FoldCustody(t, before, reporter)
	stopSlot, stopAttempt := r36FoldCustody(t, before, stopped)
	localLaunch := r36FoldLaunch(f, f.home, local, localAttempt.TeamRun)
	reportLaunch := r36FoldLaunch(f, f.other, reporter, executing.run)
	stopLaunch := r36FoldLaunch(f, f.other, stopped, executing.run)
	for i, launch := range []store.SavedTaskLaunch{localLaunch, reportLaunch, stopLaunch} {
		worker := []composedWorker{local, reporter, stopped}[i]
		if !r36FoldWorkerAlive(t, worker) || launch.EndedAt != nil || launch.BindingID == "" || launch.ProcessLocator == nil ||
			launch.Session != worker.start.Session || launch.ProcessGeneration != worker.start.Generation {
			t.Fatalf("the original worker lacks a live confirmed process: %+v / %+v", worker.start, launch)
		}
	}
	t.Logf("R36_BOTH_SCOPES_LIVE child=%s local_attempt=%s local_pid=%d outside_attempt=%s outside_pid=%d outside_binding=%s other_attempt=%s other_pid=%d",
		child.Key, local.start.Attempt, local.start.PID, reporter.start.Attempt, reporter.start.PID, reportLaunch.BindingID, stopped.start.Attempt, stopped.start.PID)

	parentClient, parentSession := f.architectClient(parent)
	losingClient, _ := f.architectClient(executing)
	path := "/api/v2/issues/" + child.Key
	fold := func(sequence int64) map[string]any {
		return map[string]any{"status": "done", "folded_into": parent.issue,
			"fold_reason": "The parent carries remaining local work.", "expected_sequence": sequence}
	}
	f.callWith(losingClient, "fold-denied-outside-architect", http.MethodPatch, path, fold(before.Revision), http.StatusForbidden)
	f.callWith(parentClient, "fold-denied-stale-child-revision", http.MethodPatch, path, fold(before.Revision-1), http.StatusConflict)
	if after := r36FoldSnapshot(f, "refused-folds-preserve-source", child.Key); after.Revision != before.Revision || !after.Open {
		t.Fatalf("a refused fold changed the child: %+v", after)
	}
	mark := f.proxy.count()
	launchCount := len(f.workerRuntimes[f.other].launchesFor(child.Key))
	f.callWith(parentClient, "real-parent-fold", http.MethodPatch, path, fold(before.Revision), http.StatusOK)
	folded := r36FoldSnapshot(f, "committed-cancelled-child", child.Key)
	if folded.Open || folded.Status != "done" || folded.Revision <= before.Revision {
		t.Fatalf("the real fold did not close the original child: %+v", folded)
	}
	var closeMark struct {
		State       string `json:"state"`
		Disposition string `json:"disposition"`
		FoldedInto  string `json:"folded_into"`
		Sequence    int64  `json:"close_sequence"`
	}
	body := f.call("committed-close-mark", http.MethodGet, path+"/close", nil, http.StatusOK)
	if err := json.Unmarshal(body, &closeMark); err != nil || closeMark.State != "closed" ||
		closeMark.Disposition != "cancelled" || closeMark.FoldedInto != parent.issue ||
		closeMark.Sequence <= before.Revision || closeMark.Sequence > folded.Revision {
		t.Fatalf("read the actual cancelled fold to %s: %s (%v)", parent.issue, body, err)
	}
	t.Logf("R36_REAL_FOLD child=%s parent=%s architect=%s old_seq=%d closed_seq=%d", child.Key, parent.issue, parentSession, before.Revision, folded.Revision)

	// The local process end is a positive control for actual delivery of the close.
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the original local child process and its launch to end", func() bool {
		row := r36FoldLaunch(f, f.home, local, localAttempt.TeamRun)
		return row.EndedAt != nil && row.BindingID == localLaunch.BindingID && !r36FoldWorkerAlive(t, local)
	})
	t.Logf("R36_LOCAL_SCOPE_ENDED attempt=%s binding=%s pid=%d", local.start.Attempt, localLaunch.BindingID, local.start.PID)
	if f.home.issue(parent.issue).Status == "done" {
		t.Fatal("folding the child closed its parent")
	}

	// Score an actual outside process end if the revoked selector has reached the outside daemon.
	if slots := r36FoldSnapshot(f, "after-local-scope-stopped", child.Key); r36FoldSlot(t, slots, reportSlot.Key).ReleaseRequired || !r36FoldWorkerAlive(t, reporter) {
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the outside regression to reach the original process scope", func() bool {
			row := r36FoldLaunch(f, f.other, reporter, executing.run)
			return row.EndedAt != nil && row.BindingID == reportLaunch.BindingID && !r36FoldWorkerAlive(t, reporter)
		})
		t.Fatalf("R36_OUTSIDE_PROCESS_WRONGLY_STOPPED child=%s executing_issue=%s original_attempt=%s binding=%s pid=%d",
			child.Key, executing.issue, reporter.start.Attempt, reportLaunch.BindingID, reporter.start.PID)
	}
	r36FoldRetained(f, reporter, reportSlot, reportAttempt, reportLaunch, launchCount, mark)
	r36FoldRetained(f, stopped, stopSlot, stopAttempt, stopLaunch, launchCount, mark)

	oldDaemon := f.other.d
	oldDaemon.stop()
	rebindHeldPorts(t, &f.other.cfg)
	restartMark := f.proxy.count()
	f.other.boot()
	if f.other.d == oldDaemon {
		t.Fatal("the executing daemon was not restarted")
	}
	roster := "/api/v2/projects/" + f.other.cfg.Project + "/outside-task-grants"
	var executingToken string
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the restarted executing daemon to rediscover its grant and read the folded source", func() bool {
		calls := f.proxy.landedSince(restartMark)
		for _, call := range calls {
			if call.Method == http.MethodGet && call.Route == roster && call.Status == http.StatusOK && call.Token != "" &&
				slices.ContainsFunc(calls, func(read proxyRecord) bool {
					return read.Method == http.MethodGet && read.Route == path+"/workflow" && read.Status == http.StatusOK &&
						read.Token == call.Token && !read.At.Before(call.At)
				}) {
				executingToken = call.Token
				return true
			}
		}
		return false
	})
	r36FoldAcknowledgeAfterRestart(f, path, folded, executingToken)
	r36FoldRetained(f, reporter, reportSlot, reportAttempt, reportLaunch, launchCount, mark)
	r36FoldRetained(f, stopped, stopSlot, stopAttempt, stopLaunch, launchCount, mark)
	t.Logf("R36_ORIGINAL_SCOPES_AFTER_RESTART attempt=%s binding=%s session=%s pid=%d other_attempt=%s other_pid=%d",
		reporter.start.Attempt, reportLaunch.BindingID, reporter.start.Session, reporter.start.PID, stopped.start.Attempt, stopped.start.PID)

	// A real signed report goes to the source while the child is still cancelled.
	head := f.gitHome.Commit(t, "r36-fold-outside", map[string]string{"outside-result.txt": "retained work\n"}, "Complete the retained outside task")
	wrong := f.registerRole(f.other, "r36-losing-"+reporter.start.Session, reporter.start.Generation)
	receipt := f.report(reporter, report.Facts{Summary: "The original outside worker finished", Commit: head, Body: `{}`}, wrong)
	if receipt.Status != report.Accepted {
		t.Fatalf("the original signed submission received %s instead of accepted", receipt.Status)
	}
	f.completed("r36-original-report", child.Key, reporter, receipt)
	if after := r36FoldSnapshot(f, "after-report-still-cancelled", child.Key); after.Open || after.Status != "done" {
		t.Fatalf("the original report reopened the cancelled source: %+v", after)
	}
	t.Logf("R36_ORIGINAL_REPORT_CURRENT attempt=%s launch=%d session=%s receipt=%s head=%s wrong_worker_refused=true", reporter.start.Attempt, reporter.start.Launch, reporter.start.Session, receipt.ID, head)

	// The reporter exits normally after reporting. The other original outside process is still live.
	if f.other.issue(executing.issue).Status != "in_progress" {
		t.Fatal("the executing issue was not active before its own stop")
	}
	r36FoldRetained(f, stopped, stopSlot, stopAttempt, stopLaunch, launchCount, mark)
	ownStopMark := f.proxy.count()
	beforeStop := f.home.issueEvents(child.Key)
	if len(beforeStop) == 0 {
		t.Fatal("the child has no committed close and report history")
	}
	park := f.other.setStatus(executing.issue, "backlog")
	parkEvent := f.other.newestEvent(executing.issue, "issue.updated", func(event scratchEvent) bool {
		return event.Seq == park.LastSeq && event.status() == "backlog"
	})
	var released dispatch.WorkflowTaskSlot
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the executing team's own stop to end its exact held launch", func() bool {
		row := r36FoldLaunch(f, f.other, stopped, executing.run)
		released = r36FoldSlot(t, r36FoldSnapshot(f, "own-stop-release", child.Key), stopSlot.Key)
		return row.EndedAt != nil && row.BindingID == stopLaunch.BindingID && !r36FoldWorkerAlive(t, stopped) &&
			released.Attempt == "" && released.ClosedAt == nil && released.ReleaseID != ""
	})
	p := path + "/tasks/" + url.PathEscape(stopSlot.Key) + "/release/"
	calls := f.proxy.landedSince(ownStopMark)
	for _, action := range []string{"close", "open"} {
		if !slices.ContainsFunc(calls, func(r proxyRecord) bool {
			return r.Method == http.MethodPost && r.Route == p+action && r.Status == http.StatusOK
		}) {
			t.Fatalf("the executing team's own stop did not reach the successful %s for %s", action, stopSlot.Key)
		}
	}
	var releaseEvents []int64
	for _, event := range f.home.issueEvents(child.Key) {
		if event.Type != report.TaskChangedEvent || event.ID <= beforeStop[len(beforeStop)-1].ID {
			continue
		}
		var payload report.TaskChanged
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("read the committed task change %d: %v", event.ID, err)
		}
		if payload.Task == stopSlot.Key {
			releaseEvents = append(releaseEvents, event.ID)
		}
	}
	if len(releaseEvents) < 2 || releaseEvents[0] <= parkEvent.ID || !slices.IsSorted(releaseEvents) {
		t.Fatalf("task grant changes %v must follow the executing team's committed stop %d", releaseEvents, parkEvent.ID)
	}
	t.Logf("R36_OWN_STOP_EVENT_ORDER park_event=%d release_events=%v", parkEvent.ID, releaseEvents)
	f.completed("r36-report-retained-after-team-stop", child.Key, reporter, receipt)
	t.Logf("R36_EXECUTING_STOP_EXACT_RELEASE team=%s attempt=%s binding=%s pid=%d release=%s prior_receipt=%s",
		executing.issue, stopped.start.Attempt, stopLaunch.BindingID, stopped.start.PID, released.ReleaseID, receipt.ID)
}

func r36FoldAcknowledgeAfterRestart(f *composedOutside, path string, folded dispatch.WorkflowSnapshot, token string) {
	f.t.Helper()
	t := f.t
	mark := f.proxy.count()
	event := f.home.newestEvent(folded.Issue, "issue.closed", func(event scratchEvent) bool {
		return event.Seq <= folded.Revision
	})
	bus, err := nats.Connect(f.board.natsURL)
	if err != nil {
		t.Fatalf("connect to the two daemons' event broker: %v", err)
	}
	defer bus.Close()
	js, err := jetstream.New(bus)
	if err != nil {
		t.Fatalf("read the event broker: %v", err)
	}
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read the Dispatch event stream: %v", err)
	}
	subject := "notifications.dispatch.issue." + folded.Project + "." + folded.Issue + ".issue.closed"
	var original *jetstream.RawStreamMsg
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the committed fold notification to be in the shared stream", func() bool {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		if err != nil {
			return false
		}
		var envelope struct {
			ID string `json:"event_id"`
		}
		if json.Unmarshal(message.Data, &envelope) != nil || envelope.ID != event.factID() {
			return false
		}
		original = message
		return original.Sequence != 0
	})
	replay, err := js.Publish(ctx, original.Subject, original.Data)
	if err != nil || replay.Duplicate || replay.Sequence <= original.Sequence {
		t.Fatalf("redeliver the exact committed fold to the restarted daemon: %+v (%v)", replay, err)
	}
	dispatchHandled(t, js, f.other.cfg.Project, replay.Sequence)
	if !slices.ContainsFunc(f.proxy.landedSince(mark), func(call proxyRecord) bool {
		return call.Method == http.MethodGet && call.Route == path+"/workflow" && call.Status == http.StatusOK && call.Token == token
	}) {
		t.Fatal("the executing daemon acknowledged the redelivered fold without reading its workflow")
	}
	t.Logf("R36_EXECUTING_DAEMON_APPLIED_FOLD project=%s source=%s fold_seq=%d event=%d original_stream_sequence=%d stream_sequence=%d",
		f.other.cfg.Project, folded.Issue, event.Seq, event.ID, original.Sequence, replay.Sequence)
}

func r36FoldSnapshot(f *composedOutside, label, issue string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	body := f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	var view dispatch.WorkflowSnapshot
	if err := json.Unmarshal(body, &view); err != nil || view.Issue != issue || view.Revision == 0 {
		f.t.Fatalf("read the exact original workflow: %s (%v)", body, err)
	}
	return view
}

func r36FoldSlot(t *testing.T, view dispatch.WorkflowSnapshot, key string) dispatch.WorkflowTaskSlot {
	t.Helper()
	i := slices.IndexFunc(view.Tasks, func(s dispatch.WorkflowTaskSlot) bool { return s.Key == key })
	if i < 0 {
		t.Fatalf("source %s lost task slot %s", view.Issue, key)
	}
	return view.Tasks[i]
}

func r36FoldCustody(t *testing.T, view dispatch.WorkflowSnapshot, w composedWorker) (dispatch.WorkflowTaskSlot, dispatch.WorkflowAttempt) {
	t.Helper()
	slot := r36FoldSlot(t, view, w.start.Task)
	i := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == w.start.Attempt })
	if i < 0 {
		t.Fatalf("source %s lost attempt %s", view.Issue, w.start.Attempt)
	}
	a := view.Attempts[i]
	if slot.Attempt != a.ID || slot.TeamRun != a.TeamRun || slot.ClosedAt != nil || slot.ReleaseRequired || !a.Current ||
		len(a.Launches) != 1 || a.Launches[0].Session != w.start.Session || a.Launches[0].Number != w.start.Launch || a.Launches[0].Retired {
		t.Fatalf("the original custody changed for %s: slot=%+v attempt=%+v", w.start.Task, slot, a)
	}
	return slot, a
}

func r36FoldLaunch(f *composedOutside, rig *personHandoverRig, w composedWorker, team string) store.SavedTaskLaunch {
	f.t.Helper()
	st := openOutboxStore(f.t, rig.pool)
	launch := claim.TaskLaunch{Issue: w.start.Issue, Task: w.start.Task, Attempt: w.start.Attempt, Launch: w.start.Launch}
	got, err := st.ReadTaskLaunch(f.t.Context(), launch, team)
	if err != nil || got.Attempt != w.start.Attempt {
		f.t.Fatalf("read the exact launch for worker %+v: %+v (%v)", w.start, got, err)
	}
	return got
}

func r36FoldWorkerAlive(t *testing.T, w composedWorker) bool {
	t.Helper()
	ticks, running, err := startTicks(w.start.PID)
	if err != nil {
		t.Fatalf("inspect PID %d: %v", w.start.PID, err)
	}
	return running && ticks == w.start.StartTicks
}

func r36FoldRetained(f *composedOutside, w composedWorker, originalSlot dispatch.WorkflowTaskSlot, originalAttempt dispatch.WorkflowAttempt,
	originalLaunch store.SavedTaskLaunch, launchCount, mark int,
) {
	f.t.Helper()
	f.t.Log("CAPACITY_NOTICE_ASSERT r36FoldRetained")
	state := r36FoldSnapshot(f, fmt.Sprintf("retained-%s", w.start.Attempt), w.start.Issue)
	slot, attempt := r36FoldCustody(f.t, state, w)
	local := r36FoldLaunch(f, f.other, w, attempt.TeamRun)
	if state.Open || state.Status != "done" || slot.ReleaseID != originalSlot.ReleaseID || attempt.TeamIssue != originalAttempt.TeamIssue ||
		!reflect.DeepEqual(attempt.Launches, originalAttempt.Launches) || local.EndedAt != nil || local.BindingID != originalLaunch.BindingID ||
		local.Session != originalLaunch.Session || local.ProcessGeneration != originalLaunch.ProcessGeneration ||
		!reflect.DeepEqual(local.ProcessLocator, originalLaunch.ProcessLocator) || !r36FoldWorkerAlive(f.t, w) ||
		len(f.workerRuntimes[f.other].launchesFor(w.start.Issue)) != launchCount {
		f.t.Fatalf("the fold changed the original outside attempt, binding, process, or launch count: %+v %+v %+v", slot, attempt, local)
	}
	// The no-new-request read is meaningful only if the trace since mark holds this check's own workflow read.
	landed := f.proxy.landedSince(mark)
	snapshotRoute := "/api/v2/issues/" + w.start.Issue + "/workflow"
	sawRead := slices.ContainsFunc(landed, func(r proxyRecord) bool {
		return r.Method == http.MethodGet && r.Route == snapshotRoute && r.Status == http.StatusOK
	})
	f.t.Logf("CAPACITY_NOTICE_SUBJECT claim=retained-grant-proxy-trace attempt=%s size=%d saw_snapshot_read=%t", w.start.Attempt, len(landed), sawRead)
	if !sawRead {
		f.t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=retained-grant-proxy-trace attempt=%s: %d proxy records since mark %d, none is the GET %s this check made",
			w.start.Attempt, len(landed), mark, snapshotRoute)
	}
	prefix := "/api/v2/issues/" + w.start.Issue + "/tasks/" + url.PathEscape(w.start.Task) + "/"
	if slices.ContainsFunc(landed, func(r proxyRecord) bool {
		return r.Method == http.MethodPost && strings.HasPrefix(r.Route, prefix) && (strings.HasSuffix(r.Route, "/take") || strings.Contains(r.Route, "/release/"))
	}) {
		f.t.Fatalf("the fold produced a new take or release request for the original outside grant %s", w.start.Attempt)
	}
}
