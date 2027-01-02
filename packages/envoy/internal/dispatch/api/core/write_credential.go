package core

import (
	"net/http"
)

// AskCredential runs question, which says whether r's credential stands, and keeps a yes for r's
// writes as of the time before it: the credential can end while the question, or what the request
// does with it, still waits.
func (s *Server) AskCredential(r *http.Request, question func() error) error {
	asked := s.Clock().Now()
	if err := question(); err != nil {
		return err
	}
	if held := WriteCredentialOf(r.Context()); held != nil {
		held.Mu.Lock()
		held.Asked = asked
		held.Mu.Unlock()
	}
	return nil
}
