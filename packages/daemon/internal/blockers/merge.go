package blockers

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func finished(rows map[string]Row, key string) bool {
	row, ok := rows[key]
	return ok && (row.Status == record.DoneStatus || row.confirmedMerge())
}

func (row Row) confirmedMerge() bool {
	merge := row.currentMerge()
	return merge != nil && merge.MergedAt(merge.ReadAt)
}

func (row Row) currentMerge() *record.BlockerMerge {
	if row.Merge != nil && row.Merge.Seq >= row.Seq {
		return row.Merge
	}
	return nil
}

func UnfinishedStarted(rows map[string]Row, key string) []string {
	return unfinishedStarted(rows, key, rows[key])
}

func unfinishedStarted(rows map[string]Row, key string, row Row) []string {
	unfinished := []string{}
	for _, blocker := range row.Blockers {
		if row.Accepted[blocker] != "" || finished(rows, blocker) {
			continue
		}
		merge := rows[blocker].currentMerge()
		if linkedAt, found := merge.LinkedAt(key); !found || !merge.MergedSince(linkedAt) {
			unfinished = append(unfinished, blocker)
		}
	}
	return unfinished
}

// Blocking is what holds a declared wait of a started issue: the blockers UnfinishedStarted
// names under the acceptances of the issue's own generation, as JudgeLine reads them. A blocker
// in the icebox is no longer worked, so a wait on it would never end.
func Blocking(rows map[string]Row, issue record.Issue) []string {
	row := rows[issue.Key]
	if row.acceptedGeneration != issue.Generation {
		row.Accepted = nil
	}
	return slices.DeleteFunc(unfinishedStarted(rows, issue.Key, row), func(blocker string) bool {
		return rows[blocker].Status == "icebox"
	})
}
