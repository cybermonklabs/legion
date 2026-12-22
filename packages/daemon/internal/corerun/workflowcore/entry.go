package workflowcore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// keepEntryCarriers notes which merge moves in this apply have an owed start, agent wait or
// retro effect still to carry. An earlier end_step may drain the queue but must not write one of
// those moves before its carrier arrives. It also records which merger starts must read their
// original wait before the engine ends it.
func keepEntryCarriers(ctx context.Context, effects []composed.WorkflowEffect) {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return
	}
	for _, effect := range effects {
		if effect.Part != composed.PartWorkflow {
			continue
		}
		f := effect.Workflow
		var task string
		switch f.Kind {
		case workflow.EffectOweTask, workflow.EffectAwaitAgent:
			if f.Owe.Phase != workflow.Merging {
				continue
			}
			if f.Kind == workflow.EffectOweTask && f.Owe.FromAgentWait {
				if q.waitedMerges == nil {
					q.waitedMerges = make(map[string]int64)
				}
				q.waitedMerges[f.Owe.Task] = f.Owe.Place
			}
			task = f.Owe.Task
		case workflow.EffectRetroBesideMerge:
			task = f.Retro.Task
		default:
			continue
		}
		if q.entryCarriers == nil {
			q.entryCarriers = make(map[string]bool)
		}
		q.entryCarriers[task] = true
	}
}

// writesWaitedMerge says whether the start carrier will end this exact merge wait, after it
// has read the saved payload and wait identity. An ended wait with no owed start is still Save's.
func writesWaitedMerge(ctx context.Context, before, task workflow.Task) bool {
	q, ok := ctx.Value(startsKey{}).(*starts)
	return ok && before.Wait == workflow.WaitAgent && task.Wait == "" && task.At > 0 &&
		task.At == before.At && q.waitedMerges[task.ID] == task.At
}

// entryWrite joins the commands for one task's merge entry until its writer runs.
type entryWrite struct {
	subject string
	place   int64
	credit  workflow.SignOffCredit
	retro   workflow.RetroBesideMerge
	clear   record.SignOff
}

// parkEntry reads or creates the apply's entry for subject, task and place. A command for a
// different entry of the same task fails rather than sharing that task's credit or retro.
func parkEntry(ctx context.Context, subject, task string, place int64) (*starts, entryWrite, error) {
	q, ok := ctx.Value(startsKey{}).(*starts)
	if !ok {
		return nil, entryWrite{}, fmt.Errorf("carry the entry of task %s of %s: no apply queue", task, subject)
	}
	if q.entries == nil {
		q.entries = make(map[string]entryWrite)
	}
	entry, queued := q.entries[task]
	if !queued {
		entry = entryWrite{subject: subject, place: place}
	} else if entry.subject != subject || entry.place != place {
		return nil, entryWrite{}, fmt.Errorf("carry the entry of task %s of %s at place %d: another entry is queued", task, subject, place)
	}
	return q, entry, nil
}

// claimEntry removes and returns the commands for this exact entry, or the zero value where no
// commands are queued. The writer claims them as it runs, after the effects have been carried.
func claimEntry(ctx context.Context, subject, task string, place int64) entryWrite {
	if q, ok := ctx.Value(startsKey{}).(*starts); ok {
		if entry, queued := q.entries[task]; queued && entry.subject == subject && entry.place == place {
			delete(q.entries, task)
			return entry
		}
	}
	return entryWrite{}
}

// queueSignOffCredit keeps the core's credit for Step's task and place until the move writer
// starts the merger or saves its agent wait. A second credit for the same entry is an error.
func (c Core) queueSignOffCredit(ctx context.Context, _ pgx.Tx, subject string, f workflow.Effect) error {
	q, entry, err := parkEntry(ctx, subject, f.Step.Task, f.Step.Place)
	if err != nil {
		return err
	}
	if entry.credit != (workflow.SignOffCredit{}) {
		return fmt.Errorf("carry the entry of task %s of %s: duplicate sign-off credit", f.Step.Task, subject)
	}
	entry.credit = f.Credit
	q.entries[f.Step.Task] = entry
	return nil
}

// queueEntryRetro keeps the selected retro until the move writer has written the start or wait.
// It also lets a deferred merge with no worker proceed now that its retro command has arrived.
func (c Core) queueEntryRetro(ctx context.Context, _ pgx.Tx, subject string, f workflow.Effect) error {
	q, entry, err := parkEntry(ctx, subject, f.Retro.Task, f.Retro.Place)
	if err != nil {
		return err
	}
	if entry.retro.Place != 0 {
		return fmt.Errorf("carry the entry of task %s of %s: duplicate retro", f.Retro.Task, subject)
	}
	entry.retro = f.Retro
	q.entries[f.Retro.Task] = entry
	delete(q.entryCarriers, f.Retro.Task)
	return nil
}

