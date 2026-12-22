package workflowcore_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The S7 entry carriers (INFRA-3570) at the adapter: the load gives the core every owner's sign-off
// the record holds (State.SignOffs), Save deletes the exact mark the core consumed and recreates
// none, the carriers carry an entry's credit, its merger's start and its retro in the core's order,
// and the observation of an entry (EventEntryApplied) spends its key per occurrence.

// entrySignedOff writes the owner's sign-off of the acceptance of the task default, place 5 on
// today's steps, at generation, a minute before epoch, with the reason unproved (nil for a proved
// mark), as the record keeps it (step_sign_offs).
func (r *rig) entrySignedOff(generation int64, unproved *string) time.Time {
	r.t.Helper()
	signed := epoch.Add(-time.Minute)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
			values ($1, 'default', 'step', 5, $2, $3, $4)`, issueKey, generation, unproved, signed)
		return err
	})
	return signed
}

// entryMarks is the count of the owner's sign-offs the record holds of the issue.
func (r *rig) entryMarks() int {
	return r.count(`select count(*) from step_sign_offs where issue = $1`, issueKey)
}

// besideTheMerge stands the rig's issue, seeded at accepting, in a run of the retro beside the merge
// in a tree the workflow runs: the run's row says the run walks the retro beside the merge
// (record.Store.MarkRunStarted), so the task default's line is today's steps with no retro place
// and its merge right after the owner's acceptance; the row's completion rules attest no task
// (run_retros.task_attestations false), so no merge gate waits for an ancestry read.
func (r *rig) besideTheMerge() {
	r.t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		r.t.Fatal(err)
	}
	if err := store.TransactScoped(r.t.Context(), r.facts, "open the tree lifecycle", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := treelifecycle.Open(ctx, tx, project, issueKey, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-time.Hour), true); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update run_retros set task_attestations = false where issue = $1 and generation = 7`, issueKey)
		return err
	})
}

// The load gives the core each owner's sign-off the record holds, whatever its generation, with
// its task, its place as the core numbers it, its moment and the reason the backfill could not
// prove it (State.SignOffs); Save deletes the exact mark a step consumed, and S4's synthetic
// acceptance row recreates none; a step that consumes nothing keeps it. Planted faults: a load
// that drops the reason, a Save that ignores the consume, a synthetic row that writes the mark back.
func TestMergeEntryConsumesTheExactSignOff(t *testing.T) {
	t.Parallel()
	const reason = "the records prove neither that an earlier release's sign-off is owed nor that a move into merging used it"
	t.Run("the load gives the core the mark with its reason", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Accepting, nil)
		unproved := reason
		signed := r.entrySignedOff(7, &unproved)
		want := []workflow.SignOffMark{{Task: "default", Place: 5, Generation: 7, SignedAt: ms(signed), Unproved: reason}}
		if got := r.load(workflow.Event{}).SignOffs; !reflect.DeepEqual(got, want) {
			t.Fatalf("the load gave the marks %+v; want %+v", got, want)
		}
	})
	t.Run("the load gives the core a stale mark too", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Accepting, nil)
		signed := r.entrySignedOff(6, nil)
		want := []workflow.SignOffMark{{Task: "default", Place: 5, Generation: 6, SignedAt: ms(signed)}}
		if got := r.load(workflow.Event{}).SignOffs; !reflect.DeepEqual(got, want) {
			t.Fatalf("the load gave the marks %+v; want %+v: an entry consumes a stale mark too", got, want)
		}
	})
	t.Run("save deletes the exact mark the step consumed and recreates none", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Accepting, nil)
		r.entrySignedOff(7, nil)
		r.carry("consume", func(s *workflow.State) {
			s.SignOffs = slices.DeleteFunc(slices.Clone(s.SignOffs), func(m workflow.SignOffMark) bool { return m.Task == "default" && m.Place == 5 })
		})
		if n := r.entryMarks(); n != 0 {
			t.Fatalf("after the step consumed the mark the record holds %d sign-offs; want none", n)
		}
		after := r.load(workflow.Event{})
		if len(after.SignOffs) != 0 || slices.ContainsFunc(after.Rows, func(row workflow.Row) bool { return row.Place == 5 && row.Completed != 0 }) {
			t.Errorf("the next load gives the marks %+v and the rows %+v; want no mark and no completed acceptance", after.SignOffs, after.Rows)
		}
	})
	t.Run("control: a step that consumes nothing keeps the mark", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Accepting, nil)
		r.entrySignedOff(7, nil)
		r.carry("keep", nil)
		if n := r.entryMarks(); n != 1 {
			t.Fatalf("after a step that consumed nothing the record holds %d sign-offs; want the one", n)
		}
	})
}

