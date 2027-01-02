//go:build testhooks

package statekit

type QuestionsTestHooks struct {
	AfterReferencesViewer  func() `json:"-" dispatch:"private"`
	BetweenPersonPageReads func() `json:"-" dispatch:"private"`
}

func (h *QuestionsTestHooks) RunAfterReferencesViewer() {
	if h.AfterReferencesViewer != nil {
		h.AfterReferencesViewer()
	}
}

func (h *QuestionsTestHooks) BeforePersonPageRows() {
	if h.BetweenPersonPageReads != nil {
		h.BetweenPersonPageReads()
	}
}
