//go:build e2e

package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedTakeoverCase = "unplanned-takeover-live"

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestComposedUnplannedTakeoverLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), composedTakeoverCase) {
		t.Skip("select the composed workflow case or run scripts/e2e/composed-workflows.sh")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
	t.Run("live-holder", func(t *testing.T) { composedTakeoverFromHolder(t, "takeover-live-holder", false) })
	t.Run("silent-holder", func(t *testing.T) { composedTakeoverFromHolder(t, "takeover-silent-holder", true) })
	for _, order := range []struct {
		name   string
		first  int
		atOnce bool
	}{
		{name: "independent-launch-queued-first", first: 0},
		{name: "first-taker-queued-first", first: 1},
		{name: "second-taker-queued-first", first: 2},
		{name: "all-three-at-once", atOnce: true},
	} {
		t.Run(order.name, func(t *testing.T) { composedTakeoverRace(t, "takeover-"+order.name, order.first, order.atOnce) })
	}
}

func composedTakeoverFromHolder(t *testing.T, name string, silent bool) {
	f := newComposedOutside(t, name)
	f.sourceApp(f.home, f.other)
	watch := f.watchReconciles(f.home)
	f.home.boot()
	f.other.boot()
	incoming := f.team(f.other, "Team that adopts the released plan task")
	holder := f.team(f.home, "Team that holds the plan task first")
	source := f.issue(f.home, "Unplanned source that another team holds", "backlog", "")
	f.home.approve(source.PrimaryArtifactID)
	open := f.workflow("source-open", source.Key)
	if open.Plan != nil || open.PlanTask == nil || !open.PlanTask.Ready || open.PlanTask.Attempt != "" {
		t.Fatalf("UNKNOWN: the new source does not offer one open plan task: %+v", open)
	}
	held := f.takeFor("holder-takes-plan", holder, source.Key, composedPlanTask, composedSourceRepo, "planner", open.PlanTask.ReadinessRevision, http.StatusOK)
	onSource := holder
	onSource.attempt = held.Attempt
	f.home.addLabel(source.Key, asPerson, "legion")
	f.home.admit(source.Key)
	admitted := f.home.issue(source.Key)
	if queued := f.workflow("source-admitted", source.Key); queued.Plan != nil || queued.PlanTask == nil ||
		queued.PlanTask.Attempt != held.Attempt || queued.PlanTask.TeamRun != holder.run {
		t.Fatalf("the admission of %s changed its held plan task: %+v", source.Key, queued)
	}
	if silent {
		f.home.d.stop()
		f.refuseHeldTake("stopped", incoming, source.Key, onSource)
		rebindHeldPorts(t, &f.home.cfg)
		f.home.boot()
	} else {
		f.refuseHeldTake("live", incoming, source.Key, onSource)
	}
	released := f.releaseByHolderDaemon(onSource, source.Key, watch, !silent)
	grant := f.takeFor("adopt-released-plan", incoming, source.Key, composedPlanTask, composedSourceRepo, "planner", released.PlanTask.ReadinessRevision, http.StatusOK)
	f.requireOutsidePlanGrant(source.Key, incoming, grant)
	worker, checker, receipt, planID := f.runAdoptedPlan(watch, incoming, holder, source.Key, grant)
	if !silent {
		f.replayAndRestart(source.Key, admitted, incoming, worker, receipt, grant, planID)
	}
	f.sourceUnchanged(admitted)
	composedCapture(t, name+"-identities.json", map[string]any{
		"issue": source.Key, "project": f.home.cfg.Project, "parent": admitted.Parent, "first_holder": map[string]string{
			"team_issue": holder.issue, "team_run": holder.run, "attempt": held.Attempt,
		}, "plan_grant": grant, "executing_team": map[string]string{"team_issue": incoming.issue, "team_run": incoming.run},
		"plan": planID, "task": worker.start.Task, "attempt": worker.start.Attempt, "pid": worker.start.PID,
		"session": worker.start.Session, "receipt": receipt.ID,
	})
	f.finish([]composedWorkerStart{worker.start, checker.start}, []report.Receipt{receipt})
}

