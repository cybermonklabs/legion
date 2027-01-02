package callerkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type PageCaller struct {
	Caller model.Actor `json:"-" dispatch:"private"`
	Human  bool        `json:"-" dispatch:"private"`
}

var ErrNoPagePerson = wirekit.Errorf(apicode.Unauthorized,
	"this request's credential does not hold the "+model.ScopePerson+" scope, so it signs no person in to the page")

func (page PageCaller) Person() model.Actor {
	return personActor(page.Caller, page.Caller.Credential.Session)
}

func PresentsAuthorization(r *http.Request) bool {
	_, present := auth.BearerToken(r)
	return present
}
