package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) PageCallerOf(r *http.Request) (PageCaller, error) {
	caller, human, err := s.OptionalActor(r)
	if err != nil {
		return PageCaller{}, err
	}
	page := PageCaller{Caller: caller, Human: human}
	if !caller.Credential.Holds(model.ScopePerson) {
		return page, errNoPagePerson
	}
	return page, nil
}