func (f *composedOutside) runAdoptedPlan(watch *composedReconcileWatch, incoming, former composedTeam, issue string, grant composedGrant) (composedWorker, composedWorker, report.Receipt, string) {
	f.t.Helper()
	mark := f.proxy.count()
	reads := watch.readsOf(issue)
	home := len(f.workerRuntimes[f.home].launchesFor(issue))
	f.home.restart()
	f.noDefaultWork("restart", watch, issue, incoming.run, mark, reads, home, true)
	markdown := ":::plan_task{#original role=\"implementer\" merges=\"false\"}\nPerform the original work.\n:::\n\n" +
		composedCheckMarkdown(issue, "original-check", "original")
	reads = watch.readsOf(issue)
	artifact := f.publishPlan("adopter-publishes", incoming, issue, markdown)
	f.noDefaultWork("publication", watch, issue, incoming.run, mark, reads, home, false)
	nonholder := former
	nonholder.attempt = grant.Attempt
	f.refuseSelection("former-holder-selects", nonholder, issue, artifact)
	f.requireDaemonPlanSelection("adopter-selects", incoming, issue, artifact)
	chosen := f.workflow("adopter-selected", issue)
	if chosen.Plan == nil || chosen.Plan.ID == "" || chosen.Plan.Version != 1 || chosen.PlanTask == nil || chosen.PlanTask.Attempt != grant.Attempt {
		f.t.Fatalf("the adopter's selection did not record version 1 of its plan under grant %s: %+v", grant.Attempt, chosen)
	}
	taken := f.takeUnheld("adopter-takes-original", incoming, issue, chosen.slot(f.t, "original"), composedSourceRepo, "implementer")
	w := f.worker(f.other, issue, claim.RoleImplementer)
	f.assertStart(w, issue, f.workflow("adopter-started", issue).slot(f.t, "original"))
	if executing, ok := w.start.Claim.Issue(); !ok || executing != incoming.issue || w.start.Attempt != taken.Attempt {
		f.t.Fatalf("the original task ran as %s attempt %s, want team %s attempt %s", w.start.Claim, w.start.Attempt, incoming.issue, taken.Attempt)
	}
	head := f.gitHome.Commit(f.t, f.name+"-original", map[string]string{"original.txt": "adopted work\n"}, "Produce the adopted original work")
	receipt := f.report(w, report.Facts{Summary: "Finished the original work under the adopted plan", Commit: head, Body: `{}`})
	f.completed("adopted-result", issue, w, receipt)
	f.assertSingleWorkerReport(f.name+"-adopted-result", receipt)
	var check composedOutsideSlot
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the check of the adopted work to become ready", func() bool {
		check = f.workflow("adopted-check-ready", issue).slot(f.t, "original-check")
		return check.Ready && check.Attempt == "" || check.Attempt != "" && check.TeamRun == incoming.run
	})
	checking := composedGrant{Task: check.Key, Attempt: check.Attempt, TeamRun: check.TeamRun}
	if check.Attempt == "" {
		checking = f.takeUnheld("adopter-takes-check", incoming, issue, check, composedSourceRepo, "tester")
	}
	checker := f.worker(f.other, issue, claim.RoleTester)
	f.assertStart(checker, issue, f.workflow("adopter-check-started", issue).slot(f.t, "original-check"))
	if executing, ok := checker.start.Claim.Issue(); !ok || executing != incoming.issue || checker.start.Attempt != checking.Attempt {
		f.t.Fatalf("the check ran as %s attempt %s, want team %s attempt %s", checker.start.Claim, checker.start.Attempt, incoming.issue, checking.Attempt)
	}
	f.noNewHomeWork(issue, home, "the adopted work ran")
	return w, checker, receipt, chosen.Plan.ID
}

type composedTakeAttempt struct {
	ID          string            `json:"id"`
	TaskKey     string            `json:"task_key"`
	TeamRun     string            `json:"team_run"`
	TeamProject string            `json:"team_project"`
	TeamIssue   string            `json:"team_issue"`
	Current     bool              `json:"current"`
	Launches    []json.RawMessage `json:"launches"`
	Report      *report.Receipt   `json:"report"`
}

func (f *composedOutside) takeAttempts(view composedOutsideWorkflow) []composedTakeAttempt {
	f.t.Helper()
	attempts := make([]composedTakeAttempt, 0, len(view.Attempts))
	for _, raw := range view.Attempts {
		var attempt composedTakeAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			f.t.Fatalf("UNKNOWN: an attempt of %s did not decode: %s (%v)", view.Issue, raw, err)
		}
		attempts = append(attempts, attempt)
	}
	return attempts
}

func (f *composedOutside) custodyOf(label, issue string) string {
	f.t.Helper()
	view := f.workflow(label, issue)
	var text strings.Builder
	if held := view.PlanTask; held != nil {
		fmt.Fprintf(&text, "plan task %s attempt %q team %q revision %d;", held.Key, held.Attempt, held.TeamRun, held.ReadinessRevision)
	}
	if view.Plan != nil {
		fmt.Fprintf(&text, " plan %s version %d;", view.Plan.ID, view.Plan.Version)
	}
	for _, slot := range view.Tasks {
		fmt.Fprintf(&text, " task %s attempt %q team %q;", slot.Key, slot.Attempt, slot.TeamRun)
	}
	for _, attempt := range f.takeAttempts(view) {
		fmt.Fprintf(&text, " attempt %s of %s team %s issue %q current %t launches %d report %t;", attempt.ID, attempt.TaskKey,
			attempt.TeamRun, attempt.TeamIssue, attempt.Current, len(attempt.Launches), attempt.Report != nil)
	}
	return text.String()
}

func (f *composedOutside) launchCounts(issues ...string) map[string][2]int {
	counts := make(map[string][2]int, len(issues))
	for _, issue := range issues {
		counts[issue] = [2]int{len(f.workerRuntimes[f.home].launchesFor(issue)), len(f.workerRuntimes[f.other].launchesFor(issue))}
	}
	return counts
}

func (f *composedOutside) refuseHeldTake(state string, taker composedTeam, issue string, holder composedTeam) {
	f.t.Helper()
	before := f.custodyOf(state+"-holder-before", issue)
	work := f.launchCounts(issue, holder.issue)
	seen := f.workflow(state+"-holder-seen", issue).PlanTask
	if seen == nil || seen.Attempt != holder.attempt || seen.TeamRun != holder.run {
		f.t.Fatalf("UNKNOWN: team run %s does not hold the plan task of %s before the take: %+v", holder.run, issue, seen)
	}
	answer := f.callWith(f.clients[taker.rig], state+"-holder-take", http.MethodPost, composedTakePath(issue, composedPlanTask),
		taker.takeOf(issue, composedSourceRepo, "planner", seen.ReadinessRevision), http.StatusOK, http.StatusConflict)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &refusal); err != nil {
		f.t.Fatalf("UNKNOWN: the take of %s answered %s (%v)", issue, answer, err)
	}
	if refusal.Code == "" {
		f.t.Fatalf("team %s took the plan task of %s from its %s holder team run %s: %s", taker.issue, issue, state, holder.run, answer)
	}
	if refusal.Code != "RUN_REPORT_CONFLICT" || !strings.Contains(refusal.Error, "held by team run "+holder.run) {
		f.t.Fatalf("the refused take of %s from its %s holder answered %s %q, want a conflict naming team run %s", issue, state, refusal.Code, refusal.Error, holder.run)
	}
	if after := f.custodyOf(state+"-holder-after", issue); after != before {
		f.t.Fatalf("the refused take from the %s holder changed the custody of %s:\nbefore %s\nafter  %s", state, issue, before, after)
	}
	if now := f.launchCounts(issue, holder.issue); !maps.Equal(now, work) {
		f.t.Fatalf("the refused take from the %s holder changed the launches of %s or %s: %v, then %v", state, issue, holder.issue, work, now)
	}
}

