package api

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) requireCallerReads(w http.ResponseWriter, r *http.Request, missing error, of projectPath, beforeMissing ...func() error) bool {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	readable, err := s.callerReadsRow(r, caller, of)
	if err == nil && !readable {
		err = s.hiddenRowRefusal(r, missing, beforeMissing...)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	markReadCheckPassed(r.Context())
	return true
}

func (s *server) requireUUIDV2(w http.ResponseWriter, r *http.Request, id string, missing error) bool {
	if _, err := uuid.Parse(id); err != nil {
		s.writeHandlerError(w, r, missing)
		return false
	}
	return true
}

func (s *server) callerReadsRow(r *http.Request, caller model.Actor, of projectPath) (bool, error) {
	viewer, err := s.requestViewer(requestWithViewer(r, caller).Context())
	if err != nil {
		return false, err
	}
	found, sees, err := readSightRow(r.Context(), s.deps.Store.Pool, of, r, viewer)
	return found && sees, err
}

func (s *server) hiddenRowRefusal(r *http.Request, missing error, beforeMissing ...func() error) error {
	covers, scoped := s.callerProject(r)
	if !scoped {
		for _, refusal := range beforeMissing {
			if err := refusal(); err != nil {
				return err
			}
		}
		return missing
	}
	token := resolvedCredential(r.Context())
	return outsideScopeRefusal(covers, token != nil && token.Delegated)
}
