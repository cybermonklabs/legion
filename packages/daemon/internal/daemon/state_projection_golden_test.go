package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/apifixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testgolden"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

type stateProjectionGolden struct {
	Initial stateProjectionSnapshot `json:"initial"`
	Commits []stateProjectionCommit `json:"commits"`
	Final   json.RawMessage         `json:"final"`
	History []stateProjectionValue  `json:"history"`
}

type stateProjectionSnapshot struct {
	At    time.Time       `json:"at"`
	State json.RawMessage `json:"state"`
}

type stateProjectionCommit struct {
	Name     string             `json:"name"`
	At       time.Time          `json:"at"`
	Messages []listenerEnvelope `json:"messages"`
	State    json.RawMessage    `json:"state"`
}

type stateProjectionValue struct {
	Commit int             `json:"commit"`
	Issue  string          `json:"issue"`
	Field  string          `json:"field"`
	Value  json.RawMessage `json:"value"`
	At     time.Time       `json:"at"`
}

func projectionObservedState(t *testing.T, r *stateGoldenRig) (json.RawMessage, map[string]map[string]json.RawMessage) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.stateURL+"/legion/v1/state?view=observed", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := r.stateClient.Do(request)
	if err != nil {
		t.Fatalf("read the observed producer snapshot: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("read the observed producer snapshot: status %d, %s, %v", response.StatusCode, body, err)
	}
	var state api.ObservedState
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatal(err)
	}
	state.Daemon.StateID, state.Daemon.SchemaVersion = stateGoldenStateID, stateGoldenSchemaVersion
	encoded := func(value any) json.RawMessage {
		bytes, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	values := map[string]map[string]json.RawMessage{
		"": {"admission": encoded(state.Admission), "settings": encoded(state.Settings)},
	}
	for key, issue := range state.Issues {
		fields := map[string]json.RawMessage{"phase": encoded(issue.Phase)}
		if issue.Generation != 0 {
			fields["generation"] = encoded(issue.Generation)
		}
		if issue.Tree != "" {
			fields["tree"] = encoded(issue.Tree)
		}
		if issue.Slot != nil {
			fields["slot"] = encoded(issue.Slot.Index)
		}
		if issue.StepRole != "" {
			fields["stepRole"] = encoded(issue.StepRole)
		}
		if issue.WaitingOn != nil {
			fields["waitingOn"] = encoded(issue.WaitingOn)
		}
		if issue.Architect != nil && issue.Architect.State != "" {
			fields["claim.architect"] = encoded(issue.Architect.State)
		}
		if issue.Architect != nil && issue.Architect.InTurn != nil {
			fields["in_turn.architect"] = encoded(issue.Architect.InTurn)
		}
		for role, worker := range issue.Workers {
			if worker.Claim.State != "" {
				fields["claim."+string(role)] = encoded(worker.Claim.State)
			}
			if worker.Claim.InTurn != nil {
				fields["in_turn."+string(role)] = encoded(worker.Claim.InTurn)
			}
		}
		values[key] = fields
	}
	return encoded(state), values
}

