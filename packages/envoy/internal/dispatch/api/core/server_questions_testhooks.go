//go:build testhooks

package core

type questionsTestHooks struct {
	AfterReferencesViewer  func() `json:"-" dispatch:"private"`
	BetweenPersonPageReads func() `json:"-" dispatch:"private"`
}

func (h *questionsTestHooks) RunAfterReferencesViewer() {
	if h.AfterReferencesViewer != nil {
		h.AfterReferencesViewer()
	}
}

func (h *questionsTestHooks) beforePersonPageRows() {
	if h.BetweenPersonPageReads != nil {
		h.BetweenPersonPageReads()
	}
}
