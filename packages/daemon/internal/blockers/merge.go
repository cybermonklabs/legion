package blockers

import "github.com/sjawhar/legion/daemon/internal/record"

func finished(rows map[string]Row, key string) bool {
	row, ok := rows[key]
	return ok && (row.completedByClose() || row.confirmedMerge())
}

func (row Row) completedByClose() bool {
	return row.Status == record.DoneStatus && row.CancelledCloseSeq == 0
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
		kind := row.Accepted[blocker]
		if kind == "merge" || (kind == "done" && rows[blocker].CancelledCloseSeq == 0) || finished(rows, blocker) {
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
// names under the acceptances of the issue's own generation, as JudgeLine reads them.
func Blocking(rows map[string]Row, issue record.Issue) []string {
	row := rows[issue.Key]
	if row.acceptedGeneration != issue.Generation {
		row.Accepted = nil
	}
	return unfinishedStarted(rows, issue.Key, row)
}