func TestStateProjectionReaderGolden(t *testing.T) {
	t.Parallel()
	r := newStateGoldenRig(t)
	ctx := t.Context()
	root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Projection history", Tree: "LEGION-1", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true}
	architect := r.architect(t, root.Key, supervise.StateLaunching, "")
	writePhase := func(tx pgx.Tx, at phase.Phase) error {
		root.Phase = at
		seeded, err := seedIssueAt(ctx, tx, r.scoped, root, at)
		if err == nil {
			root = seeded
		}
		return err
	}
	r.begin(t, stateGoldenStart)
	r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
		if err := writePhase(tx, phase.Admitted); err != nil {
			return err
		}
		steps := append(slices.Clone(record.TodaysSteps), record.PlanStep{Role: "checker", Type: "review"})
		for index := range steps {
			steps[index].Issue, steps[index].Generation, steps[index].Position = root.Key, root.Generation, index+1
			steps[index].Task = "default"
		}
		if err := r.scoped.PutPlan(ctx, tx,
			record.PlanVersion{Issue: root.Key, Generation: root.Generation, Source: record.PlanSourceDefault, GivenAt: r.now},
			[]record.PlanTask{{Issue: root.Key, Generation: root.Generation, Task: "default", State: record.TaskWaiting,
				BlockText: "Check projection history.", StepsByDefault: true}},
			record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := r.scoped.OpenTreeLifecycle(ctx, tx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		return r.scoped.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: root.Key, Project: "LEGION", Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry([]string{})})
	})
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.workflow.queueStateBoot(ctx, tx, stateTestRun, api.SettingsOf(r.cfg), stateGoldenSchemaVersion, nil)
	}); err != nil {
		t.Fatal(err)
	}
	r.record(t, "initial watermark")
	initial, previous := projectionObservedState(t, r)
	golden := stateProjectionGolden{Initial: stateProjectionSnapshot{At: stateGoldenStart.Add(time.Second), State: initial}}
	appendCommitted := func(commit int, at time.Time, current map[string]map[string]json.RawMessage) {
		keys := make([]string, 0, len(current)+len(previous))
		for key := range current {
			keys = append(keys, key)
		}
		for key := range previous {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			fields := make([]string, 0, len(current[key])+len(previous[key]))
			for field := range current[key] {
				fields = append(fields, field)
			}
			for field := range previous[key] {
				fields = append(fields, field)
			}
			slices.Sort(fields)
			for _, field := range slices.Compact(fields) {
				value, before := current[key][field], previous[key][field]
				if len(value) == 0 {
					value = json.RawMessage("null")
				}
				if len(before) == 0 {
					before = json.RawMessage("null")
				}
				if !reflect.DeepEqual(value, before) {
					golden.History = append(golden.History, stateProjectionValue{Commit: commit, Issue: key, Field: field, Value: value, At: at})
				}
			}
		}
	}
	empty := previous
	previous = nil
	appendCommitted(0, golden.Initial.At, empty)
	previous = empty
	steps := []struct {
		name  string
		write func()
	}{
		{"planning", func() { r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.Planning) }) }},
		{"slot granted", func() {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				return r.scoped.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: r.now})
			})
		}},
		{"claim launching", func() {
			var err error
			architect, err = r.claims.AdmitClaim(ctx, architect)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"claim working", func() {
			architect.State, architect.Session, architect.LastTurnStart = supervise.StateWorking, "ses_projection_architect", r.now
			if _, err := r.claims.PutClaim(ctx, architect); err != nil {
				t.Fatal(err)
			}
		}},
		{"implementing", func() {
			r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.Implementing) })
		}},
		{"claim idle", func() {
			architect.State, architect.LastTurnEnd = supervise.StateIdle, r.now
			if _, err := r.claims.PutClaim(ctx, architect); err != nil {
				t.Fatal(err)
			}
		}},
		{"slot released", func() {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				return r.scoped.ReleaseSlotForWait(ctx, tx, root.Key, r.now)
			})
		}},
		{"waiting on a person", func() {
			root.Awaiting = &record.Awaiting{Ask: "projection-ask", Since: record.EventMark{Seq: 2, At: r.now}}
			r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.AwaitingPerson) })
		}},
		{"person answered", func() {
			answered := r.now
			root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &answered, record.AnsweredByAsk, "projection-ask"
			r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.AwaitingPerson) })
		}},
		{"slot granted again", func() {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.scoped.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: r.now}); err != nil {
					return err
				}
				return r.scoped.ClearReleasedForWait(ctx, tx, root.Key)
			})
		}},
		{"reviewing", func() {
			root.Awaiting = nil
			r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.Reviewing) })
		}},
		{"one transaction keeps only its committed phase and slot", func() {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				if err := writePhase(tx, phase.Implementing); err != nil {
					return err
				}
				if err := r.scoped.ReleaseSlotForWait(ctx, tx, root.Key, r.now); err != nil {
					return err
				}
				if err := writePhase(tx, phase.Testing); err != nil {
					return err
				}
				if err := r.scoped.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: r.now}); err != nil {
					return err
				}
				return r.scoped.ClearReleasedForWait(ctx, tx, root.Key)
			})
		}},
		{"custom checker step", func() { r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.Step) }) }},
		{"generation two", func() {
			root.Generation = 2
			r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.Testing) })
		}},
		{"generation three", func() {
			root.Generation = 3
			r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.Testing) })
		}},
		{"review rework", func() { r.pass(t, func(_ context.Context, tx pgx.Tx) error { return writePhase(tx, phase.Reviewing) }) }},
		{"done", func() {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				if err := writePhase(tx, phase.Done); err != nil {
					return err
				}
				return r.scoped.ReleaseSlotForWait(ctx, tx, root.Key, r.now)
			})
		}},
	}
	for index, step := range steps {
		r.begin(t, stateGoldenStart.Add(time.Duration(index+1)*time.Hour))
		step.write()
		published := r.record(t, step.name)
		at := r.now.Add(time.Millisecond)
		for _, envelope := range published.Messages {
			var message struct {
				At string `json:"at"`
			}
			if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil {
				t.Fatal(err)
			}
			if message.At != at.Format(stateAtLayout) {
				t.Fatalf("%s spans source transactions: %s, want %s", step.name, message.At, at.Format(stateAtLayout))
			}
		}
		state, values := projectionObservedState(t, r)
		appendCommitted(index+1, at, values)
		previous = values
		golden.Commits = append(golden.Commits, stateProjectionCommit{Name: step.name, At: at, Messages: published.Messages, State: state})
		golden.Final = state
	}
	path := apifixture.Path("state-projection.json")
	encoded := testgolden.Encode(t, path, golden)
	testgolden.Capture(t, "daemon-api/state-projection.json", encoded)
	testgolden.CheckText(t, path, encoded, *updateStateFixtures, "go test ./internal/daemon/ -run '^TestStateProjectionReaderGolden$' -update")
}