// finishEntries writes any retro no move writer claimed, in task order after the start queue.
// Credit and a deferred sign-off removal must have a writer; either left over fails the apply.
func (c Core) finishEntries(ctx context.Context, tx pgx.Tx, q *starts) error {
	for _, task := range slices.Sorted(maps.Keys(q.entries)) {
		entry := q.entries[task]
		if entry.credit != (workflow.SignOffCredit{}) || entry.clear.Task != "" {
			return fmt.Errorf("carry the entry of task %s of %s: no move claimed its sign-off", task, entry.subject)
		}
		issue, err := c.issue(ctx, tx, entry.subject)
		if err != nil {
			return err
		}
		if err := c.flow.WriteEntryRetro(ctx, tx, issue, entry.retro); err != nil {
			return err
		}
		delete(q.entries, task)
	}
	return nil
}

// entrySignOffs projects the record's marks onto the acceptance places of the loaded task lines,
// in task and place order. It keeps stale generations and unproved reasons for the core to judge.
func entrySignOffs(lines []line, raw []record.SignOff) []workflow.SignOffMark {
	var marks []workflow.SignOffMark
	for _, mark := range raw {
		l, ok := lineOfRun(lines, mark.Task)
		place := l.place(mark.Place)
		if ok && place != 0 && l.phases[place-1] == phase.Accepting {
			marks = append(marks, workflow.SignOffMark{Task: l.task.Task, Place: place,
				Generation: int64(mark.Generation), SignedAt: TimeOf(mark.SignedAt), Unproved: mark.Unproved})
		}
	}
	slices.SortFunc(marks, func(a, b workflow.SignOffMark) int {
		return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Place, b.Place))
	})
	return marks
}

// markAt finds the mark on the same task and place in a sorted list, regardless of generation.
func markAt(marks []workflow.SignOffMark, mark workflow.SignOffMark) (workflow.SignOffMark, bool) {
	i, ok := slices.BinarySearchFunc(marks, mark, func(a, b workflow.SignOffMark) int {
		return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Place, b.Place))
	})
	if !ok {
		return workflow.SignOffMark{}, false
	}
	return marks[i], true
}

// saveSignOffs writes surviving new marks and removes only the exact record read by Load. A
// deferred merge writer clears its mark after the move's cleanup and before the start or take.
func (c Core) saveSignOffs(ctx context.Context, tx pgx.Tx, issue string, lines []line, raw []record.SignOff, was, next []workflow.SignOffMark, deferEntry bool) error {
	for _, mark := range next {
		if before, _ := markAt(was, mark); before == mark {
			continue
		}
		l, _ := lineOf(lines, mark.Task)
		if err := c.store.MarkSignedOff(ctx, tx, l.task.ID, l.taskPlace(mark.Place), clockOf(mark.SignedAt)); err != nil {
			return err
		}
	}
	for _, before := range was {
		if _, kept := markAt(next, before); kept {
			continue
		}
		l, _ := lineOf(lines, before.Task)
		task, place := l.runTask(), l.taskPlace(before.Place)
		i := slices.IndexFunc(raw, func(m record.SignOff) bool {
			return m.Task == task && m.Place == place && int64(m.Generation) == before.Generation && TimeOf(m.SignedAt) == before.SignedAt
		})
		if i < 0 {
			return fmt.Errorf("clear the sign-off of task %s of %s at place %d: no original mark was loaded", before.Task, issue, before.Place)
		}
		mark := raw[i]
		if q, ok := ctx.Value(startsKey{}).(*starts); deferEntry && ok {
			if move, deferred := q.moves[before.Task]; deferred && l.taskPlace(move.at).Kind == record.PlaceMerge {
				_, entry, err := parkEntry(ctx, issue, before.Task, move.at)
				if err != nil {
					return err
				}
				entry.clear = mark
				q.entries[before.Task] = entry
				continue
			}
		}
		if err := c.store.ClearSignOff(ctx, tx, mark.ID, mark.Place, mark.Generation, mark.SignedAt); err != nil {
			return err
		}
	}
	return nil
}

// entryRetroOpened reads whether this task's no-phase retro has ever opened in issue's generation.
// An ended retro counts; a sibling's retro does not. For an issue with no plan rows, runTask names
// the default task.
func (c Core) entryRetroOpened(ctx context.Context, tx pgx.Tx, issue record.Issue, l line) (bool, error) {
	retro, err := c.store.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: issue.Key, Generation: issue.Generation, Task: l.runTask()})
	return retro != nil && retro.OpenedAt != nil, err
}

// retrosOpened reads, once for issue's generation (record.Store.RetrosOfRun), the tasks whose retro
// has ever opened, an ended one included (OpenedAt), for the core's entry into a merge on a line of
// the retro beside the merge (Task.RetroOpened, enterMerge). An issue none of whose lines is such a
// line (line.retroBesideMerge) reads nothing.
func (c Core) retrosOpened(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line) (map[string]bool, error) {
	if !slices.ContainsFunc(lines, line.retroBesideMerge) {
		return nil, nil
	}
	retros, err := c.store.RetrosOfRun(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	opened := make(map[string]bool, len(retros))
	for _, r := range retros {
		if r.OpenedAt != nil {
			opened[r.Task] = true
		}
	}
	return opened, nil
}
