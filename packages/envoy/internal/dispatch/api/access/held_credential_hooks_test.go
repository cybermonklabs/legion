//go:build testhooks

package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) BeginPersonCredentialWriteForTest(r *http.Request, actor model.Actor, scopes []string, target string, relay bool) (func(), error) {
	write, err := s.beginPersonCredentialWrite(r, actor, scopes, target, relay)
	if err != nil {
		return nil, err
	}
	return write.close, nil
}

func (s *Server) CreateAgentTokenFromForTest(w http.ResponseWriter, r *http.Request, actor model.Actor, name string, scopes *[]string) {
	s.createAgentTokenFrom(w, r, actor, createAgentTokenInput{Name: name, Scopes: scopes})
}
