package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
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

type taskFinishedPayload struct {
	Kind   string  `json:"kind"`
	End    taskEnd `json:"taskFinished"`
	Reason string  `json:"reason"`
}

func taskEnds(published []listenerPublish) ([]taskEnd, error) {
	var ends []taskEnd
	for _, entry := range published {
		if entry.Payload == "" {
			continue
		}
		var notice taskFinishedPayload
		if err := json.Unmarshal([]byte(entry.Payload), &notice); err != nil {
			return nil, fmt.Errorf("decode notice at %s: %w", entry.DedupeKey, err)
		}
		if notice.Kind == taskFinishedKind {
			ends = append(ends, notice.End)
		}
	}
	return ends, nil
}

func newTaskFinishedRig(t *testing.T, configure ...func(*ownerStepsRig)) *ownerStepsRig {
	t.Helper()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, configure...)
	recordOutboxWrites(t, r.st.Pool())
	return r
}

func TestOneTaskFinishedPerTaskDoneOrCancelled(t *testing.T) {
	t.Parallel()
	r := newTaskFinishedRig(t)
	plan := &tasksRig{ownerStepsRig: r}
	p := tasksPlan{
		order: []string{"a", "removed", "stopped", "join"},
		needs: map[string][]string{"removed": {"a"}, "stopped": {"a"}, "join": {"removed", "stopped"}},
		steps: map[string]string{"a": "planner implementer tester reviewer", "removed": "implementer tester", "stopped": "implementer tester", "join": "implementer tester"},
	}
	register := func(doc stored) {
		t.Helper()
		if status, body := r.registerPlan(doc.id, doc.version); status != http.StatusOK {
			t.Fatalf("register_plan version %d = %d %s, want 200", doc.version, status, body)
		}
	}
	doc := r.upload("plan.md", plan.planText(p), "")
	register(doc)
	r.openGate(phase.Planning)

	p.order = []string{"a", "stopped", "join"}
	p.needs["join"] = []string{"stopped"}
	register(r.upload("plan.md", plan.planText(p), r.live(doc.id).Token))
	architect := r.worker(claim.RoleArchitect)
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
		"grantId": architect.grant(), "issue": r.key, "task": "stopped",
	}, false)
	if status != http.StatusOK {
		t.Fatalf("stop_task = %d %s, want 200", status, body)
	}
	states := plan.taskStates()
	if _, present := states["removed"]; present || states["stopped"] != "stopped" {
		t.Fatalf("task states after plan registration and stop_task = %v, want removed absent and stopped stopped", states)
	}
	stops := writtenNotices(t, r.st.Pool(), r.key, "task-stopped")
	if len(stops) != 1 || stops[0].StoppedBy != architect.token {
		t.Errorf("task-stopped rows = %+v, want one naming %s as the stopper", stops, architect.token)
	}

	topic := notify.RoleTopicPrefix + string(architect.token)
	read := func() []taskEnd {
		t.Helper()
		ends, err := taskEnds(r.notices.acceptedOn(topic))
		if err != nil {
			t.Fatal(err)
		}
		return ends
	}
	writes := func() int { return len(writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind)) }
	checkNotices := func(stage string, written int, want []taskEnd) {
		t.Helper()
		if written != len(want) {
			t.Errorf("after %s, wrote %d task-finished notices, want %d", stage, written, len(want))
		} else {
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, stage+" on the architect's topic", func() bool {
				return len(read()) >= len(want)
			})
		}
		if got := read(); !slices.Equal(got, want) {
			t.Errorf("after %s, task-finished notices on %s = %+v, want %+v", stage, topic, got, want)
		}
	}
	want := []taskEnd{{"removed", 1, "cancelled"}, {"stopped", 1, "cancelled"}}
	writtenBeforeSteps := writes()
	checkNotices("the cancellations", writtenBeforeSteps, want)

	checkPhaseFinished := func(ended phase.Phase) {
		t.Helper()
		rows := writtenNotices(t, r.st.Pool(), r.key, "phase-finished")
		if !slices.ContainsFunc(rows, func(row record.Notice) bool { return row.Phase == ended }) {
			t.Errorf("phase-finished rows = %+v, want a row for the completed %s phase", rows, ended)
		}
	}
	for _, step := range []struct {
		role string
		from phase.Phase
		next phase.Phase
	}{
		{"planner", phase.Planning, phase.Implementing},
		{"implementer", phase.Implementing, phase.Testing},
		{"tester", phase.Testing, phase.Reviewing},
	} {
		r.runStep(step.role, answerPass, step.next)
		checkPhaseFinished(step.from)
		if got := writes(); got != writtenBeforeSteps {
			t.Errorf("task-finished rows after %s = %d, want unchanged at %d", step.role, got, writtenBeforeSteps)
		}
	}
	r.runStep("reviewer", answerPass, phase.Held)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "task a to reach done", func() bool {
		return plan.taskStates()["a"] == "done"
	})
	checkPhaseFinished(phase.Reviewing)
	checkNotices("task a reached done", writes(), append(want, taskEnd{"a", 1, "done"}))
}