// The owner's sign-off of a task of a run of the retro beside the merge moves it into its merge
// through the real runner: the core emits the merger's start with its credit right before it, then
// the task's retro beside the merge, and the carriers write them in that order (the merger's start,
// marked after the sign-off, then the retro's start), with the mark deleted in the same apply.
// Planted faults: the credit after the start, the retro before the start, the retro decided by the
// engine.
func TestMergeEntryOpensOneRetroBeforeTakingMerge(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	r.besideTheMerge()
	before := r.load(workflow.Event{})
	if len(before.Tasks) != 1 {
		t.Fatalf("the issue loads the tasks %+v; want one: this case proves nothing", before.Tasks)
	}
	task := before.Tasks[0]
	merge := int64(len(task.Line))
	if task.Line[merge-1].Phase != workflow.Merging || task.Line[task.At-1].Phase != workflow.Accepting || task.At != merge-1 || before.Attests ||
		slices.ContainsFunc(task.Line, func(step workflow.LineStep) bool { return step.Phase == workflow.Retro }) {
		t.Fatalf("the issue loads the task at %d on the line %+v, attesting %t; want it at its owner's acceptance right before its merge, with no retro place, on a plan that does not attest: this case proves nothing",
			task.At, task.Line, before.Attests)
	}
	effects := workflowEffects(r.apply("sign-off", workflow.NewSignOff(ms(epoch), "")).Effects)
	start := slices.IndexFunc(effects, func(e workflow.Effect) bool {
		return (e.Kind == workflow.EffectOweTask || e.Kind == workflow.EffectAwaitAgent) && e.Owe.Role == workflow.Merger
	})
	if start < 0 {
		t.Fatalf("the sign-off emitted %v; want the merger's start", kindsOf(effects))
	}
	if start == 0 || effects[start-1].Kind != workflow.EffectSignOffCredit || effects[start-1].Credit != (workflow.SignOffCredit{Proved: true}) ||
		effects[start-1].Step.Task != task.ID || effects[start-1].Step.Place != merge {
		t.Errorf("the sign-off emitted %v; want the proved sign_off_credit of %s at %d right before the merger's start at %d",
			kindsOf(effects), task.ID, merge, start)
	}
	retro := slices.IndexFunc(effects, func(e workflow.Effect) bool { return e.Kind == workflow.EffectRetroBesideMerge })
	if retro < start || effects[retro].Retro != (workflow.RetroBesideMerge{Task: task.ID, Place: merge, Generation: 7}) {
		t.Errorf("the sign-off emitted %v; want the retro beside the merge of %s at %d after the merger's start", kindsOf(effects), task.ID, merge)
	}
	var merger, retroStart = -1, -1
	for i, s := range r.starts() {
		switch {
		case s.Op == "start" && s.Role == claim.RoleMerger && merger < 0:
			merger = i
			if !s.AfterSignOff {
				t.Errorf("the merger's start %+v carries no afterSignOff; want the sign-off's priority", s)
			}
		case s.Op == "start" && s.RetroRun != 0 && retroStart < 0:
			retroStart = i
		}
	}
	if merger < 0 || retroStart < merger {
		t.Errorf("the outbox holds the merger's start at %d and the retro's at %d; want the merger's, then the retro's", merger, retroStart)
	}
	if n := r.entryMarks(); n != 0 {
		t.Errorf("after the move into the merge the record holds %d sign-offs; want none: the entry consumed the mark", n)
	}
}