func (f *composedOutside) releaseByHolderDaemon(holder composedTeam, issue string, watch *composedReconcileWatch, live bool) composedOutsideWorkflow {
	f.t.Helper()
	launched := f.launchesOfAttempt(holder.attempt)
	if launched == 0 {
		f.t.Fatalf("UNKNOWN: the daemon of team %s launched no work for its plan grant %s on %s", holder.issue, holder.attempt, issue)
	}
	mark := f.proxy.count()
	home := len(f.workerRuntimes[f.home].launchesFor(issue))
	holder.rig.setStatus(holder.issue, "icebox")
	if live {
		f.noLaunchWhileReleased(watch, holder, issue, home, mark)
	}
	var released composedOutsideWorkflow
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the daemon of team "+holder.issue+" to release the plan task of "+issue, func() bool {
		released = f.workflow("holder-released", issue)
		return released.Plan == nil && released.PlanTask != nil && released.PlanTask.Attempt == "" && released.PlanTask.Ready
	})
	prefix := "/api/v2/issues/" + issue + "/tasks/" + composedPlanTask + "/release/"
	steps := map[string]int{}
	for _, record := range f.proxy.arrivedSince(mark) {
		if record.Method == http.MethodPost && record.Status == http.StatusOK && strings.HasPrefix(record.Route, prefix) {
			steps[strings.TrimPrefix(record.Route, prefix)]++
		}
	}
	if steps["close"] == 0 || steps["open"] == 0 {
		f.t.Fatalf("the plan task of %s opened without a release close and open by the holder's daemon: %v", issue, steps)
	}
	if now := f.launchesOfAttempt(holder.attempt); now != launched || !f.processesEnded(holder.issue, issue) {
		f.t.Fatalf("the release of grant %s on %s left its work running or launched it again: %d launches, then %d", holder.attempt, issue, launched, now)
	}
	return released
}

func (f *composedOutside) processesEnded(team, issue string) bool {
	ended := true
	for _, r := range []*personHandoverRig{f.home, f.other} {
		rt := f.workerRuntimes[r]
		rt.mu.Lock()
		for _, launch := range rt.launches {
			if launch.teamIssue == team && launch.sourceIssue == issue {
				p := rt.processes[composedProcessOf(launch.locator)]
				ended = ended && p != nil && p.stopped
			}
		}
		rt.mu.Unlock()
	}
	return ended
}

func (f *composedOutside) requireOutsidePlanGrant(issue string, team composedTeam, grant composedGrant) {
	f.t.Helper()
	view := f.workflow("adopted-grant", issue)
	if view.PlanTask == nil || view.PlanTask.Attempt != grant.Attempt || view.PlanTask.TeamRun != team.run || view.Plan != nil {
		f.t.Fatalf("the plan task of %s is not held by grant %+v: %+v", issue, grant, view)
	}
	for _, attempt := range f.takeAttempts(view) {
		if attempt.ID != grant.Attempt {
			continue
		}
		if attempt.TaskKey != composedPlanTask || attempt.TeamRun != team.run || attempt.TeamIssue != team.issue ||
			attempt.TeamProject != team.rig.cfg.Project || !attempt.Current {
			f.t.Fatalf("grant %s of %s is not the outside team's: %+v", grant.Attempt, issue, attempt)
		}
		return
	}
	f.t.Fatalf("Dispatch lists no attempt %s on %s", grant.Attempt, issue)
}

func (f *composedOutside) refuseSelection(label string, actor composedTeam, issue, artifact string) {
	f.t.Helper()
	body := composedPlanBody("owner", artifact, 1, composedOutsideTask("original"), composedCheckingTask("original-check", "original"))
	actor.planWriteFields(body)
	planID := uuid.NewString()
	answer := f.callWith(f.clients[actor.rig], label, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+planID, body, http.StatusForbidden, http.StatusOK)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(answer, &refusal); err != nil || refusal.Code == "" {
		f.t.Fatalf("team %s, which does not hold the plan task of %s, selected plan %s: %s", actor.issue, issue, planID, answer)
	}
	if view := f.workflow(label+"-after", issue); view.Plan != nil {
		f.t.Fatalf("the refused selection by team %s left %s with a plan: %+v", actor.issue, issue, view.Plan)
	}
}

type composedReconcileWatch struct {
	mu    sync.Mutex
	reads map[string]int64
	queue *taskIssueQueue
}

func (f *composedOutside) watchReconciles(r *personHandoverRig) *composedReconcileWatch {
	watch := &composedReconcileWatch{reads: map[string]int64{}}
	configure := r.tune
	r.tune = func(o *overrides) {
		configure(o)
		before, queued := o.beforeTaskSnapshot, o.taskQueue
		o.beforeTaskSnapshot = func(ctx context.Context, issue string) {
			if before != nil {
				before(ctx, issue)
			}
			watch.mu.Lock()
			watch.reads[issue]++
			watch.mu.Unlock()
		}
		o.taskQueue = func(queue *taskIssueQueue) {
			if queued != nil {
				queued(queue)
			}
			watch.mu.Lock()
			watch.queue = queue
			watch.mu.Unlock()
		}
	}
	return watch
}

