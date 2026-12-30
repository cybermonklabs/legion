package daemon

// Scratch runtime probe (INFRA-9179, DroppingRig3). Not for merge. It counts what the native issue
// worker reads and applies while the receiver does not acknowledge an event: the event ids read, the
// workflow reads, the applies per minute and their errors, and the consumer's pending counts.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type nonAckCount struct {
	mu        sync.Mutex
	ids       map[string]int
	snapshots int
	applies   []time.Time
	errs      map[string]int
	// acceptPlans makes the stand-in take the default plan write, as Dispatch takes it.
	acceptPlans bool
}

func newNonAckCount() *nonAckCount {
	return &nonAckCount{ids: map[string]int{}, errs: map[string]int{}}
}

func (c *nonAckCount) id(who, key string, id int64, found bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ids[fmt.Sprintf("%s:%s/%d found=%v err=%v", who, key, id, found, err)]++
}

func (c *nonAckCount) snapshot() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snapshots++
}

func (c *nonAckCount) applied(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.applies = append(c.applies, time.Now())
	if err != nil {
		text := err.Error()
		if len(text) > 300 {
			text = text[:300]
		}
		c.errs[text]++
	}
}

func (c *nonAckCount) summary(since time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	applies := 0
	for _, at := range c.applies {
		if !at.Before(since) {
			applies++
		}
	}
	minutes := time.Since(since).Minutes()
	rate := 0.0
	if minutes > 0 {
		rate = float64(applies) / minutes
	}
	return fmt.Sprintf("ids read %v; workflow reads %d; applies %d since the publish (%.1f per minute); apply errors %v",
		c.ids, c.snapshots, applies, rate, c.errs)
}

type countingTaskDispatch struct {
	*droppingTaskDispatch
	count *nonAckCount
}

func (c *countingTaskDispatch) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	c.count.snapshot()
	return c.droppingTaskDispatch.WorkflowSnapshot(ctx, key)
}

func (c *countingTaskDispatch) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	raw, found, err := c.droppingDispatch.IssueEvent(ctx, key, id)
	c.count.id("worker", key, id, found, err)
	return raw, found, err
}

func (c *countingTaskDispatch) PutTaskPlan(ctx context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	if c.count.acceptPlans {
		return dispatch.WorkflowPlan{ID: id, Source: write.Source}, nil
	}
	return c.droppingTaskDispatch.PutTaskPlan(ctx, issue, id, write)
}

func TestProbeNativeLinksWithPlansTaken(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/8"
	const within = 60 * time.Second
	start := func(t *testing.T) (*issueReconcileRig, *nonAckCount) {
		count := newNonAckCount()
		count.acceptPlans = true
		rig := newIssueReconcileRig(t)
		rig.useCountingTaskIssueWorker(t, count)
		rig.refresh(t)
		return rig, count
	}
	report := func(t *testing.T, rig *issueReconcileRig, what string) {
		probeUntil(3*time.Second, func() bool { return len(linksOf(t, rig, reconcileRunning)) == 1 })
		rig.settleTaskAdmission(t)
		t.Logf("PROBE plans %s: links %+v, record %s", what, linksOf(t, rig, reconcileRunning), probeRecord(t, rig, reconcileRunning))
	}
	t.Run("the link alone", func(t *testing.T) {
		t.Parallel()
		rig, count := start(t)
		rig.receiveCounted(t, count, "plans link alone", rig.client.linkPullRequest(t, reconcileRunning, link), within)
		report(t, rig, "link alone")
	})
	for _, read := range []string{"level", "stale"} {
		t.Run("the gap read then both events, "+read, func(t *testing.T) {
			t.Parallel()
			rig, count := start(t)
			linkEvent := rig.client.linkPullRequest(t, reconcileRunning, link)
			var laterEvent intake.DispatchIssue
			if read == "level" {
				laterEvent = rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" })
			} else {
				laterEvent = rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
			}
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
			rig.settleTaskAdmission(t)
			t.Logf("PROBE plans %s after the read: links %+v, record %s", read, linksOf(t, rig, reconcileRunning), probeRecord(t, rig, reconcileRunning))
			rig.receiveCounted(t, count, "plans "+read+" link", linkEvent, within)
			rig.receiveCounted(t, count, "plans "+read+" later", laterEvent, within)
			report(t, rig, read+" after both events")
		})
	}
}