// The observation of an entry (EventEntryApplied) spends its key: the same fact's occurrence
// applied again is a repeat and selects nothing more, while a distinct entry of the same task at
// the same place, another fact's, runs and selects its work, the entry's merge-forward work at a
// confirmed conflict in merging. Planted faults: an unspent entry key, two distinct entries
// conflated.
func TestEntryObservationSpendsOnlyItsOccurrence(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Merging, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c1", Base: "main", ConflictingHead: "c1"})
	s := r.load(workflow.Event{})
	if len(s.Tasks) != 1 || s.Tasks[0].Line[s.Tasks[0].At-1].Phase != workflow.Merging {
		t.Fatalf("the issue loads the tasks %+v; want one at its merge: this case proves nothing", s.Tasks)
	}
	at := s.Tasks[0].At
	entry := workflow.NewEntryApplied(ms(epoch), workflow.EntryApplied{Generation: 7, Task: s.Tasks[0].ID, Place: at, Kind: workflow.EntryMove})
	forward := func(effects []workflow.Effect) []workflow.MergeForwardOp {
		var ops []workflow.MergeForwardOp
		for _, e := range effects {
			if e.Kind == workflow.EffectMergeForward {
				ops = append(ops, e.ForwardOps...)
			}
		}
		return ops
	}
	asks := func() int {
		return len(payloads[record.MergeForwardMessage](r, record.MergeForwardMessage{}.OutboxKind()))
	}

	first := r.apply("fact-1:entry:0", entry)
	if first.Repeat || !first.Spent {
		t.Fatalf("the entry's first apply was a repeat %t, spent %t; want a first apply that spends its key", first.Repeat, first.Spent)
	}
	if ops := forward(workflowEffects(first.Effects)); len(ops) == 0 {
		t.Errorf("the entry selected no merge-forward work (%v); want the merger asked at the confirmed conflict", kindsOf(workflowEffects(first.Effects)))
	}
	queued := asks()
	if queued != 1 {
		t.Errorf("after the entry the outbox holds %d merge-forward rows; want the merger's one ask", queued)
	}
	// A repeat answers the first apply's kept result (corerun's apply reads it back from core_events)
	// and carries nothing again: the outbox keeps the one ask.
	again := r.apply("fact-1:entry:0", entry)
	if !again.Repeat || !reflect.DeepEqual(kindsOf(workflowEffects(again.Effects)), kindsOf(workflowEffects(first.Effects))) ||
		!reflect.DeepEqual(forward(workflowEffects(again.Effects)), forward(workflowEffects(first.Effects))) || asks() != queued {
		t.Errorf("the same occurrence applied again: repeat %t, effects %v, %d merge-forward rows; want a repeat answering the first apply's %v and carrying nothing more",
			again.Repeat, kindsOf(workflowEffects(again.Effects)), asks(), kindsOf(workflowEffects(first.Effects)))
	}
	distinct := r.apply("fact-2:entry:0", entry)
	if distinct.Repeat {
		t.Fatalf("a distinct entry at the same task and place was a repeat; want it applied")
	}
	if ops := forward(workflowEffects(distinct.Effects)); len(ops) == 0 {
		t.Errorf("the distinct entry selected no merge-forward work (%v); want the owed ask's work selected again", kindsOf(workflowEffects(distinct.Effects)))
	}
}

// The ready events route through the adapter unspent and their start_ready operations are carried:
// a ready or ready_first_start event spends no key, whatever the step answered, so its replay
// reaches the core, which judges the record as it stands; a start_ready effect is carried, kept by
// nothing (no obligation, no runner-kept send); and the keys name the trigger, the issue, its
// generation and the task, for tracing alone.
//
// The faults it catches: a ready key spent (a replay answered from the kept result, and a later
// trigger under the same key never reaching the core), and a start_ready dropped or kept.
func TestReadyEventsRouteUnspentAndTheirStartsAreCarried(t *testing.T) {
	t.Parallel()
	c := workflowcore.Core{}
	for _, e := range []workflow.Event{
		workflow.NewReady(10, workflow.Ready{Generation: 2, Source: workflow.ReadyVersion}),
		workflow.NewReadyFirstStart(10, workflow.ReadyFirstStart{Generation: 2, Task: "a"}),
	} {
		if c.Spent(e, workflow.State{}, workflow.State{}) {
			t.Errorf("the %s event spends its key, want none spent", e.Kind)
		}
	}
	view := c.Effect(workflow.Effect{ID: 7, Kind: workflow.EffectStartReady, Ready: workflow.ReadyOp{Act: workflow.ReadyPrepare, Task: "a"}})
	if !view.Carry || view.Keep || view.Ends != 0 {
		t.Errorf("the start_ready effect's view = %+v, want carried, kept by nothing and ending nothing", view)
	}
	if got, want := workflowcore.ReadyKey("LEG-7", workflow.Ready{Generation: 2, Source: workflow.ReadyPass, CompletedTask: "a"}), "ready:pass:LEG-7:2:a"; got != want {
		t.Errorf("the ready key = %q, want %q", got, want)
	}
	if got, want := workflowcore.ReadyFirstStartKey("LEG-7", workflow.ReadyFirstStart{Generation: 2, Task: "b"}), "ready-first-start:LEG-7:2:b"; got != want {
		t.Errorf("the ready_first_start key = %q, want %q", got, want)
	}
}
