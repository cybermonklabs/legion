package workflowcore_test

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	joinOldHead              = "1111111111111111111111111111111111111111"
	joinTaskHead             = "2222222222222222222222222222222222222222"
	joinWorkHead             = "3333333333333333333333333333333333333333"
	joinAttestationHead      = "4444444444444444444444444444444444444444"
	joinOtherAttestationHead = "5555555555555555555555555555555555555555"
)

type joinAtEnqueue struct {
	issue  string
	branch record.TaskBranch
	head   string
	inputs map[string]string
}

// joinObservingEngine reads the real task row through the transaction passed to Enqueue,
// before delegating the actual outbox write to the engine.
type joinObservingEngine struct {
	workflowcore.Engine
	records *record.Postgres
	joins   []joinAtEnqueue
}

func (e *joinObservingEngine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	if branch, ok := payload.(record.TaskBranch); ok {
		plan, err := e.records.Plan(ctx, tx, issue, branch.Generation)
		if err != nil {
			return err
		}
		task, found := plan.TaskOf(branch.Task)
		if !found {
			return fmt.Errorf("task %s of %s was absent when its branch was enqueued", branch.Task, issue)
		}
		e.joins = append(e.joins, joinAtEnqueue{issue: issue, branch: branch, head: task.JoinedHead, inputs: task.JoinedInputs})
	}
	return e.Engine.Enqueue(ctx, tx, issue, payload)
}

// runObservedJoin scripts only the join effect and wait. It leaves the loaded joined heads
// untouched, so Save cannot write the snapshot on behalf of the join carrier.
func runObservedJoin(t *testing.T, join workflow.Join) (*rig, joinAtEnqueue) {
	t.Helper()
	r := newRig(t, phase.Implementing, nil)
	records := record.NewStore()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true,
			contractTask{id: "upstream", roles: []string{"implementer"}},
			contractTask{id: "reviewer", needs: []string{"upstream"}, roles: []string{"tester", "reviewer"}},
			contractTask{id: "default", needs: []string{"upstream"}, roles: []string{"planner", "implementer"}},
		); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "upstream", contractStep(1), record.TaskDone); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "reviewer", contractStep(2), record.TaskDone); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "default", contractStep(2), record.TaskRunning); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "upstream", joinWorkHead); err != nil {
			return err
		}
		for _, a := range []record.Attestation{
			{Issue: issueKey, Generation: 7, Task: "upstream", Attester: "reviewer", Position: 1, Entry: 1, SourceHead: joinWorkHead, ReadHead: joinAttestationHead, Verdict: "pass"},
			{Issue: issueKey, Generation: 7, Task: "upstream", Attester: "reviewer", Position: 2, Entry: 1, SourceHead: joinWorkHead, ReadHead: joinOtherAttestationHead, Verdict: "pass"},
		} {
			if err := records.PutAttestation(ctx, tx, a); err != nil {
				return err
			}
		}
		return records.SetJoinedHeads(ctx, tx, issueKey, 7, "default", joinTaskHead, map[string]string{
			"head:default": joinOldHead,
			"upstream":     "old-covered-work",
		})
	})
	flow := &joinObservingEngine{
		Engine:  engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core),
		records: records,
	}
	step := func(s workflow.State, _ workflow.Event) (workflow.State, []workflow.Effect) {
		next := clone(t, s)
		found := false
		for i := range next.Tasks {
			if next.Tasks[i].ID == "default" {
				next.Tasks[i].Wait = workflow.WaitJoin
				next.Tasks[i].JoinAttempt++
				found = true
				break
			}
		}
		if !found {
			t.Fatal("the loaded plan has no default task")
		}
		next.LastEffect++
		return next, []workflow.Effect{{ID: next.LastEffect, Kind: workflow.EffectJoin, Join: join}}
	}
	runner := workflowcore.ScriptedRunner(r.facts, workflowcore.New(records, flow), step).WithClock(r.clock)
	if _, err := runner.Apply(t.Context(), issueKey, "observed-join", workflowcore.Event(issueKey, workflow.Event{})); err != nil {
		t.Fatalf("apply join: %v", err)
	}
	if len(flow.joins) != 1 {
		t.Fatalf("observed %d task branch enqueues, want 1", len(flow.joins))
	}
	return r, flow.joins[0]
}