// useCountingTaskIssueWorker is useTaskIssueWorker with the counting client and apply.
func (r *issueReconcileRig) useCountingTaskIssueWorker(t *testing.T, count *nonAckCount) {
	t.Helper()
	w := r.w
	client := &countingTaskDispatch{droppingTaskDispatch: &droppingTaskDispatch{droppingDispatch: r.client}, count: count}
	w.dispatch = client
	w.bootStore = openOutboxStore(t, w.pool)
	life, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	w.life = life
	w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		err := w.recordEventPriorities(ctx, snapshot, hint)
		if err == nil {
			err = w.applyTaskSnapshot(ctx, snapshot, client, nil)
		}
		count.applied(err)
		return err
	})
	if err != nil {
		t.Fatalf("open the task issue queue: %v", err)
	}
	queue.life, queue.lifecycleHandlers = life, w.handlers
	w.taskIssues = queue
	w.admission.UseTaskReader(w.readAdmittedTask)
	w.admission.UseTaskAdmission(client.WorkflowSnapshot, w.wakeIssueReconcile)
	w.admission.UseTaskWorkReadiness(w.taskWorkNeedsSlot)
	w.admission.UseTaskWaitOwnership(w.ownsStandingAdmissionWait)
}

// receiveCounted is receiveWithTaskWorker with a bounded wait: it logs the counts and the consumer's
// state when the acknowledgement comes or the wait ends, and reports whether it came.
func (r *issueReconcileRig) receiveCounted(t *testing.T, count *nonAckCount, what string, event intake.DispatchIssue, within time.Duration) bool {
	t.Helper()
	spec := intake.ConsumerSpec{Project: r.w.dispatchProject, AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond,
		Logger: r.w.log, PrepareRepository: r.w.prepareRepository,
		ReadDispatchEvent: func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
			raw, found, err := r.client.IssueEvent(ctx, key, id)
			count.id("consumer", key, id, found, err)
			return raw, found, err
		},
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the counted task issue receiver")}
	r.w.taskIssues.configureIntake(&spec)
	consumers, err := intake.OpenConsumers(t.Context(), r.stream, r.w.pool, spec)
	if err != nil {
		t.Fatalf("open the task issue receiver: %v", err)
	}
	defer consumers.Close()
	if err := consumers.StartDispatch(t.Context(), r.w.consumerHandlers()...); err != nil {
		t.Fatalf("start the task issue receiver: %v", err)
	}
	subject, envelope, eventID := r.envelopeOf(t, event)
	logStart := r.logs.Len()
	published := time.Now()
	ack, err := r.stream.Publish(t.Context(), subject, envelope)
	if err != nil {
		t.Fatalf("publish %s: %v", eventID, err)
	}
	stream, err := r.stream.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	name := "legion-go-" + r.w.dispatchProject + "-dispatch"
	state := ""
	acked := probeUntil(within, func() bool {
		consumer, err := stream.Consumer(t.Context(), name)
		if err != nil {
			state = "no consumer info: " + err.Error()
			return false
		}
		info := consumer.CachedInfo()
		state = fmt.Sprintf("ack floor %d (want %d), ack pending %d, pending %d, redelivered %d",
			info.AckFloor.Stream, ack.Sequence, info.NumAckPending, info.NumPending, info.NumRedelivered)
		return info.AckFloor.Stream >= ack.Sequence
	})
	t.Logf("PROBE nonack %s (%s, stream message %d): acknowledged %v after %s; %s; %s; logs: %s", what, eventID, ack.Sequence, acked,
		time.Since(published).Round(time.Millisecond), state, count.summary(published), logSummary(r.logs.String()[logStart:]))
	return acked
}

