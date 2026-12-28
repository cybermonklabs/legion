package workflow

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func assignedReviewReport(s State, at core.Time, r Report) (State, []Effect) {
	st := &stepping{s: s, at: at}
	st.spend(r)
	if r.Verdict == VerdictFail {
		st.emit(Effect{Kind: EffectRecordDefect, Defect: Defect{Task: r.Task, Role: r.Role, Head: r.Commit,
			Why: fmt.Sprintf("%s (assigned review report %s)", r.Summary, r.Record)}})
	}
	st.emit(Effect{Kind: EffectJudgeClose})
	return st.s, st.effects
}