func (w *composedReconcileWatch) readsOf(issue string) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reads[issue]
}

func (w *composedReconcileWatch) settledSince(issue string, reads int64) bool {
	w.mu.Lock()
	queue, read := w.queue, w.reads[issue]
	w.mu.Unlock()
	return read > reads && queue != nil && !queue.owesRead(issue)
}

func (q *taskIssueQueue) owesRead(issue string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, pending := q.issues[issue]
	_, retry := q.retryReads[issue]
	return pending || retry
}

func (p *recordingProxy) arrivedSince(mark int) []proxyRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]proxyRecord(nil), p.records[mark:]...)
}

func (f *composedOutside) planWrites(issue string, mark int) []proxyRecord {
	var writes []proxyRecord
	for _, record := range f.proxy.arrivedSince(mark) {
		if record.Method == http.MethodPut && strings.HasPrefix(record.Route, "/api/v2/issues/"+issue+"/plans/") {
			writes = append(writes, record)
		}
	}
	return writes
}

func (f *composedOutside) noNewHomeWork(issue string, before int, when string) {
	f.t.Helper()
	if now := len(f.workerRuntimes[f.home].launchesFor(issue)); now != before {
		f.t.Fatalf("the home daemon launched work for %s after %s: %d launches, then %d", issue, when, before, now)
	}
}

func (f *composedOutside) noDefaultWork(label string, watch *composedReconcileWatch, issue, holderRun string, mark int, reads int64, home int, required bool) {
	f.t.Helper()
	bound := 10 * time.Second
	if required {
		bound = 30 * time.Second
	}
	reached := testwait.Holds(bound, testwait.Poll, func() bool {
		return len(f.planWrites(issue, mark)) != 0 || watch.settledSince(issue, reads)
	})
	if writes := f.planWrites(issue, mark); len(writes) != 0 {
		f.t.Fatalf("a plan write for %s reached Dispatch while team run %s held its plan task and no plan was selected: %+v", issue, holderRun, writes)
	}
	if required && !reached {
		f.t.Fatalf("UNKNOWN: after the %s the home daemon did not read %s and finish its reconcile", label, issue)
	}
	view := f.workflow(label+"-unselected", issue)
	if view.Plan != nil || len(view.Tasks) != 0 || view.PlanTask == nil || view.PlanTask.TeamRun != holderRun {
		f.t.Fatalf("after the %s %s gained a plan or tasks while team run %s held its plan task: %+v", label, issue, holderRun, view)
	}
	f.noNewHomeWork(issue, home, "the "+label+" while team run "+holderRun+" held its plan task")
}

type composedStoredEvent struct {
	Subject     string `json:"subject"`
	EventID     string `json:"event_id"`
	Stored      uint64 `json:"stored_sequence"`
	Republished uint64 `json:"republished_sequence"`
	data        []byte
}

func (f *composedOutside) storedIssueEvents(stream jetstream.Stream, project, issue string) []composedStoredEvent {
	f.t.Helper()
	ctx := f.t.Context()
	filter := "notifications.dispatch.issue." + project + "." + issue + ".>"
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(filter))
	if err != nil {
		f.t.Fatalf("read the stream for %s: %v", filter, err)
	}
	var want uint64
	for _, count := range info.State.Subjects {
		want += count
	}
	if want == 0 {
		f.t.Fatalf("UNKNOWN: the stream holds no event of %s", issue)
	}
	consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{filter}, DeliverPolicy: jetstream.DeliverAllPolicy, InactiveThreshold: 30 * time.Second,
	})
	if err != nil {
		f.t.Fatalf("read %s: %v", filter, err)
	}
	var stored []composedStoredEvent
	for uint64(len(stored)) < want {
		batch, err := consumer.Fetch(int(want)-len(stored), jetstream.FetchMaxWait(10*time.Second))
		if err != nil {
			f.t.Fatalf("fetch %s: %v", filter, err)
		}
		got := 0
		for msg := range batch.Messages() {
			got++
			meta, err := msg.Metadata()
			if err != nil {
				f.t.Fatalf("read the metadata of a stored event of %s: %v", issue, err)
			}
			var envelope struct {
				EventID string `json:"event_id"`
			}
			if err := json.Unmarshal(msg.Data(), &envelope); err != nil || envelope.EventID == "" {
				f.t.Fatalf("a stored event on %s names no event id: %s (%v)", msg.Subject(), msg.Data(), err)
			}
			stored = append(stored, composedStoredEvent{Subject: msg.Subject(), EventID: envelope.EventID, Stored: meta.Sequence.Stream,
				data: append([]byte(nil), msg.Data()...)})
		}
		if err := batch.Error(); err != nil && got == 0 {
			f.t.Fatalf("fetch %s: %v", filter, err)
		}
	}
	return stored
}

type composedIssueLinks struct {
	project, status string
	parent          *string
}

