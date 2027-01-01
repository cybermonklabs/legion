package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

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

func PresentsAuthorization(r *http.Request) bool {
	_, present := auth.BearerToken(r)
	return present
}
