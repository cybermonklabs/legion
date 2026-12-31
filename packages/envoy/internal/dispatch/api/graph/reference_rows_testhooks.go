//go:build testhooks

package graph

func (s *Server) afterReferenceViewer() {
	if hook := s.Hooks.AfterReferenceViewer; hook != nil {
		hook()
	}
}