func (f *composedOutside) issueLinks(issue string) composedIssueLinks {
	f.t.Helper()
	pool, err := pgxpool.New(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer pool.Close()
	var links composedIssueLinks
	if err := pool.QueryRow(f.t.Context(), `select project_key, parent_key, status from issues where key = $1`, issue).
		Scan(&links.project, &links.parent, &links.status); err != nil {
		f.t.Fatalf("read the project, parent and status of %s: %v", issue, err)
	}
	return links
}

func (f *composedOutside) launchesOfAttempt(attempt string) int {
	count := 0
	for _, r := range []*personHandoverRig{f.home, f.other} {
		rt := f.workerRuntimes[r]
		rt.mu.Lock()
		for _, launch := range rt.launches {
			if launch.attempt == attempt {
				count++
			}
		}
		rt.mu.Unlock()
	}
	return count
}

func (f *composedOutside) replayAndRestart(issue string, admitted scratchIssue, team composedTeam, w composedWorker, receipt report.Receipt, grant composedGrant, planID string) {
	f.t.Helper()
	ctx := f.t.Context()
	js, err := jetstream.New(testnats.Connect(f.t, f.board.natsURL))
	if err != nil {
		f.t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		f.t.Fatal(err)
	}
	before := f.workflow("before-replay", issue)
	links := f.issueLinks(issue)
	if links.project != f.home.cfg.Project || !sameComposedParent(links.parent, admitted.Parent) {
		f.t.Fatalf("UNKNOWN: %s is in %s under %v before the replay, want %s under %v", issue, links.project, links.parent, f.home.cfg.Project, admitted.Parent)
	}
	home := len(f.workerRuntimes[f.home].launchesFor(issue))
	launched := f.launchesOfAttempt(w.start.Attempt)
	if launched != 1 {
		f.t.Fatalf("the original attempt %s has %d launches before the replay, want one", w.start.Attempt, launched)
	}
	original := w.start.Task
	identities := func(view composedOutsideWorkflow) []string {
		var seen []string
		for _, r := range []*personHandoverRig{f.home, f.other} {
			for _, launch := range f.workerRuntimes[r].launchesFor(issue) {
				if launch.task == composedPlanTask || launch.task == original {
					seen = append(seen, fmt.Sprintf("launch on %s of %s attempt %s team run %s team issue %s",
						r.cfg.Project, launch.task, launch.attempt, launch.teamRun, launch.teamIssue))
				}
			}
		}
		for _, attempt := range f.takeAttempts(view) {
			if attempt.TaskKey != composedPlanTask && attempt.TaskKey != original {
				continue
			}
			reported := "none"
			if attempt.Report != nil {
				reported = attempt.Report.ID
			}
			seen = append(seen, fmt.Sprintf("attempt %s of %s team run %s team issue %s current %t launches %d report %s",
				attempt.ID, attempt.TaskKey, attempt.TeamRun, attempt.TeamIssue, attempt.Current, len(attempt.Launches), reported))
		}
		slices.Sort(seen)
		return seen
	}
	recorded := identities(before)
	for _, want := range []string{"attempt " + grant.Attempt + " of " + composedPlanTask + " ", "attempt " + w.start.Attempt + " of " + original + " ",
		"launch on " + team.rig.cfg.Project + " of " + original + " attempt " + w.start.Attempt + " "} {
		if !slices.ContainsFunc(recorded, func(seen string) bool { return strings.HasPrefix(seen, want) }) {
			f.t.Fatalf("UNKNOWN: before the replay %s shows no %q among %v", issue, want, recorded)
		}
	}
	teamLinks := f.issueLinks(team.issue)
	events := slices.Concat(f.storedIssueEvents(stream, f.home.cfg.Project, issue), f.storedIssueEvents(stream, team.rig.cfg.Project, team.issue))
	slices.SortFunc(events, func(a, b composedStoredEvent) int { return cmp.Compare(a.Stored, b.Stored) })
	delivered := map[string]uint64{}
	for _, r := range []*personHandoverRig{f.home, f.other} {
		name := "legion-go-" + r.cfg.Project + "-dispatch"
		consumer, err := stream.Consumer(ctx, name)
		if err != nil {
			f.t.Fatalf("read the consumer %s before the replay: %v", name, err)
		}
		info := consumer.CachedInfo()
		for _, event := range events {
			if !slices.ContainsFunc(info.Config.FilterSubjects, func(filter string) bool { return composedSubjectTakes(filter, event.Subject) }) {
				f.t.Fatalf("UNKNOWN: the consumer %s with filters %q does not take the replayed subject %s", name, info.Config.FilterSubjects, event.Subject)
			}
		}
		delivered[name] = info.Delivered.Consumer
	}
	f.home.restart()
	f.other.restart()
	projects := map[string]int{}
	for i, event := range events {
		ack, err := js.Publish(ctx, event.Subject, event.data)
		if err != nil || ack.Duplicate || ack.Sequence <= event.Stored {
			f.t.Fatalf("republish event %s on %s: %+v, %v", event.EventID, event.Subject, ack, err)
		}
		events[i].Republished = ack.Sequence
		for _, r := range []*personHandoverRig{f.home, f.other} {
			if strings.HasPrefix(event.Subject, "notifications.dispatch.issue."+r.cfg.Project+".") {
				projects[r.cfg.Project]++
			}
			name := "legion-go-" + r.cfg.Project + "-dispatch"
			var state string
			if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
				consumer, err := stream.Consumer(ctx, name)
				if err != nil {
					state = err.Error()
					return false
				}
				info := consumer.CachedInfo()
				state = fmt.Sprintf("delivered %d (%d before the restart) ack floor %d pending %d unacknowledged %d redelivered %d",
					info.Delivered.Consumer, delivered[name], info.AckFloor.Stream, info.NumPending, info.NumAckPending, info.NumRedelivered)
				return info.Delivered.Consumer > delivered[name] && info.AckFloor.Stream >= ack.Sequence && info.NumPending == 0 && info.NumAckPending == 0
			}) {
				f.t.Fatalf("the restarted consumer %s did not handle the replayed event %s on %s at stream %d: %s", name, event.EventID, event.Subject, ack.Sequence, state)
			}
		}
	}
	if projects[f.home.cfg.Project] == 0 || projects[team.rig.cfg.Project] == 0 {
		f.t.Fatalf("UNKNOWN: the replay of %s and %s republished %v", issue, team.issue, projects)
	}
	composedCapture(f.t, f.name+"-replayed-events.json", events)
	f.completed("result-after-replay", issue, w, receipt)
	f.assertSingleWorkerReport(f.name+"-after-replay", receipt)
	after := f.workflow("after-replay", issue)
	if after.Plan == nil || after.Plan.ID != planID || after.PlanTask == nil || after.PlanTask.Attempt != grant.Attempt ||
		after.slot(f.t, "original").Attempt != w.start.Attempt || before.slot(f.t, "original").Attempt != w.start.Attempt {
		f.t.Fatalf("the replay and restart changed the plan, the plan grant or the original attempt of %s: %+v", issue, after)
	}
	kept := func(view composedOutsideWorkflow) []string {
		var ids []string
		for _, attempt := range f.takeAttempts(view) {
			if attempt.TaskKey == composedPlanTask || attempt.ID == w.start.Attempt {
				ids = append(ids, fmt.Sprintf("%s %s %s %s %t", attempt.ID, attempt.TaskKey, attempt.TeamRun, attempt.TeamIssue, attempt.Current))
			}
		}
		slices.Sort(ids)
		return ids
	}
	if a, b := kept(before), kept(after); !slices.Equal(a, b) {
		f.t.Fatalf("the replay and restart changed the plan and original attempts of %s:\nbefore %v\nafter  %v", issue, a, b)
	}
	if now := identities(after); !slices.Equal(recorded, now) {
		f.t.Fatalf("the replay and restart changed the launches or the attempts and reports of %s and %s of %s:\nbefore %v\nafter  %v",
			composedPlanTask, original, issue, recorded, now)
	}
	if now := f.launchesOfAttempt(w.start.Attempt); now != launched {
		f.t.Fatalf("the replay and restart launched the original attempt %s again: %d launches, then %d", w.start.Attempt, launched, now)
	}
	f.noNewHomeWork(issue, home, "the replay and restart")
	if now := f.issueLinks(issue); now.project != links.project || now.status != links.status || !sameComposedParent(now.parent, links.parent) {
		f.t.Fatalf("the replay and restart moved %s: %+v, then %+v", issue, links, now)
	}
	if now := f.issueLinks(team.issue); now.project != teamLinks.project || now.status != teamLinks.status || !sameComposedParent(now.parent, teamLinks.parent) {
		f.t.Fatalf("the replay and restart moved team issue %s: %+v, then %+v", team.issue, teamLinks, now)
	}
}

