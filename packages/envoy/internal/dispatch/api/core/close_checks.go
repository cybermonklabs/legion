package core

import (
	"iter"
)

func (change StatusChange) ClosingSteps(named string, steps []StatusChangeStep) iter.Seq2[string, *CloseBasisEdit] {
	return func(yield func(string, *CloseBasisEdit) bool) {
		for _, step := range steps {
			if !step.Closes() {
				continue
			}
			var edit *CloseBasisEdit
			if step.Key == named {
				edit = change.CloseEdit
			}
			if !yield(step.Key, edit) {
				return
			}
		}
	}
}