func joinedAfterCommit(r *rig) record.PlanTask {
	r.t.Helper()
	var task record.PlanTask
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		plan, err := record.NewStore().Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		var found bool
		task, found = plan.TaskOf("default")
		if !found {
			return fmt.Errorf("the committed plan has no default task")
		}
		return nil
	})
	return task
}

// Omitting the snapshot write, or moving it after Enqueue, must fail at the
// transaction read inside Enqueue even if the final committed row is correct.
func TestGateJoinPersistsSnapshotBeforeTaskBranchEnqueue(t *testing.T) {
	t.Parallel()
	// The join carries a snapshot only; the carrier must retain the previously stored coverage.
	join := workflow.Join{
		Task: "default", Attempt: 1, Role: "implementer", Place: 2,
		Phase: workflow.Implementing, From: workflow.Testing, Reason: "input changed",
		Snapshot: workflow.GateSnapshot{Present: true, Head: joinTaskHead, Generation: 7,
			Compared: []workflow.Input{
				{Key: "attestation:upstream:reviewer:1", Head: joinAttestationHead},
				{Key: "attestation:upstream:reviewer:2", Head: joinOtherAttestationHead},
				{Key: "upstream", Head: joinWorkHead}},
			Needed: []workflow.Input{
				{Key: "attestation:upstream:reviewer:1", Head: joinAttestationHead},
				{Key: "attestation:upstream:reviewer:2", Head: joinOtherAttestationHead}}},
	}
	r, got := runObservedJoin(t, join)
	wantInputs := map[string]string{
		"head:default":          joinOldHead,
		"upstream":              "old-covered-work",
		"gate-join:@generation": "7",
		"gate-join:@head":       joinTaskHead,
		"gate-join:upstream":    joinWorkHead,
		"gate-join:attestation:upstream:reviewer:1": joinAttestationHead,
		"gate-need:attestation:upstream:reviewer:1": joinAttestationHead,
		"gate-join:attestation:upstream:reviewer:2": joinOtherAttestationHead,
		"gate-need:attestation:upstream:reviewer:2": joinOtherAttestationHead,
	}
	if got.issue != issueKey || got.head != joinTaskHead || !reflect.DeepEqual(got.inputs, wantInputs) {
		t.Errorf("task row at enqueue = issue %q, head %q, inputs %v; want issue %q, head %q, inputs %v", got.issue, got.head, got.inputs, issueKey, joinTaskHead, wantInputs)
	}
	if task := joinedAfterCommit(r); task.JoinedHead != joinTaskHead || !reflect.DeepEqual(task.JoinedInputs, wantInputs) {
		t.Errorf("committed task head %q and inputs %v, want %q and %v", task.JoinedHead, task.JoinedInputs, joinTaskHead, wantInputs)
	}
	wantBranch := record.TaskBranch{Generation: 7, Task: "default", Attempt: 1, Heads: map[string]string{
		"attestation:upstream:reviewer:1": joinAttestationHead,
		"attestation:upstream:reviewer:2": joinOtherAttestationHead,
	}}
	if !reflect.DeepEqual(got.branch, wantBranch) {
		t.Errorf("task branch at enqueue = %+v, want %+v", got.branch, wantBranch)
	}
	if rows := payloads[record.TaskBranch](r, record.TaskBranch{}.OutboxKind()); !reflect.DeepEqual(rows, []record.TaskBranch{wantBranch}) {
		t.Errorf("committed task branch rows = %+v, want %+v", rows, []record.TaskBranch{wantBranch})
	}
}

