package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const maxRequestBytes = 1 << 20

type Supervisor interface {
	Machine(token claim.Token) (*supervise.Machine, bool)
	MachineOf(ctx context.Context, token claim.Token) (*supervise.Machine, func(), bool, error)
	Create(ctx context.Context, c supervise.Claim) (*supervise.Machine, func(), bool, error)
	ShownClaims(ctx context.Context) ([]supervise.Claim, error)
	ShownClaimsPage(ctx context.Context, after claim.Token, limit int) ([]supervise.Claim, bool, error)
	ClaimOfProject(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	IssueClaims(ctx context.Context, issue string) ([]supervise.Claim, error)
	TreeLiveClaims(ctx context.Context, tree string) ([]supervise.Claim, error)
	Step(ctx context.Context, token claim.Token) (supervise.StepRecord, error)
}

// register takes the session of a controller that a person starts. An agent that the daemon starts has no registration of its own.
func (s *server) register(w http.ResponseWriter, r *http.Request) {
	var req claim.RegisterRequest
	if !s.readRegisterBody(w, r, &req) || !s.requireFields(w, r,
		field{"bootToken", req.BootToken}, field{"sessionId", req.SessionID},
		field{"agentId", req.AgentID}, field{"ompSessionFile", req.OmpSessionFile},
	) {
		return
	}
	_, known, err := s.bootTokens.Resolve(r.Context(), req.BootToken)
	if err != nil {
		s.logRequestFailure(r, err, "api: resolve a registration's boot token")
		s.refuse(w, r, http.StatusInternalServerError, "register failed: the daemon could not resolve the boot token")
		return
	}
	if known || s.controllerLaunched {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		return
	}
	s.registerController(w, r, req)
}

func (s *server) authenticated(token claim.Token, secret string) (*supervise.Machine, supervise.Claim, bool) {
	m, ok := s.supervisor.Machine(token)
	if !ok {
		return nil, supervise.Claim{}, false
	}
	held := m.Claim()
	if len(held.CapabilityHash) == 0 || subtle.ConstantTimeCompare(held.CapabilityHash, capabilityHash(secret)) != 1 {
		return nil, supervise.Claim{}, false
	}
	return m, held, true
}

func capabilityHash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

func decodeJSON(w http.ResponseWriter, r *http.Request, into any, strict bool) ([]byte, error) {
	if requestDecoded != nil {
		requestDecoded(r.Pattern, reflect.TypeOf(into).Elem())
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if strict {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(into); err != nil {
		return body, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return body, errors.New("more than one JSON value")
	}
	return body, unstorableJSON(body)
}

func (s *server) refuseBadBody(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Warn("api: refused an undecodable request body", "route", r.URL.Path, "error", err)
	s.refuse(w, r, http.StatusBadRequest, "invalid request body: "+err.Error())
}

type identityCheck func(w http.ResponseWriter, r *http.Request, body []byte) bool

func (s *server) readBody(w http.ResponseWriter, r *http.Request, into any, check identityCheck) bool {
	body, err := decodeJSON(w, r, into, true)
	if err == nil {
		return true
	}
	if check != nil && check(w, r, body) {
		return false
	}
	s.refuseBadBody(w, r, err)
	return false
}

func (s *server) readRegisterBody(w http.ResponseWriter, r *http.Request, into *claim.RegisterRequest) bool {
	_, err := decodeJSON(w, r, into, false)
	if err != nil {
		s.refuseBadBody(w, r, err)
		return false
	}
	return true
}

func (s *server) staleClaim(c supervise.Claim) (int, bool) {
	if c.State == supervise.StateWorking {
		return c.PluginContract, false
	}
	return c.PluginContract, supervise.StaleRefusesCalls(c, DaemonAPIVersion(), s.pluginRelaunchable, s.noPluginInstall)
}

func (s *server) logStaleRefusal(r *http.Request, identityKey, identityValue string, got int) {
	s.log.Warn("api: refused a call from a process on another plugin contract",
		"route", r.URL.Path, identityKey, identityValue, "pluginContract", got, "daemonApiVersion", DaemonAPIVersion())
}

func (s *server) refuseIfStaleClaimFailure(w http.ResponseWriter, r *http.Request, c supervise.Claim) bool {
	got, stale := s.staleClaim(c)
	if !stale {
		return false
	}
	s.logStaleRefusal(r, "claim", string(c.Token), got)
	s.writeFailure(w, r, http.StatusConflict, "STALE_PLUGIN_CONTRACT", claim.StalePluginContract(got, DaemonAPIVersion()).Message)
	return true
}

type field struct{ name, value string }

func (s *server) requireFields(w http.ResponseWriter, r *http.Request, fields ...field) bool {
	for _, f := range fields {
		if strings.TrimSpace(f.value) == "" {
			s.refuse(w, r, http.StatusBadRequest, f.name+" is required")
			return false
		}
	}
	return true
}
