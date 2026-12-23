package blockers

import "github.com/sjawhar/legion/daemon/internal/record"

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

// UnfinishedStarted is the remaining blockers of a started issue. An acceptance belongs to the
// generation the store read; a past merge window counts only from the time Dispatch linked it.
func UnfinishedStarted(rows map[string]Row, key string) []string {
	row := rows[key]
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
