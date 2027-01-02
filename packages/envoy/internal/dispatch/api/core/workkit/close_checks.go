package workkit

import (
	"iter"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/resultkit"
)

func (change StatusChange) ClosingSteps(named string, steps []StatusChangeStep) iter.Seq2[string, *resultkit.CloseBasisEdit] {
	return func(yield func(string, *resultkit.CloseBasisEdit) bool) {
		for _, step := range steps {
			if !step.Closes() {
				continue
			}
			var edit *resultkit.CloseBasisEdit
			if step.Key == named {
				edit = change.CloseEdit
			}
			if !yield(step.Key, edit) {
				return
			}
		}
	}
}
