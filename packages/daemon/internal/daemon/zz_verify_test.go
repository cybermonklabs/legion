package daemon

import (
	"fmt"
	"testing"
)

func TestZZVerifying(t *testing.T) {
	t.Parallel()
	for _, parent := range []string{"", liveParent} {
		for _, gap := range []bool{false, true} {
			for name, hidden := range map[string]rootStep{"an edit": editRoot, "a close with proof": provenClose} {
				for _, listed := range []bool{false, true} {
					t.Run(fmt.Sprintf("parent %q, gap %t, %s, listed %t", parent, gap, name, listed), func(t *testing.T) {
						t.Parallel()
						h := newHistoryRig(t, rootEdit{field: "title", before: parent, after: parent})
						h.exec(`update issues set phase = 'verifying' where key = $1`, xpRoot)
						lost := h.store(hidden)
						if gap {
							board := gapLogBoard{h.served, lost.Revision}
							h.w.dispatch, h.queue.client = board, board
						}
						todo := h.store(todoRoot)
						if listed {
							h.list(false)
						} else {
							h.deliver(todo)
						}
						before := h.issue()
						h.admit()
						got, root := h.end(), h.issue()
						t.Errorf("ZZV parent %q gap %t hidden %s listed %t: first %s gen %d readmitted %d; then %s gen %d readmitted %d cursor %d ends %s start %s failing %q", parent, gap, name, listed,
							before.Phase, before.Generation, before.ReadmittedSeq, root.Phase, root.Generation, root.ReadmittedSeq, root.LastDispatchSeq, got.Ends, got.Start, got.Failing)
					})
				}
			}
		}
	}
}