func composedSubjectTakes(filter, subject string) bool {
	want, got := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, token := range want {
		switch {
		case token == ">":
			return len(got) > i
		case i >= len(got) || token != "*" && token != got[i]:
			return false
		}
	}
	return len(want) == len(got)
}

type composedHeldTake struct {
	arrived chan []byte
	release chan struct{}
	answer  chan composedPlanResponse
	opened  sync.Once
	mu      sync.Mutex
	takes   int
}

func (h *composedHeldTake) open() {
	h.opened.Do(func() { close(h.release) })
}

func (h *composedHeldTake) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.takes
}

func (f *composedOutside) holdOwnTake(issue string) *composedHeldTake {
	f.t.Helper()
	target, err := url.Parse(f.board.base)
	if err != nil {
		f.t.Fatal(err)
	}
	forward := &httputil.ReverseProxy{Rewrite: func(out *httputil.ProxyRequest) { out.SetURL(target) }, FlushInterval: -1}
	held := &composedHeldTake{arrived: make(chan []byte, 1), release: make(chan struct{}), answer: make(chan composedPlanResponse, 1)}
	prefix := "/api/v2/issues/" + issue + "/tasks/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, prefix) || !strings.HasSuffix(r.URL.Path, "/take") {
			forward.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			http.Error(w, "read the held take", http.StatusBadGateway)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var take struct {
			TeamIssue string `json:"team_issue"`
		}
		if json.Unmarshal(body, &take) != nil || take.TeamIssue != "" {
			forward.ServeHTTP(w, r)
			return
		}
		held.mu.Lock()
		held.takes++
		first := held.takes == 1
		held.mu.Unlock()
		if !first {
			forward.ServeHTTP(w, r)
			return
		}
		held.arrived <- body
		select {
		case <-held.release:
		case <-r.Context().Done():
			held.answer <- composedPlanResponse{err: r.Context().Err()}
			return
		}
		answer := &answerRecorder{ResponseWriter: w}
		forward.ServeHTTP(answer, r)
		status := answer.status
		if status == 0 {
			status = http.StatusOK
		}
		held.answer <- composedPlanResponse{status: status, body: append([]byte(nil), answer.plain()...)}
	}))
	f.proxy.forward(server.URL)
	f.t.Cleanup(func() {
		f.proxy.forward(f.board.base)
		held.open()
		server.Close()
	})
	return held
}

type composedRacer struct {
	name    string
	team    *composedTeam
	start   func()
	pending chan composedPlanResponse
	answer  composedPlanResponse
}