func TestJoinWithoutSnapshotLeavesJoinedHeadsUnchanged(t *testing.T) {
	t.Parallel()
	r, got := runObservedJoin(t, workflow.Join{
		Task: "default", Attempt: 1, Role: "implementer", Place: 2,
		Phase: workflow.Implementing, From: workflow.Testing, Reason: "input changed",
	})
	wantInputs := map[string]string{"head:default": joinOldHead, "upstream": "old-covered-work"}
	if got.issue != issueKey || got.head != joinTaskHead || !reflect.DeepEqual(got.inputs, wantInputs) {
		t.Errorf("task row at enqueue = issue %q, head %q, inputs %v; want issue %q, head %q, inputs %v", got.issue, got.head, got.inputs, issueKey, joinTaskHead, wantInputs)
	}
	if task := joinedAfterCommit(r); task.JoinedHead != joinTaskHead || !reflect.DeepEqual(task.JoinedInputs, wantInputs) {
		t.Errorf("committed task head %q and inputs %v, want %q and %v", task.JoinedHead, task.JoinedInputs, joinTaskHead, wantInputs)
	}
	wantBranch := record.TaskBranch{Generation: 7, Task: "default", Attempt: 1}
	if !reflect.DeepEqual(got.branch, wantBranch) {
		t.Errorf("task branch at enqueue = %+v, want %+v", got.branch, wantBranch)
	}
	if rows := payloads[record.TaskBranch](r, record.TaskBranch{}.OutboxKind()); !reflect.DeepEqual(rows, []record.TaskBranch{wantBranch}) {
		t.Errorf("committed task branch rows = %+v, want %+v", rows, []record.TaskBranch{wantBranch})
	}
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and task = 'default' and start_reason = 'input changed'
		and step_wait_from = 'testing' and start_moved_back`, issueKey); n != 1 {
		t.Errorf("tasks keeping the join's start = %d, want 1", n)
	}
}

func TestGateCarrierRejectsStaleHeadAndDuplicateInputs(t *testing.T) {
	join := workflow.Join{Task: "default", Attempt: 1, Role: "implementer", Place: 2, Phase: workflow.Implementing,
		Snapshot: workflow.GateSnapshot{Present: true, Head: joinTaskHead, Generation: 7,
			Compared: []workflow.Input{{Key: "attestation:upstream:reviewer:1", Head: joinAttestationHead},
				{Key: "attestation:upstream:reviewer:2", Head: joinOtherAttestationHead}, {Key: "upstream", Head: joinWorkHead}},
			Needed: []workflow.Input{{Key: "attestation:upstream:reviewer:1", Head: joinAttestationHead},
				{Key: "attestation:upstream:reviewer:2", Head: joinOtherAttestationHead}}}}
	r, _ := runObservedJoin(t, join)
	before := joinedAfterCommit(r)
	for _, tc := range []struct {
		name    string
		change  func(*workflow.Join)
		want    string
		unready bool
	}{
		{"stale head with input running", func(j *workflow.Join) { j.Snapshot.Head = joinOldHead }, "no longer names its waiting task", true},
		{"duplicate compared", func(j *workflow.Join) { j.Snapshot.Compared = append(j.Snapshot.Compared, j.Snapshot.Compared[0]) }, "duplicate input key", false},
		{"duplicate needed", func(j *workflow.Join) { j.Snapshot.Needed = append(j.Snapshot.Needed, j.Snapshot.Needed[0]) }, "duplicate input key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := join
			bad.Snapshot.Compared = append([]workflow.Input(nil), join.Snapshot.Compared...)
			bad.Snapshot.Needed = append([]workflow.Input(nil), join.Snapshot.Needed...)
			tc.change(&bad)
			tx, err := r.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if tc.unready {
				if err := standTask(t.Context(), tx, "upstream", contractStep(1), record.TaskRunning); err != nil {
					t.Fatal(err)
				}
			}
			records := record.NewStore()
			plan, err := records.Plan(t.Context(), tx, issueKey, 7)
			if err != nil || plan == nil {
				t.Fatalf("read plan: %v", err)
			}
			upstream, found := plan.TaskOf("upstream")
			wantState := record.TaskDone
			if tc.unready {
				wantState = record.TaskRunning
			}
			if !found || upstream.State != wantState {
				t.Fatalf("upstream = %+v, found %t; want state %s", upstream, found, wantState)
			}
			evidence, err := records.Attestations(t.Context(), tx, issueKey, 7)
			if err != nil {
				t.Fatalf("read attestations: %v", err)
			}
			if inputs, ready := plan.ReadInputs("default", evidence); ready == tc.unready {
				t.Fatalf("ReadInputs = %v, ready %t; want ready %t", inputs, ready, !tc.unready)
			}
			err = r.adapter().Carry(t.Context(), tx, issueKey, 0, workflow.Effect{Kind: workflow.EffectJoin, Join: bad})
			_ = tx.Rollback(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("carry = %v, want %q", err, tc.want)
			}
			after := joinedAfterCommit(r)
			if after.JoinedHead != before.JoinedHead || !reflect.DeepEqual(after.JoinedInputs, before.JoinedInputs) {
				t.Fatalf("refused carry changed joined state from %+v to %+v", before, after)
			}
		})
	}
}

func TestDeployedJoinEffectReplaysFromCoreEvents(t *testing.T) {
	r := newRig(t, phase.Implementing, nil)
	const key = "old-join-effect"
	const oldEffects = `[{"Part":"workflow","Issue":"LEGION-208","Workflow":{"ID":7,"Kind":"join","Join":{"Task":"default","Attempt":2,"Role":"tester","Place":3,"Phase":"testing","From":"implementing","Reason":"retry","Carried":false}}}]`
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into core_events (core, subject, key, at, source_at, effects) values ($1,$2,$3,42,0,$4::jsonb)`,
			workflowcore.Name, issueKey, key, oldEffects)
		return err
	})
	result := r.apply(key, workflow.NewSettle(99))
	effects := workflowEffects(result.Effects)
	want := workflow.Join{Task: "default", Attempt: 2, Role: "tester", Place: 3, Phase: workflow.Testing,
		From: workflow.Implementing, Reason: "retry"}
	if !result.Repeat || result.At != 42 || len(effects) != 1 || effects[0].ID != 7 ||
		effects[0].Kind != workflow.EffectJoin || !reflect.DeepEqual(effects[0].Join, want) {
		t.Fatalf("replayed result = %+v, want old join %+v", result, want)
	}
}