// logSummary counts the warning and error lines by message, with one error text each.
func logSummary(text string) string {
	type seen struct {
		n     int
		error string
	}
	lines := map[string]*seen{}
	for _, line := range strings.Split(text, "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		level, _ := entry["level"].(string)
		if level != "WARN" && level != "ERROR" {
			continue
		}
		msg, _ := entry["msg"].(string)
		key := level + " " + msg
		if lines[key] == nil {
			errText := fmt.Sprint(entry["error"])
			if len(errText) > 300 {
				errText = errText[:300]
			}
			lines[key] = &seen{error: errText}
		}
		lines[key].n++
	}
	keys := make([]string, 0, len(lines))
	for key := range lines {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("[%dx %s; error=%s]", lines[key].n, key, lines[key].error))
	}
	return strings.Join(parts, " ")
}

func TestProbeNativeNonAck(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/8"
	const within = 90 * time.Second
	t.Run("control: the link then a person's todo, the link received at Dispatch's later revision", func(t *testing.T) {
		t.Parallel()
		count := newNonAckCount()
		rig := newIssueReconcileRig(t)
		rig.useCountingTaskIssueWorker(t, count)
		rig.refresh(t)
		linkEvent := rig.client.linkPullRequest(t, reconcileRunning, link)
		todoEvent := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
		rig.receiveCounted(t, count, "control link", linkEvent, within)
		rig.receiveCounted(t, count, "control todo", todoEvent, within)
	})
	t.Run("the link alone, received at its own revision", func(t *testing.T) {
		t.Parallel()
		count := newNonAckCount()
		rig := newIssueReconcileRig(t)
		rig.useCountingTaskIssueWorker(t, count)
		rig.refresh(t)
		rig.receiveCounted(t, count, "link alone", rig.client.linkPullRequest(t, reconcileRunning, link), within)
	})
	t.Run("a retitle alone, received at its own revision", func(t *testing.T) {
		t.Parallel()
		count := newNonAckCount()
		rig := newIssueReconcileRig(t)
		rig.useCountingTaskIssueWorker(t, count)
		rig.refresh(t)
		rig.receiveCounted(t, count, "retitle alone", rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) {
			summary.Title = "renamed in Dispatch"
		}), within)
	})
	t.Run("the retitle of a waiting root alone, received at its own revision", func(t *testing.T) {
		t.Parallel()
		count := newNonAckCount()
		rig := newIssueReconcileRig(t)
		rig.useCountingTaskIssueWorker(t, count)
		rig.refresh(t)
		rig.receiveCounted(t, count, "waiting retitle alone", rig.client.move(t, reconcileWaiting, "title", func(summary *dispatch.IssueSummary) {
			summary.Title = "renamed in Dispatch"
		}), within)
	})
	t.Run("the controller's own todo of a stopped child", func(t *testing.T) {
		t.Parallel()
		const child = "CAPTURE-962"
		count := newNonAckCount()
		rig := newIssueReconcileRig(t)
		putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Tree: reconcileRunning, Parent: new(reconcileRunning), Project: "CAPTURE",
			Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C",
			LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
		rig.client.mu.Lock()
		rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: child, ResolvedRepo: "acme/widgets", Title: child,
			Status: "in_progress", Rank: "C", Parent: new(reconcileRunning), LastSeq: 1})
		rig.client.mu.Unlock()
		rig.useCountingTaskIssueWorker(t, count)
		rig.refresh(t)
		rig.receiveCounted(t, count, "root backlog", rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }), within)
		rig.receiveCounted(t, count, "root todo", rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" }), within)
		toTodo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
		todoEvent := rig.client.moveWith(t, child, "status", dispatch.Actor{Kind: "session", ID: "ses-controller"}, map[string]any{"status_role": "controller"}, toTodo)
		edited := rig.client.move(t, child, "status", func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" })
		rig.receiveCounted(t, count, "controller's own todo", todoEvent, within)
		rig.receiveCounted(t, count, "person's in_progress after it", edited, within)
		t.Logf("PROBE nonack child at the end: %s; listed %v", probeRecord(t, rig, child), slices.Clone(rig.client.listed))
	})
}
