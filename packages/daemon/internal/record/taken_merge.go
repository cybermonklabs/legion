package record

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// TakenMergeSource is the source of processed_events that keeps each task's witness on an issue's
// generation that its work is on main (the workflow core's Task.TakenMerge, S5 INFRA-3570): the merge
// it took, or the earlier merge of its own pull request to main. One mark per task and
// generation, keyed <issue>:<generation>:<task>:<repo>#<number>. It is the one durable copy of that
// evidence: a carried run keeps its marks in the generation it is carried to (CarryPlan), and a
// fresh generation starts with none. This file alone writes and reads the marks: KeepTakenMerge,
// TakenMerges and TakenMergeOf.
const TakenMergeSource = "workflow-taken-merge"

// TakenMerge is the pull request a task's taken-merge mark names: Number of Repo.
type TakenMerge struct {
	Repo   string
	Number int64
}

// takenMergeKey is the mark of merge, task's witness on generation of issue.
func takenMergeKey(issue string, generation uint64, task string, merge TakenMerge) string {
	return fmt.Sprintf("%s:%d:%s:%s#%d", issue, generation, task, merge.Repo, merge.Number)
}

// parseTakenMerge reads key, a mark of issue under prefix (its generation's, <issue>:<generation>:),
// as the task and the merge it names: the task is all before the last ':', so a task id with a ':'
// is read whole, and the number all after the last '#', so a repository name with a '#' is too. A
// repository name with a ':' would be read into the task; GitHub's names hold none.
func parseTakenMerge(issue, prefix, key string) (string, TakenMerge, error) {
	rest := strings.TrimPrefix(key, prefix)
	cut := strings.LastIndex(rest, ":")
	hash := strings.LastIndex(rest, "#")
	if cut < 0 || hash < cut {
		return "", TakenMerge{}, fmt.Errorf("read the taken merge mark %q of %s: want task, repository and number", key, issue)
	}
	number, err := strconv.ParseInt(rest[hash+1:], 10, 64)
	if err != nil {
		return "", TakenMerge{}, fmt.Errorf("read the taken merge mark %q of %s: %w", key, issue, err)
	}
	return rest[:cut], TakenMerge{Repo: rest[cut+1 : hash], Number: number}, nil
}

// takenMergesUnder is the witness of each task of issue's generation whose mark opens with the
// generation's prefix and then under ("" for every task, <task>: for one task and those whose id
// extends it past a ':'), by task. Two marks of one task are a record KeepTakenMerge never writes,
// and fail the read.
func takenMergesUnder(ctx context.Context, tx pgx.Tx, issue string, generation uint64, under string) (map[string]TakenMerge, error) {
	prefix := fmt.Sprintf("%s:%d:", issue, generation)
	keys, err := ProcessedUnder(ctx, tx, TakenMergeSource, prefix+under)
	if err != nil {
		return nil, err
	}
	taken := make(map[string]TakenMerge, len(keys))
	for _, key := range keys {
		task, merge, err := parseTakenMerge(issue, prefix, key)
		if err != nil {
			return nil, err
		}
		if held, ok := taken[task]; ok && held != merge {
			return nil, fmt.Errorf("read the taken merge marks of task %s of %s: it took both %s#%d and %s#%d on generation %d",
				task, issue, held.Repo, held.Number, merge.Repo, merge.Number, generation)
		}
		taken[task] = merge
	}
	return taken, nil
}

// TakenMerges is the witness each task of issue's generation keeps that its work is on main, by
// task, read once for the generation.
func TakenMerges(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (map[string]TakenMerge, error) {
	return takenMergesUnder(ctx, tx, issue, generation, "")
}

// TakenMergeOf is task's witness on issue's generation that its work is on main, and whether it
// keeps one: the marks under <issue>:<generation>:<task>: that TakenMerges reads as task's, so the
// mark of a task whose id extends task's past a ':' is not task's.
func TakenMergeOf(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (TakenMerge, bool, error) {
	taken, err := takenMergesUnder(ctx, tx, issue, generation, task+":")
	if err != nil {
		return TakenMerge{}, false, err
	}
	merge, ok := taken[task]
	return merge, ok, nil
}

// KeepTakenMerge marks merge as task's witness on issue's generation that its work is on main (the
// merge it took, or the earlier merge of its own pull request to main) through store
// (Store.MarkProcessed), in tx, so a failed apply keeps no mark. The same mark again is the same
// evidence and writes nothing. A task that keeps another witness on the generation fails the
// write: the record keeps a task's first witness and never a second.
func KeepTakenMerge(ctx context.Context, store Store, tx pgx.Tx, issue string, generation uint64, task string, merge TakenMerge) error {
	held, ok, err := TakenMergeOf(ctx, tx, issue, generation, task)
	switch {
	case err != nil:
		return err
	case ok && held == merge:
		return nil
	case ok:
		return fmt.Errorf("keep the merge %s#%d that task %s of %s took: it took %s#%d on generation %d already",
			merge.Repo, merge.Number, task, issue, held.Repo, held.Number, generation)
	}
	_, err = store.MarkProcessed(ctx, tx, TakenMergeSource, takenMergeKey(issue, generation, task, merge))
	return err
}

// carryTakenMerges keeps each task's witness on generation from of issue on generation to
// (KeepTakenMerge), in task order: the same witness there already is kept once, and another
// witness of the task there fails the carry.
func carryTakenMerges(ctx context.Context, store Store, tx pgx.Tx, issue string, from, to uint64) error {
	taken, err := TakenMerges(ctx, tx, issue, from)
	if err != nil {
		return err
	}
	for _, task := range slices.Sorted(maps.Keys(taken)) {
		if err := KeepTakenMerge(ctx, store, tx, issue, to, task, taken[task]); err != nil {
			return err
		}
	}
	return nil
}
