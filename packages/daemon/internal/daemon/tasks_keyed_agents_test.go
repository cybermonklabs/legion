package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func (r *tasksRig) took(task string, at phase.Phase) int {
	count := 0
	for _, step := range r.walked {
		if step.task == task && step.phase == string(at) {
			count++
		}
	}
	return count
}