// joinedWriteObserver delegates to Postgres and counts actual joined-head writes made by Save.
type joinedWriteObserver struct {
	record.Store
	writes int
}

func (s *joinedWriteObserver) SetJoinedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, inputs map[string]string) error {
	s.writes++
	return s.Store.SetJoinedHeads(ctx, tx, issue, generation, task, head, inputs)
}

func requireLoadedJoinInputs(t *testing.T, label string, got []workflow.Input, want map[string]string) {
	t.Helper()
	actual := make(map[string]string, len(got))
	for _, input := range got {
		if _, exists := actual[input.Key]; exists {
			t.Fatalf("%s contains duplicate key %q", label, input.Key)
		}
		actual[input.Key] = input.Head
	}
	if !reflect.DeepEqual(actual, want) {
		t.Fatalf("%s = %v, want %v", label, actual, want)
	}
}

func requireGateSnapshot(t *testing.T, label string, got, want workflow.GateSnapshot) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %#v, want %#v", label, got, want)
	}
}

func TestSaveRejectsDuplicateGateInputKeys(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*workflow.Task)
	}{
		{"compared", func(task *workflow.Task) {
			task.GateSnapshot = workflow.GateSnapshot{Present: true, Head: "head", Generation: 7,
				Compared: []workflow.Input{{Key: "same", Head: "one"}, {Key: "same", Head: "two"}}}
		}},
		{"needed", func(task *workflow.Task) {
			task.GateSnapshot = workflow.GateSnapshot{Present: true, Head: "head", Generation: 7,
				Needed: []workflow.Input{{Key: "same", Head: "one"}, {Key: "same", Head: "two"}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, phase.Implementing, nil)
			records := record.NewStore()
			observed := &joinedWriteObserver{Store: records}
			flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
			step := func(s workflow.State, _ workflow.Event) (workflow.State, []workflow.Effect) {
				next := clone(t, s)
				tc.change(&next.Tasks[0])
				return next, nil
			}
			runner := workflowcore.ScriptedRunner(r.facts, workflowcore.New(observed, flow), step).WithClock(r.clock)
			_, err := runner.Apply(t.Context(), issueKey, "duplicate-gate-input", workflowcore.Event(issueKey, workflow.Event{}))
			if err == nil || !strings.Contains(err.Error(), "duplicate input key") || observed.writes != 0 {
				t.Fatalf("save = %v, writes %d; want duplicate input refusal before a joined-head write", err, observed.writes)
			}
		})
	}
}

