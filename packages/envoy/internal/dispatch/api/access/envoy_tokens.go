package access

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	agentTokenReachesNoProject = "this agent token has to be held to projects, and its person sees none that it lists: make one in Dispatch's Settings that lists projects"
	sessionProofRefusal        = "the request needs one DPoP proof, signed just now for this request, this session and this agent token, and used once: sign a new one"
)

var (
	envoyTokenWithoutAgentTokenRefusal = apicode.Refusal{Condition: apicode.EnvoyTokenWithoutAgentToken, Code: apicode.AgentTokenRequired}
	sessionProofMissingRefusal         = apicode.Refusal{Condition: apicode.SessionProofMissing, Code: apicode.SessionProofInvalid}
	agentTokenReachesNoProjectRefusal  = apicode.Refusal{Condition: apicode.AgentTokenReachesNoProject, Code: apicode.ProjectsRequired}
)

var brokerEnvoyTokenCall = BrokerCall{
	Routes: []string{"POST /v1/session-tokens"},
	Refusals: []apicode.Refusal{
		{Condition: apicode.BrokerAgentTokenEnded, Code: apicode.AgentTokenEnded},
		{Condition: apicode.BrokerHoldUncheckable, Code: apicode.HoldUncheckable},
		{Condition: apicode.BrokerMembershipHeld, Code: apicode.MembershipHeld},
		{Condition: apicode.BrokerNativePathRequired, Code: apicode.NativePathRequired},
		brokerProjectAccessUnavailableRefusal,
		{Condition: apicode.BrokerProjectNotVisible, Code: apicode.ProjectNotVisible},
		{Condition: apicode.BrokerProjectsRequired, Code: apicode.ProjectsRequired},
		brokerRequestEndedRefusal, BrokerRequestTooLargeRefusal,
		{Condition: apicode.BrokerSessionProofInvalid, Code: apicode.SessionProofInvalid},
		{Condition: apicode.BrokerSessionTaken, Code: apicode.SessionTaken},
		{Condition: apicode.BrokerSessionTokenInvalid, Code: apicode.SessionTokenInvalid},
		{Condition: apicode.BrokerTryAgain, Code: apicode.TryAgain},
	},
}

func (s *Server) createEnvoyTokenV2(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !core.HoldsPersonalToken(caller) {
		core.WriteError(w, r, apicode.AgentTokenRequired, "a session gets its Envoy token for a personal agent token of Dispatch, which a person makes in Settings")
		return
	}
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	proofs := r.Header.Values("DPoP")
	if len(proofs) != 1 {
		core.WriteError(w, r, apicode.SessionProofInvalid, sessionProofRefusal)
		return
	}
	asked := cipherwire.SessionTokenRequest{
		Session: r.PathValue("session_id"), Person: model.CanonicalLogin(core.Deref(caller.Owner)),
		AgentToken: caller.Credential.TokenID, AgentTokenExpiresAt: &caller.Credential.TokenExpiresAt,
		Proof: proofs[0], ProofMethod: r.Method, ProofURL: s.Deps.BrokerTokens.ProofTarget(r),
	}
	var err error
	if asked.Projects, err = s.envoyTokenProjects(r, caller.Credential); err == nil {
		err = s.ActAsSoleSession(r, asked.Session)
	}
	if err == nil {
		asked.AgentTokenHash, err = s.markEnvoyTokenAsked(r.Context(), asked.AgentToken, asked.Person)
	}
	if err == nil {
		err = s.BeforeOutsideWrite(r.Context())
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := client.SessionToken(r.Context(), asked)
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokerEnvoyTokenCall)
		return
	}
	issued, err := answer.Read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, issued)
}

func (s *Server) envoyTokenProjects(r *http.Request, token *model.Credential) ([]string, error) {
	viewer, err := s.CallerViewer(r)
	if err != nil {
		return nil, err
	}
	projects := []string{}
	for _, key := range token.Projects {
		if viewer.Reads(key) {
			projects = append(projects, key)
		}
	}
	if len(projects) == 0 && (viewer.Restricted || len(token.Projects) > 0) {
		return nil, core.Errorf(apicode.ProjectsRequired, agentTokenReachesNoProject)
	}
	return projects, nil
}

func (s *Server) markEnvoyTokenAsked(ctx context.Context, id, owner string) (string, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var hash []byte
	err = store.AsOwner(ctx, tx, store.OwnerManagesPersonalTokens, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			update agent_tokens set envoy_token_asked_at = now()
			where id = $1 and owner = $2 and revoked_at is null
			returning token_hash
		`, id, owner).Scan(&hash)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", core.Errorf(apicode.TokenRevoked, "agent token has been revoked")
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("mark agent token %s as one that asked for an Envoy token: %w", id, err)
	}
	return base64.RawURLEncoding.EncodeToString(hash), nil
}
