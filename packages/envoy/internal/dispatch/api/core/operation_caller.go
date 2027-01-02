package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// OperationCaller is who sent the request of an operation. Broker says whether the request presented a
// credential of the secrets broker, and Project is the project that the credential is bound to.
type OperationCaller struct {
	Actor   model.Actor `json:"-" dispatch:"private"`
	Broker  bool        `json:"-" dispatch:"private"`
	Project ProjectTie  `json:"-" dispatch:"private"`
}

// OperationCallerOf reads the caller that the layers of the route admitted.
func OperationCallerOf(ctx context.Context) (OperationCaller, error) {
	request, ok := routing.RequestOf(ctx)
	if !ok {
		return OperationCaller{}, ErrNoAdmittedCaller
	}
	admitted, _, err := request.Callers.Admitted()
	if err != nil {
		return OperationCaller{}, err
	}
	actor, sent := admitted.(model.Actor), &http.Request{Header: request.Headers}
	_, broker := ciphertoken.Presented(sent)
	return OperationCaller{Actor: actor, Broker: broker, Project: ProjectOfCaller(sent, actor)}, nil
}

// OperationWriter is what RequestWriter answers of a request whose body names supplied as its writer, or
// nobody where supplied is nil.
func OperationWriter(ctx context.Context, supplied *model.Actor) (IssueWriter, error) {
	caller, err := OperationCallerOf(ctx)
	if err != nil {
		return IssueWriter{}, err
	}
	request, _ := routing.RequestOf(ctx)
	recorded, err := request.Callers.From(supplied)
	if err != nil {
		return IssueWriter{}, err
	}
	return IssueWriter{
		Actor: recorded.(model.Actor), Credential: caller.Actor.Credential, Caller: caller.Actor, CallerProject: caller.Project,
	}, nil
}