func TestGateSnapshotLoadSaveRoundTrip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		markers        bool
		changeCoverage bool
	}{
		{name: "unchanged_with_markers", markers: true},
		{name: "unchanged_without_markers"},
		{name: "changed_coverage_retains_markers", markers: true, changeCoverage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const digest = "6666666666666666666666666666666666666666666666666666666666666666"
			r := newRig(t, phase.Implementing, nil)
			records := record.NewStore()
			before := map[string]string{
				"attestation:upstream:reviewer:1": joinAttestationHead,
				"head:default":                    joinOldHead,
				"read:default":                    digest,
				"upstream":                        joinWorkHead,
				"work:upstream":                   joinOtherAttestationHead,
			}
			if tc.markers {
				before["gate-join:@generation"] = "7"
				before["gate-join:@head"] = joinTaskHead
				before["gate-join:upstream"] = joinWorkHead
				before["gate-join:attestation:upstream:reviewer:1"] = joinAttestationHead
				before["gate-need:attestation:upstream:reviewer:1"] = joinAttestationHead
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return records.SetJoinedHeads(ctx, tx, issueKey, 7, "default", joinTaskHead, before)
			})

			wantCoverage := map[string]string{
				"attestation:upstream:reviewer:1": joinAttestationHead,
				"head:default":                    joinOldHead,
				"read:default":                    digest,
				"upstream":                        joinWorkHead,
				"work:upstream":                   joinOtherAttestationHead,
			}
			wantSnapshot := workflow.GateSnapshot{}
			if tc.markers {
				wantSnapshot = workflow.GateSnapshot{Present: true, Head: joinTaskHead, Generation: 7,
					Compared: []workflow.Input{{Key: "attestation:upstream:reviewer:1", Head: joinAttestationHead},
						{Key: "upstream", Head: joinWorkHead}},
					Needed: []workflow.Input{{Key: "attestation:upstream:reviewer:1", Head: joinAttestationHead}}}
			}
			loaded := r.load(workflow.Event{})
			if len(loaded.Tasks) != 1 || loaded.Tasks[0].ID != "default" {
				t.Fatalf("loaded tasks = %+v, want only default", loaded.Tasks)
			}
			if loaded.Tasks[0].JoinedHead != joinTaskHead {
				t.Fatalf("loaded head = %q, want %q", loaded.Tasks[0].JoinedHead, joinTaskHead)
			}
			requireLoadedJoinInputs(t, "loaded coverage", loaded.Tasks[0].JoinedInputs, wantCoverage)
			requireGateSnapshot(t, "loaded gate snapshot", loaded.Tasks[0].GateSnapshot, wantSnapshot)

			observed := &joinedWriteObserver{Store: records}
			flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
			step := func(s workflow.State, _ workflow.Event) (workflow.State, []workflow.Effect) {
				next := clone(t, s)
				inputs := next.Tasks[0].JoinedInputs
				if tc.changeCoverage {
					for i := range inputs {
						if inputs[i].Key == "upstream" {
							inputs[i].Head = joinTaskHead
						}
					}
				} else {
					// The order is not stored, but changing it forces Save to rewrite the same map.
					inputs[0], inputs[len(inputs)-1] = inputs[len(inputs)-1], inputs[0]
				}
				return next, nil
			}
			runner := workflowcore.ScriptedRunner(r.facts, workflowcore.New(observed, flow), step).WithClock(r.clock)
			if _, err := runner.Apply(t.Context(), issueKey, "join-input-round-trip", workflowcore.Event(issueKey, workflow.Event{})); err != nil {
				t.Fatalf("save loaded task: %v", err)
			}
			if observed.writes != 1 {
				t.Fatalf("Save made %d joined-head writes, want 1", observed.writes)
			}

			if tc.changeCoverage {
				wantCoverage["upstream"] = joinTaskHead
			}
			wantStored := map[string]string{
				"attestation:upstream:reviewer:1": joinAttestationHead,
				"head:default":                    joinOldHead,
				"read:default":                    digest,
				"upstream":                        joinWorkHead,
				"work:upstream":                   joinOtherAttestationHead,
			}
			if tc.changeCoverage {
				wantStored["upstream"] = joinTaskHead
			}
			if tc.markers {
				wantStored["gate-join:@generation"] = "7"
				wantStored["gate-join:@head"] = joinTaskHead
				wantStored["gate-join:upstream"] = joinWorkHead
				wantStored["gate-join:attestation:upstream:reviewer:1"] = joinAttestationHead
				wantStored["gate-need:attestation:upstream:reviewer:1"] = joinAttestationHead
			}
			if task := joinedAfterCommit(r); task.JoinedHead != joinTaskHead || !reflect.DeepEqual(task.JoinedInputs, wantStored) {
				t.Fatalf("committed head %q and inputs %v, want %q and %v", task.JoinedHead, task.JoinedInputs, joinTaskHead, wantStored)
			}
			loaded = r.load(workflow.Event{})
			if len(loaded.Tasks) != 1 || loaded.Tasks[0].ID != "default" {
				t.Fatalf("reloaded tasks = %+v, want only default", loaded.Tasks)
			}
			requireLoadedJoinInputs(t, "reloaded coverage", loaded.Tasks[0].JoinedInputs, wantCoverage)
			requireGateSnapshot(t, "reloaded gate snapshot", loaded.Tasks[0].GateSnapshot, wantSnapshot)
		})
	}
}
