package core

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) BrokerCredentialActor(r *http.Request) (model.Actor, bool, error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, false, ErrNoAdmittedCaller
	}
	if _, presented := ciphertoken.Presented(r); !presented {
		return model.Actor{}, false, nil
	}
	return actor, true, nil
}

// CallerProject is the project that the request's broker token is bound to. Every other
// credential is bound to none.
func (s *Server) CallerProject(r *http.Request) (ProjectTie, error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ProjectTie{}, ErrNoAdmittedCaller
	}
	return ProjectOfCaller(r, actor), nil
}

// CallerProjectIn is CallerProject for the caller that ctx carries: of all credentials, only a broker
// token gives its actor a project.
func CallerProjectIn(ctx context.Context) (ProjectTie, error) {
	actor, _, ok := AdmittedCallerIn(ctx)
	if !ok {
		return ProjectTie{}, ErrNoAdmittedCaller
	}
	return TieOf(actor), nil
}

// ProjectWriteRefusal is why the caller that ctx carries may not write to the row that resolve finds by path, and nil where it may.
// A credential that is bound to one project writes there alone, and every other caller writes wherever it reads.
func (s *Server) ProjectWriteRefusal(ctx context.Context, resolve ProjectResolver, path PathValues) error {
	tie, err := CallerProjectIn(ctx)
	if err != nil || !tie.Tied() {
		return err
	}
	caller, _, admitted := AdmittedCallerIn(ctx)
	if !admitted {
		return ErrNoAdmittedCaller
	}
	reader, err := s.RequestViewer(WithRequestViewer(ctx, caller))
	if err != nil {
		return err
	}
	token := caller.Credential
	delegated := token != nil && token.Delegated
	reader.Restricted = reader.Restricted || delegated || token != nil && token.ResultsOnly
	project, private, err := resolve(ctx, s.Database(), path)
	if err != nil {
		return fmt.Errorf("read the project of the write's target: %w", err)
	}
	if project == "" || !access.CredentialCovers(tie.Credential(reader, token), project, private) {
		return OutsideScopeRefusal(tie, delegated)
	}
	return nil
}

func (s *Server) CallerSession(r *http.Request) (string, bool, error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil {
		return "", false, err
	}
	if !broker || actor.Kind != "session" || actor.ID == "" {
		return "", false, nil
	}
	return actor.ID, true, nil
}