func TestTheMergeThatClosesTheRootStillTellsItsLastTask(t *testing.T) {
	t.Parallel()
	var deferNotice atomic.Bool
	var deferred atomic.Int64
	deferNotice.Store(true)
	r := newTaskFinishedRig(t, func(r *ownerStepsRig) {
		r.cfg.Linger = time.Hour
		r.tune = func(o *overrides) {
			o.holdOutbox = func(row record.OutboxRow) bool {
				if !deferNotice.Load() || row.Kind != record.OutboxKindNotice {
					return false
				}
				var notice taskFinishedPayload
				if err := json.Unmarshal(row.Payload, &notice); err != nil || notice.Kind != taskFinishedKind {
					return false
				}
				deferred.CompareAndSwap(0, row.ID)
				return true
			}
		}
	})
	architect := r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	want := []taskEnd{{"a", 1, "done"}}
	var toldAtStop atomic.Bool
	var firstStop sync.Once
	r.rt.HoldStop(func(loc runtime.Locator) {
		if loc.Claim == architect.token {
			firstStop.Do(func() {
				ends, err := taskEnds(r.notices.acceptedOn(topic))
				toldAtStop.Store(err == nil && slices.Equal(ends, want))
			})
		}
	})
	r.givePlan("implementer", "reviewer")
	r.openGate(phase.Implementing)
	r.walkSteps([]string{"implementer", "reviewer"})
	r.waitPhase(phase.Done)
	plan := &tasksRig{ownerStepsRig: r}
	if states := plan.taskStates(); states["a"] != "done" {
		t.Fatalf("after the closing merge, task states = %v, want a done", states)
	}
	if notices := writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind); len(notices) != 1 {
		t.Fatalf("the closing merge wrote %d task-finished notices, want one", len(notices))
	}
	var closing int64
	var count int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*), coalesce(min(id), 0)
		from outbox_written where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'end_session' and payload->>'role' = 'architect'`, r.key).Scan(&count, &closing); err != nil {
		t.Fatalf("read the architect's end_session row after the merge: %v", err)
	}
	if count != 1 {
		t.Fatalf("the closing merge wrote %d architect end_session rows, want one", count)
	}
	var stopped, held bool
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the closing architect's row to wait for the notice or to stop the architect", func() bool {
		if deferred.Load() == 0 {
			return false
		}
		stopped = storedClaimState(t, r.st.Pool(), architect.token) == supervise.StateQueued
		if !stopped {
			held = taskFinishedHoldsClose(t, r, closing, deferred.Load())
		}
		return stopped || held
	})
	deferNotice.Store(false)
	architect.waitState(supervise.StateQueued)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the deferred notice row to finish", func() bool {
		var pending bool
		if err := r.st.Pool().QueryRow(t.Context(), "select exists(select 1 from outbox where id = $1)", deferred.Load()).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	got, err := taskEnds(r.notices.acceptedOn(topic))
	if err != nil {
		t.Fatal(err)
	}
	if !held || stopped || !toldAtStop.Load() || !slices.Equal(got, want) {
		for _, line := range loggedMessages(t, r.logs.String(), "outbox notice finished undelivered") {
			if line["kind"] == taskFinishedKind {
				t.Logf("task-finished delivery: %v", line)
			}
		}
		t.Fatalf("closing merge: end_session held=%t, architect stopped before release=%t, notice accepted at stop=%t, notice row=%d, published=%+v; want exactly one done notice before the architect stops",
			held, stopped, toldAtStop.Load(), deferred.Load(), got)
	}
}

func taskFinishedHoldsClose(t *testing.T, r *ownerStepsRig, closing, notice int64) bool {
	t.Helper()
	now := time.Now().UTC()
	var waits bool
	err := store.TransactWith(t.Context(), r.st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var busy bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where issue = $1 and id <> $2 and lease_until > $3)`,
			r.key, notice, now).Scan(&busy); err != nil || busy {
			return err
		}
		held, err := r.records.HeldRows(ctx, tx, r.cfg.Project, r.key, now)
		if err != nil {
			return err
		}
		waits = slices.ContainsFunc(held, func(row record.HeldRow) bool { return row.ID == closing && row.WaitsOn == notice })
		return nil
	})
	if err != nil {
		t.Fatalf("read whether the architect's end_session waits for the notice without another live lease: %v", err)
	}
	return waits
}

func TestASecondWriteOfAnEndTellsNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := t.Context()
	records := record.NewStore()
	issue := podIssueRecord()
	putOutboxIssue(t, pool, records, issue)
	const firstReason = "waiting for the fixture"
	const restartReason = "the dependency moved"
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
		for _, reason := range []string{firstReason, "the repeated stop has a different reason"} {
			if err := records.MoveTask(ctx, tx, a, record.TaskPlace{}, record.TaskDone); err != nil {
				return err
			}
			if err := records.StopTask(ctx, tx, b, reason); err != nil {
				return err
			}
		}
		if err := records.MoveTask(ctx, tx, b, record.TaskPlace{}, record.TaskWaiting); err != nil {
			return err
		}
		if err := records.StopTask(ctx, tx, b, restartReason); err != nil {
			return err
		}
		return records.DeleteTasks(ctx, tx, issue.Key, issue.Generation, []string{"b"})
	}); err != nil {
		t.Fatal(err)
	}
	rows := textRows(t, pool, `select payload::text from outbox where issue = $1 and kind = 'notice'
		and payload->>'kind' = $2 order by id`, issue.Key, taskFinishedKind)
	want := []taskEnd{{"a", 1, "done"}, {"b", 1, "cancelled"}, {"b", 1, "cancelled"}}
	if len(rows) != len(want) {
		t.Fatalf("task-finished rows = %v, want three: task a done once and task b stopped twice", rows)
	}
	reasons := []string{"", firstReason, restartReason}
	for i, raw := range rows {
		var notice taskFinishedPayload
		if err := json.Unmarshal([]byte(raw), &notice); err != nil {
			t.Fatalf("decode task-finished row %d: %v", i, err)
		}
		if notice.End != want[i] {
			t.Errorf("task-finished row %d = %+v, want %+v", i, notice.End, want[i])
		}
		reason := reasons[i]
		if reason != "" && !strings.Contains(notice.Reason, reason) {
			t.Errorf("task-finished stop row %d reason = %q, want it to include the recorded reason %q", i, notice.Reason, reason)
		}
	}
}
