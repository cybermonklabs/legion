//go:build testhooks

package api

func (s *server) afterReferenceViewer() {
	if hook := s.Hooks.AfterReferenceViewer; hook != nil {
		hook()
	}
}
