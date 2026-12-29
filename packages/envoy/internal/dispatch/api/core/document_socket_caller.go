package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// (documentSocketStillResolves) and the login check of a page's write (refuseChangedLogin) each
// a document holds it to the projects that credential reads (withinSeenDocument).
type PageCaller struct {
	Caller model.Actor `json:"-" dispatch:"private"`
	Human  bool        `json:"-" dispatch:"private"`
}

var errNoPagePerson = Errorf(apicode.Unauthorized,
	"this request's credential does not hold the "+model.ScopePerson+" scope, so it signs no person in to the page")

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

func (page PageCaller) Person() model.Actor {
	return personActor(page.Caller, page.Caller.Credential.Session)
}