func (f *composedOutside) outsideRacer(label string, team *composedTeam, issue string, slot composedOutsideSlot) *composedRacer {
	f.t.Helper()
	data, err := json.Marshal(team.takeOf(issue, composedSourceRepo, "implementer", slot.ReadinessRevision))
	if err != nil {
		f.t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(f.t.Context(), http.MethodPost, f.origin+composedTakePath(issue, slot.Key), bytes.NewReader(data))
	if err != nil {
		f.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	racer := &composedRacer{name: label, team: team, pending: make(chan composedPlanResponse, 1)}
	write := composedPlanWrite{request: request, client: f.clients[team.rig]}
	racer.start = func() { go write.send(racer.pending) }
	return racer
}

func ownerLockWaiters(f *composedOutside, pool *pgxpool.Pool, issue string) []int32 {
	f.t.Helper()
	rows, err := pool.Query(f.t.Context(), `select pid from pg_locks where locktype = 'advisory' and not granted
		and database = (select oid from pg_database where datname = current_database())
		and classid = x'4F574E52'::int::oid and objid = hashtext($1)::oid order by pid`, "issue:"+issue)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var pids []int32
	for rows.Next() {
		var pid int32
		if err := rows.Scan(&pid); err != nil {
			f.t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return pids
}

func (f *composedOutside) queueRacers(issue string, racers []*composedRacer) []int32 {
	f.t.Helper()
	ctx := f.t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer pool.Close()
	barrier, err := pool.Begin(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	defer barrier.Rollback(ctx)
	if _, err := barrier.Exec(ctx, `select pg_advisory_xact_lock(x'4F574E52'::int, hashtext($1))`, "issue:"+issue); err != nil {
		f.t.Fatal(err)
	}
	var order []int32
	for i, racer := range racers {
		racer.start()
		testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the take of the "+racer.name+" to queue on the owner lock of "+issue, func() bool {
			select {
			case early := <-racer.pending:
				f.t.Fatalf("the take of the %s answered before the owner lock of %s was free: HTTP %d %s (%v)", racer.name, issue, early.status, early.body, early.err)
			default:
			}
			waiting := ownerLockWaiters(f, pool, issue)
			if len(waiting) != i+1 {
				return false
			}
			for _, pid := range order {
				if !slices.Contains(waiting, pid) {
					return false
				}
			}
			for _, pid := range waiting {
				if !slices.Contains(order, pid) {
					order = append(order, pid)
				}
			}
			return true
		})
	}
	if err := barrier.Commit(ctx); err != nil {
		f.t.Fatal(err)
	}
	return order
}

func composedTakeoverRace(t *testing.T, name string, first int, atOnce bool) {
	f := newComposedOutside(t, name)
	f.sourceApp(f.home, f.other)
	f.home.boot()
	f.other.boot()
	teams := []composedTeam{f.team(f.other, "First outside team of the race"), f.team(f.other, "Second outside team of the race")}
	roster := "/api/v2/projects/" + f.other.cfg.Project + "/outside-task-grants"
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the executing daemon's grant census", func() bool {
		return slices.ContainsFunc(f.proxy.landedSince(0), func(request proxyRecord) bool {
			return request.Method == http.MethodGet && request.Route == roster && request.Status == http.StatusOK
		})
	})
	source := f.issue(f.home, "Source queued for its own project's launch", "backlog", "")
	f.home.approve(source.PrimaryArtifactID)
	f.ownerPlan("source-plan", source.Key, f.document(source.Key, "work"), 1, composedOutsideTask("work"))
	held := f.holdOwnTake(source.Key)
	f.home.addLabel(source.Key, asPerson, "legion")
	setDispatchStatus(t, f.home.baseURL, source.Key, "todo")
	own := testwait.Receive(t, "the home daemon's own take of "+source.Key+" to reach the held barrier", held.arrived)
	f.noWorker(f.home, source.Key, "a task agent started before the home daemon's own take was answered")
	if launches := f.workerRuntimes[f.other].launchesFor(source.Key); len(launches) != 0 {
		t.Fatalf("the executing daemon launched %d agents for %s before any take was answered", len(launches), source.Key)
	}
	slot := f.workflow("queued-source", source.Key).slot(t, "work")
	if !slot.Ready || slot.Attempt != "" {
		t.Fatalf("the queued source's task must be ready and unheld while the home take waits: %+v", slot)
	}
	composedCapture(t, name+"-held-own-take.json", map[string]any{"issue": source.Key, "slot": slot, "take": json.RawMessage(own)})
	home := &composedRacer{name: "home daemon's own launch", start: held.open, pending: held.answer}
	racers := []*composedRacer{
		home,
		f.outsideRacer("first outside team", &teams[0], source.Key, slot),
		f.outsideRacer("second outside team", &teams[1], source.Key, slot),
	}
	if atOnce {
		start := make(chan struct{})
		var ready sync.WaitGroup
		for _, racer := range racers {
			ready.Add(1)
			go func() {
				ready.Done()
				<-start
				racer.start()
			}()
		}
		ready.Wait()
		close(start)
	} else {
		racers = append([]*composedRacer{racers[first]}, slices.Delete(slices.Clone(racers), first, first+1)...)
		order := f.queueRacers(source.Key, racers)
		composedCapture(t, name+"-queue.json", map[string]any{"first": racers[0].name, "backends": order})
	}
	winner := -1
	var grant composedGrant
	for i, racer := range racers {
		racer.answer = testwait.Receive(t, "the answer to the take of the "+racer.name, racer.pending)
		composedCapture(t, fmt.Sprintf("%s-racer-%d.json", name, i), map[string]any{
			"racer": racer.name, "status": racer.answer.status, "body": string(racer.answer.body),
		})
		if racer.answer.err != nil {
			t.Fatalf("the take of the %s failed: %v", racer.name, racer.answer.err)
		}
		if racer.answer.status != http.StatusOK {
			continue
		}
		if winner >= 0 {
			t.Fatalf("both the %s and the %s took the task %s of %s: %s and %s", racers[winner].name, racer.name, slot.Key, source.Key,
				racers[winner].answer.body, racer.answer.body)
		}
		if err := json.Unmarshal(racer.answer.body, &grant); err != nil || grant.Attempt == "" || grant.Task != slot.Key ||
			racer.team != nil && grant.TeamRun != racer.team.run {
			t.Fatalf("the take of the %s answered %s, want a grant of %s for its team (%v)", racer.name, racer.answer.body, slot.Key, err)
		}
		winner = i
	}
	if winner < 0 {
		t.Fatalf("no take holds the task %s of %s: %+v", slot.Key, source.Key, racers)
	}
	if !atOnce && winner != 0 {
		t.Fatalf("the %s queued first lost the task %s of %s to the %s", racers[0].name, slot.Key, source.Key, racers[winner].name)
	}
	for i, racer := range racers {
		if i == winner {
			continue
		}
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if racer.answer.status != http.StatusConflict || json.Unmarshal(racer.answer.body, &refusal) != nil ||
			refusal.Code != "RUN_REPORT_CONFLICT" || !strings.Contains(refusal.Error, "held by team run "+grant.TeamRun) {
			t.Fatalf("the refused take of the %s answered HTTP %d %s, want a conflict naming team run %s", racer.name, racer.answer.status, racer.answer.body, grant.TeamRun)
		}
	}
	taken := f.workflow("race-held", source.Key)
	if now := taken.slot(t, "work"); now.Attempt != grant.Attempt || now.TeamRun != grant.TeamRun {
		t.Fatalf("Dispatch shows %s held as %+v after the race, want grant %+v", slot.Key, now, grant)
	}
	var w composedWorker
	executing := source.Key
	f.home.admitted(source.Key)
	f.home.ready(source.Key)
	if racers[winner].team == nil {
		w = f.worker(f.home, source.Key, claim.RoleImplementer)
	} else {
		executing = racers[winner].team.issue
		w = f.worker(f.other, source.Key, claim.RoleImplementer)
	}
	f.assertStart(w, source.Key, f.workflow("race-winner-started", source.Key).slot(t, "work"))
	if issue, ok := w.start.Claim.Issue(); !ok || issue != executing || w.start.Attempt != grant.Attempt {
		t.Fatalf("the winning %s's work ran as %s attempt %s, want team %s attempt %s", racers[winner].name, w.start.Claim, w.start.Attempt, executing, grant.Attempt)
	}
	head := f.gitHome.Commit(t, name, map[string]string{"work.txt": "work of the race winner\n"}, "Produce the race winner's work")
	receipt := f.report(w, report.Facts{Summary: "Finished the raced task", Commit: head, Body: `{}`})
	f.completed("race-result", source.Key, w, receipt)
	f.assertSingleWorkerReport(name+"-race-result", receipt)
	f.raceLosersIdle(source.Key, racers, winner, grant, receipt, held)
	f.finish([]composedWorkerStart{w.start}, []report.Receipt{receipt})
}

func (f *composedOutside) raceLosersIdle(issue string, racers []*composedRacer, winner int, grant composedGrant, receipt report.Receipt, held *composedHeldTake) {
	f.t.Helper()
	if racers[winner].team != nil {
		f.noWorker(f.home, issue, "the home daemon started work after losing the race")
	}
	for _, launch := range f.workerRuntimes[f.other].launchesFor(issue) {
		if racers[winner].team == nil || launch.teamIssue != racers[winner].team.issue || launch.attempt != grant.Attempt || launch.teamRun != grant.TeamRun {
			f.t.Fatalf("a losing side launched %s for %s under team %s attempt %s", launch.spec.Claim, issue, launch.teamIssue, launch.attempt)
		}
	}
	if n := held.count(); n != 1 {
		f.t.Fatalf("the home daemon sent %d takes of %s, want its one raced take", n, issue)
	}
	var reports int
	var work []string
	for _, attempt := range f.takeAttempts(f.workflow("race-losers", issue)) {
		if attempt.TaskKey == composedPlanTask {
			continue
		}
		work = append(work, attempt.ID)
		if attempt.Report != nil {
			reports++
			if attempt.ID != grant.Attempt || attempt.Report.ID != receipt.ID {
				f.t.Fatalf("attempt %s of %s holds report %s, want only the winner's %s", attempt.ID, issue, attempt.Report.ID, receipt.ID)
			}
		}
	}
	if len(work) != 1 || work[0] != grant.Attempt || reports != 1 {
		f.t.Fatalf("the race left attempts %v with %d reports on %s, want only the winner's %s", work, reports, issue, grant.Attempt)
	}
}

func (f *composedOutside) noLaunchWhileReleased(watch *composedReconcileWatch, holder composedTeam, issue string, home, mark int) {
	f.t.Helper()
	opened := func() bool {
		for _, record := range f.proxy.arrivedSince(mark) {
			if record.Method == http.MethodPost && record.Status == http.StatusOK &&
				record.Route == "/api/v2/issues/"+issue+"/tasks/"+composedPlanTask+"/release/open" {
				return true
			}
		}
		return false
	}
	var released time.Time
	var reads int64
	var launch *composedLaunch
	running, proven := false, false
	settled := testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		if launches := f.workerRuntimes[f.home].launchesFor(issue); len(launches) > home {
			launch = &launches[home]
			running, proven = !f.processesEnded(holder.issue, issue), opened()
			return true
		}
		if released.IsZero() {
			if view := f.workflow("release-window", issue); view.PlanTask != nil && view.PlanTask.Attempt == "" && view.PlanTask.Ready {
				released, reads = time.Now(), watch.readsOf(issue)
			}
			return false
		}
		return watch.readsOf(issue) > reads && time.Since(released) >= 2*time.Second
	})
	if launch != nil {
		f.t.Fatalf("the home daemon launched task %s attempt %s for %s after team run %s of %s released its plan task and before another team took it (holder process still running %t, process-end proof given %t)",
			launch.task, launch.attempt, issue, holder.run, holder.issue, running, proven)
	}
	if !settled {
		f.t.Fatalf("UNKNOWN: the plan task of %s did not open to takers, or the home daemon did not read %s after it opened", issue, issue)
	}
}
