package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskFinishedKind = "task-finished"

type taskEnd struct {
	Task       string `json:"task"`
	Generation uint64 `json:"generation"`
	Ended      string `json:"ended"`
}

func taskEnds(t *testing.T, published []listenerPublish) []taskEnd {
	t.Helper()
	var ends []taskEnd
	for _, entry := range published {
		var notice struct {
			Kind string  `json:"kind"`
			End  taskEnd `json:"taskFinished"`
		}
		if entry.Payload == "" {
			continue
		}
		if err := json.Unmarshal([]byte(entry.Payload), &notice); err != nil {
			t.Fatalf("decode notice at %s: %v", entry.DedupeKey, err)
		}
		if notice.Kind == taskFinishedKind {
			ends = append(ends, notice.End)
		}
	}
	return ends
}

func TestOneTaskFinishedPerTaskDoneOrCancelled(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	recordOutboxWrites(t, r.st.Pool())
	plan := &tasksRig{ownerStepsRig: r}
	p := tasksPlan{
		order: []string{"a", "removed", "stopped", "join"},
		needs: map[string][]string{"removed": {"a"}, "stopped": {"a"}, "join": {"removed", "stopped"}},
		steps: map[string]string{"a": "planner implementer tester reviewer", "removed": "implementer tester", "stopped": "implementer tester", "join": "implementer tester"},
	}
	doc := r.upload("plan.md", plan.planText(p), "")
	register := func(doc stored) {
		t.Helper()
		if status, body := r.registerPlan(doc.id, doc.version); status != http.StatusOK {
			t.Fatalf("register_plan version %d = %d %s, want 200", doc.version, status, body)
		}
	}
	register(doc)
	r.openGate(phase.Planning)

	p.order = []string{"a", "stopped", "join"}
	p.needs["join"] = []string{"stopped"}
	register(r.upload("plan.md", plan.planText(p), r.live(doc.id).Token))
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "task": "stopped",
	}, false)
	if status != http.StatusOK {
		t.Fatalf("stop_task = %d %s, want 200", status, body)
	}

	topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
	read := func() []taskEnd { return taskEnds(t, r.notices.acceptedOn(topic)) }
	want := []taskEnd{{"removed", 1, "cancelled"}, {"stopped", 1, "cancelled"}}
	writes := func() int { return len(writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind)) }
	if got := writes(); got != len(want) {
		t.Fatalf("the cancellation facts wrote %d task notices, want %d", got, len(want))
	}
	if old := writtenNotices(t, r.st.Pool(), r.key, "task-stopped"); len(old) != 0 {
		t.Fatalf("the cancellation facts also wrote a legacy stop notice: %+v", old)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "both cancellations on the architect's topic", func() bool {
		return len(read()) >= len(want)
	})
	if got := read(); !slices.Equal(got, want) {
		t.Fatalf("notices before task a's first completion = %+v, want %+v", got, want)
	}
	for _, step := range []struct {
		role string
		next phase.Phase
	}{
		{"planner", phase.Implementing}, {"implementer", phase.Testing}, {"tester", phase.Reviewing},
	} {
		r.runStep(step.role, answerPass, step.next)
		if got := writes(); got != len(want) {
			t.Fatalf("task-finished rows after %s = %d, want only the %d cancellations", step.role, got, len(want))
		}
	}
	r.runStep("reviewer", answerPass, phase.Held)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "task a to reach done", func() bool {
		for _, task := range r.d.state().Issues[r.key].Tasks {
			if task.ID == "a" {
				return task.State == string(record.TaskDone)
			}
		}
		return false
	})
	want = append(want, taskEnd{"a", 1, "done"})
	if got := writes(); got != len(want) {
		t.Fatalf("the end of task a left %d task notices, want %d", got, len(want))
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "done on the architect's topic", func() bool {
		return len(read()) >= len(want)
	})
	if got := read(); !slices.Equal(got, want) {
		t.Fatalf("task-finished notices on %s = %+v, want %+v", topic, got, want)
	}
}

