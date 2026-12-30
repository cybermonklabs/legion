package core

import (
	"encoding/json"
	"errors"

	"io/fs"
	"net/http"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
)

func noteActingAgent(r *http.Request, actor model.Actor) {
	if actor.Act == nil {
		return
	}
	if actor.Act.Session != "" {
		accesslog.Note(r.Context(), accesslog.KindSession, actor.Act.Session)
		return
	}
	accesslog.NoteToken(r.Context(), accesslog.KindToken, actor.ID, actor.Act.TokenID)
}

func (s *Server) requireAgentSecrets(w http.ResponseWriter, r *http.Request) (*cipher.Client, bool) {
	if s.Deps.AgentSecrets == nil {
		WriteError(w, r, apicode.FeatureOff, "agent-secrets is not configured on this Dispatch")
		return nil, false
	}
	return s.Deps.AgentSecrets, true
}

func (s *Server) DecidingBrokerCaller(w http.ResponseWriter, r *http.Request) (model.Actor, *cipher.Client, bool) {
	return s.brokerCaller(w, r, true)
}

func (s *Server) ReadingBrokerCaller(w http.ResponseWriter, r *http.Request) (model.Actor, *cipher.Client, bool) {
	return s.brokerCaller(w, r, false)
}

func (s *Server) brokerCaller(w http.ResponseWriter, r *http.Request, deciding bool) (model.Actor, *cipher.Client, bool) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return model.Actor{}, nil, false
	}
	if deciding {
		noteActingAgent(r, actor)
	}
	client, ok := s.requireAgentSecrets(w, r)
	return actor, client, ok
}

func RelayBrokerResponse(w http.ResponseWriter, r *http.Request, body json.RawMessage, err error) {
	if err != nil {
		var brokerErr *cipher.Error
		if errors.As(err, &brokerErr) {
			w.Header().Set("Content-Type", "application/json")
			if brokerErr.Status == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
				w.Header().Set("Retry-After", brokerErr.RetryAfter)
			}
			w.WriteHeader(brokerErr.Status)
			_, _ = w.Write(brokerErr.Body)
			return
		}
		writeBrokerUnanswered(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func writeBrokerUnanswered(w http.ResponseWriter, r *http.Request, err error) {
	var tokenErr *cipher.AccountTokenError
	if errors.As(err, &tokenErr) {
		reason := tokenErr.Err.Error()
		var pathErr *fs.PathError
		if errors.As(tokenErr.Err, &pathErr) {
			reason = fileerr.Class(tokenErr.Err)
		}
		errorlines.Logger(r.Context(), nil).Error("dispatch: cannot read its ServiceAccount token for the secrets broker", "setting", tokenErr.Setting, "reason", reason)
		WriteError(w, r, apicode.AgentSecretsAccountTokenUnreadable, "Dispatch cannot read its own ServiceAccount token for the secrets broker")
		return
	}
	WriteError(w, r, apicode.AgentSecretsUnavailable, "the secrets broker is unreachable")
}

func BrokerApproverAtBrowser(r *http.Request) bool {
	_, human, _ := AdmittedCallerOf(r)
	return human
}

type CredentialCapabilities struct {
	MachineCodePage bool `json:"machine_code_page"`
	DispatchSignIn  bool `json:"dispatch_sign_in"`
}

func (s *Server) GetCredentialCapabilities(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	capabilities := CredentialCapabilities{}
	if s.Deps.AgentSecrets != nil {
		served := s.Deps.AgentSecrets.Capabilities(r.Context())
		capabilities.MachineCodePage, capabilities.DispatchSignIn = served.DeviceGrant, served.DispatchSignIn
	}
	WriteJSON(w, http.StatusOK, capabilities)
}