func TestTheMergeThatClosesTheRootStillTellsItsLastTask(t *testing.T) {
	t.Parallel()
	var deferNotice atomic.Bool
	var deferred atomic.Int64
	deferNotice.Store(true)
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, func(r *ownerStepsRig) {
		r.cfg.Linger = time.Hour
		r.tune = func(o *overrides) {
			o.holdOutbox = func(row record.OutboxRow) bool {
				if row.Kind != record.OutboxKindNotice || !deferNotice.Load() {
					return false
				}
				var notice record.Notice
				if err := json.Unmarshal(row.Payload, &notice); err != nil || notice.Kind != taskFinishedKind {
					return false
				}
				deferred.Store(row.ID)
				return true
			}
		}
	})
	architect := r.token(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect)
	var stoppedAfterNotice atomic.Bool
	r.rt.HoldSuspend(func(loc runtime.Locator) {
		if loc.Claim == architect {
			stoppedAfterNotice.Store(slices.ContainsFunc(r.notices.acceptedOn(topic), func(p listenerPublish) bool {
				return p.Message == noticeSummary(taskFinishedKind, r.key)
			}))
		}
	})
	r.givePlan("implementer", "reviewer")
	r.openGate(phase.Implementing)
	r.walkSteps([]string{"implementer", "reviewer"})
	r.waitPhase(phase.Done)
	const architectStop = `select coalesce(min(id), 0) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'suspend' and payload->>'role' = 'architect'`
	var stopped, held bool
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the close suspension to be held or to suspend the architect", func() bool {
		stopped = r.d.claim(architect).State == string(supervise.StateSuspended)
		var suspension int64
		if err := r.st.Pool().QueryRow(t.Context(), architectStop, r.key).Scan(&suspension); err != nil {
			t.Fatal(err)
		}
		for _, row := range r.d.state().HeldOutboxRows {
			held = held || deferred.Load() != 0 && row.ID == suspension && row.WaitsOn == deferred.Load()
		}
		return stopped || held
	})
	deferNotice.Store(false)
	r.worker(claim.RoleArchitect).waitState(supervise.StateSuspended)
	if id := deferred.Load(); id != 0 {
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the held notice to finish", func() bool {
			var pending bool
			if err := r.st.Pool().QueryRow(t.Context(), "select exists(select 1 from outbox where id = $1)", id).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			return !pending
		})
	}
	got := taskEnds(t, r.notices.acceptedOn(topic))
	if !held || stopped || !stoppedAfterNotice.Load() || !slices.Equal(got, []taskEnd{{"a", 1, "done"}}) {
		for _, line := range loggedMessages(t, r.logs.String(), "outbox notice finished undelivered: its architect stopped with its finished tree") {
			if line["kind"] == taskFinishedKind {
				t.Logf("task-finished discard: %v", line)
			}
		}
		t.Fatalf("closing merge: suspension held=%t, architect suspended before release=%t, notice accepted at suspension=%t, notice row=%d, published=%+v; want one done notice before suspension",
			held, stopped, stoppedAfterNotice.Load(), deferred.Load(), got)
	}
}

func TestASecondWriteOfAnEndTellsNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := t.Context()
	records := record.NewStore()
	issue := podIssueRecord()
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
			Source: record.PlanSourceOwner, ArtifactID: "task-finished-doc", GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()},
			[]record.PlanTask{
				{Issue: issue.Key, Generation: issue.Generation, Task: "a", State: record.TaskWaiting},
				{Issue: issue.Key, Generation: issue.Generation, Task: "b", State: record.TaskWaiting},
			}, nil); err != nil {
			return err
		}
		a := storedTaskID(t, tx, records, issue.Key, issue.Generation, "a")
		b := storedTaskID(t, tx, records, issue.Key, issue.Generation, "b")
		for range 2 {
			if err := records.MoveTask(ctx, tx, a, record.TaskPlace{}, record.TaskDone); err != nil {
				return err
			}
			if err := records.StopTask(ctx, tx, b, "first reason"); err != nil {
				return err
			}
		}
		if err := records.MoveTask(ctx, tx, b, record.TaskPlace{}, record.TaskWaiting); err != nil {
			return err
		}
		if err := records.StopTask(ctx, tx, b, "second reason"); err != nil {
			return err
		}
		return records.DeleteTasks(ctx, tx, issue.Key, issue.Generation, []string{"b"})
	}); err != nil {
		t.Fatal(err)
	}
	rows := noticesOfKind(t, pool, issue.Key, taskFinishedKind)
	want := []string{fmt.Sprintf("Task a of %s is done.", issue.Key), "first reason", "second reason"}
	if len(rows) != len(want) {
		t.Fatalf("task-finished notices = %v, want three: task a done once and task b stopped twice", rows)
	}
	for i, row := range rows {
		if !strings.Contains(row.Reason, want[i]) {
			t.Errorf("task-finished notice %d says %q, want it to include %q", i, row.Reason, want[i])
		}
	}
}
