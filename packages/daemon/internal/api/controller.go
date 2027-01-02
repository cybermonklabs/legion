package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	ControllerCredentialCaller  = "controller_credential"
	invalidControllerCapability = "INVALID_CONTROLLER_CAPABILITY"
)

type ControllerStore interface {
	MintControllerThen(ctx context.Context, project string, capabilityHash []byte, onCommit func(generation uint64)) (uint64, error)
	Controller(ctx context.Context, project string) (controller.Record, bool, error)
	RegisterController(ctx context.Context, project string, generation uint64, session string, secretHash []byte, at time.Time, pluginContract int) (bool, error)
}

type ControllerSecretRequest struct {
	PluginContract int `json:"pluginContract"`
}

type ControllerSecretResponse struct {
	Secret           string                `json:"secret"`
	DesignGateSteps  []record.DesignStep   `json:"designGateSteps"`
	RoleProfile      string                `json:"roleProfile,omitempty"`
	RepositoryRole   string                `json:"repositoryRole,omitempty"`
	RepositorySkills []RepositorySkillFile `json:"repositorySkills,omitempty"`
}

type RepositorySkillFile struct {
	Path       string `json:"path"`
	Content    []byte `json:"content"`
	Executable bool   `json:"executable,omitempty"`
}

var RepositorySkillDirs = [...]string{".omp/skills", ".claude/skills"}

type ControllerRepository struct {
	Role   string
	Skills []RepositorySkillFile
}

// WatchedWorkflow is an entry of the controller registration's `watchedWorkflows`, which no daemon
// fills: shapeAnswer serves the key only to a caller between the watched-workflows entry and the
// daemon-slack-and-watched-workflows-gone entry, whose records describe it.
type WatchedWorkflow struct {
	Owner    string   `json:"owner"`
	Repo     string   `json:"repo"`
	Workflow string   `json:"workflow"`
	Events   []string `json:"events"`
}

type ControllerCredentialRequest struct {
	Secret  string `json:"secret"`
	Default string `json:"default,omitempty"`
}

type ControllerCredentialResponse struct {
	Owners    map[string]ControllerOwnerCredential `json:"owners"`
	Default   string                               `json:"default"`
	App       string                               `json:"app"`
	ExpiresAt string                               `json:"expiresAt"`
	Renames   []ControllerRename                   `json:"renames,omitempty"`
	Installed []string                             `json:"installed"`
}

type ControllerOwnerCredential struct {
	Hosts  string `json:"hosts"`
	Config string `json:"config"`
}

type ControllerRename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type ControllerRegisterResponse struct {
	ClaimToken       claim.Token           `json:"claimToken"`
	Role             claim.Role            `json:"role"`
	Generation       uint64                `json:"generation"`
	Secret           string                `json:"secret"`
	Replaces         string                `json:"replaces,omitempty"`
	WatchedWorkflows []WatchedWorkflow     `json:"watchedWorkflows,omitempty"`
	RepositorySkills []RepositorySkillFile `json:"repositorySkills,omitempty"`
}

func (s *server) controllerSecret(w http.ResponseWriter, r *http.Request) {
	if !s.operatorAuthorized(r) {
		s.log.Warn("api: refused a controller secret: no operator bearer, or the wrong one")
		s.refuse(w, r, http.StatusForbidden, invalidOperatorToken)
		return
	}
	if s.controllerLaunched {
		s.log.Warn("api: refused a controller secret: this daemon launches the project's controller itself")
		s.refuse(w, r, http.StatusConflict,
			"this daemon launches the project's controller itself (controller: daemon), so legion controller start has none to start")
		return
	}
	var req ControllerSecretRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if req.PluginContract != DaemonAPIVersion() {
		s.log.Warn("api: refused a controller secret: legion controller start holds the plugin to another daemon API contract",
			"pluginContract", req.PluginContract, "daemonApiVersion", DaemonAPIVersion())
		named := "names no daemon API contract"
		if req.PluginContract != 0 {
			named = fmt.Sprintf("holds the controller's pi-legion to daemon API contract %d", req.PluginContract)
		}
		s.refuse(w, r, http.StatusConflict, fmt.Sprintf(
			"legion controller start %s; this daemon requires %d: run legion controller start with legion and legiond from this daemon's release",
			named, DaemonAPIVersion()))
		return
	}
	var repository ControllerRepository
	if s.controllerRepository != nil {
		read, err := s.controllerRepository(r.Context())
		if err != nil {
			s.log.Warn("api: refused a controller secret: the controller's repository role file or its skills could not be read", "error", err)
			s.refuse(w, r, http.StatusServiceUnavailable, "controller secret failed: "+err.Error())
			return
		}
		repository = read
	}
	secret := rand.Text()
	s.controllerMu.Lock()
	defer s.controllerMu.Unlock()
	if _, err := s.controller.MintControllerThen(context.WithoutCancel(r.Context()), s.project, capabilityHash(secret), s.revokeReplacedControllers); err != nil {
		s.log.Error("api: mint a controller capability", "error", err)
		s.refuse(w, r, http.StatusInternalServerError, "controller secret failed: the daemon could not record it")
		return
	}
	s.writeUnparsedAnswer(w, r, http.StatusOK, ControllerSecretResponse{Secret: secret, DesignGateSteps: s.steps,
		RoleProfile: runtime.RebuiltRoleProfile, RepositoryRole: repository.Role, RepositorySkills: repository.Skills})
}

// RecordLaunchedController writes the record of a controller that the daemon launched. It replaces the record before
// it, whose grants replaced revokes. The caller holds the lock of the record.
func RecordLaunchedController(ctx context.Context, records ControllerStore, project, session string, secretHash []byte, contract int, replaced func(generation uint64)) (bool, error) {
	generation, err := records.MintControllerThen(ctx, project, controller.UnheldCapability(), replaced)
	if err != nil {
		return false, err
	}
	return records.RegisterController(ctx, project, generation, session, secretHash, time.Now().UTC(), contract)
}

func (s *server) revokeReplacedControllers(generation uint64) {
	s.grants.RevokeControllersBelow(generation)
	s.log.Info("api: minted a controller capability; the previous controller's registration and grants are revoked", "generation", generation)
}

func (s *server) controllerGitHubCredential(w http.ResponseWriter, r *http.Request) {
	if s.controllerLaunched {
		s.log.Warn("api: refused a controller GitHub credential: this daemon launches the project's controller itself")
		s.writeFailure(w, r, http.StatusConflict, "CONTROLLER_LAUNCHED",
			"this daemon launches the project's controller itself (controller: daemon), so legion controller start has none to start")
		return
	}
	var req ControllerCredentialRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if !s.requireFailureFields(w, r, field{"secret", req.Secret}) {
		return
	}
	matched, err := s.controllerCapabilityCurrent(r, req.Secret)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the controller record for a GitHub credential")
		s.writeFailure(w, r, http.StatusInternalServerError, "CONTROLLER_RECORD_UNREADABLE", "could not read the controller record")
		return
	}
	if !matched {
		s.log.Warn("api: refused a controller GitHub credential: " + invalidControllerCapability)
		s.writeFailure(w, r, http.StatusForbidden, invalidControllerCapability,
			"the controller capability is not the current one: a later legion controller start replaced it")
		return
	}
	if req.Default != "" && !ghconfig.IsOwner(strings.ToLower(req.Default)) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_DEFAULT_OWNER", "default is not a GitHub login")
		return
	}
	if s.tokens == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE", "GitHub token source is unavailable")
		return
	}
	read := appauth.NewInstalled()
	bundle, err := appauth.ControllerCredential(s.tokens, s.served, s.renames, read, nil, s.log)(githubrate.WithCaller(r.Context(), ControllerCredentialCaller), req.Default)
	switch {
	case errors.Is(err, runtime.ErrNoGitHubOwner):
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_OWNER_UNCONFIGURED", "the review App is installed on no account, so the controller has no GitHub owner")
		return
	case errors.Is(err, appauth.ErrDefaultOwnerNotInstalled):
		s.log.Warn("api: refused a controller GitHub credential: DEFAULT_OWNER_NOT_INSTALLED", "default", strings.ToLower(req.Default))
		s.writeFailure(w, r, http.StatusBadRequest, "DEFAULT_OWNER_NOT_INSTALLED", err.Error())
		return
	case appauth.NarrowingRefused(err):
		s.log.Warn("api: refused a controller GitHub credential: DEFAULT_OWNER_UNREACHABLE", "default", strings.ToLower(req.Default), "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "DEFAULT_OWNER_UNREACHABLE", err.Error())
		return
	case err != nil:
		s.logRequestFailure(r, err, "api: mint the controller's GitHub App tokens")
		s.writeFailure(w, r, http.StatusBadGateway, "GITHUB_TOKEN_FAILED", "GitHub token exchange failed")
		return
	}
	app, err := appauth.AppRoleFor(claim.RoleController, appauth.Planned{})
	if err != nil {
		s.logRequestFailure(r, err, "api: the controller's GitHub App")
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE", err.Error())
		return
	}
	installed, _ := read.Owners(app)
	if installed == nil {
		installed = []string{}
	}
	answer := ControllerCredentialResponse{
		Owners:    make(map[string]ControllerOwnerCredential, len(bundle.Dirs)),
		Default:   bundle.Default,
		App:       bundle.Dirs[bundle.Default].App,
		Installed: installed,
	}
	for _, pair := range bundle.Pairs {
		answer.Renames = append(answer.Renames, ControllerRename{From: pair.From.String(), To: pair.To.String()})
	}
	var soonest time.Time
	for owner, rendered := range bundle.Dirs {
		answer.Owners[owner] = ControllerOwnerCredential{Hosts: rendered.Hosts, Config: rendered.Config}
		if soonest.IsZero() || rendered.ExpiresAt.Before(soonest) {
			soonest = rendered.ExpiresAt
		}
	}
	answer.ExpiresAt = soonest.UTC().Format(timeFormat)
	s.log.Info("api: controller github credential served", "app", answer.App, "expiresAt", soonest, "owners", bundle.DirNames(), "installed", installed)
	s.writeUnparsedAnswer(w, r, http.StatusOK, answer)
}

func (s *server) controllerCapabilityCurrent(r *http.Request, secret string) (bool, error) {
	s.controllerMu.Lock()
	defer s.controllerMu.Unlock()
	stored, found, err := s.controller.Controller(r.Context(), s.project)
	if err != nil {
		return false, err
	}
	return found && subtle.ConstantTimeCompare(stored.CapabilityHash, capabilityHash(secret)) == 1, nil
}

func (s *server) registerController(w http.ResponseWriter, r *http.Request, req claim.RegisterRequest) {
	ctx := context.WithoutCancel(r.Context())
	s.controllerMu.Lock()
	defer s.controllerMu.Unlock()
	stored, found, err := s.controller.Controller(ctx, s.project)
	if err != nil {
		s.log.Error("api: read the controller record for a registration", "error", err)
		s.refuse(w, r, http.StatusInternalServerError, "register failed: the daemon could not read its controller record")
		return
	}
	if !found || subtle.ConstantTimeCompare(stored.CapabilityHash, capabilityHash(req.BootToken)) != 1 {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		return
	}
	if req.PluginContract != DaemonAPIVersion() {
		s.log.Warn("api: refused a controller registration: its plugin speaks another daemon API contract",
			"session", req.SessionID, "pluginContract", req.PluginContract, "daemonApiVersion", DaemonAPIVersion())
		s.refuse(w, r, http.StatusConflict, fmt.Sprintf(
			"pi-legion speaks daemon API contract %d; this daemon requires %d", req.PluginContract, DaemonAPIVersion()))
		return
	}
	secret := rand.Text()
	registered, err := s.controller.RegisterController(ctx, s.project, stored.Generation, req.SessionID, capabilityHash(secret), time.Now().UTC(), req.PluginContract)
	if err != nil {
		s.log.Error("api: record a controller registration", "error", err)
		s.refuse(w, r, http.StatusInternalServerError, "register failed: the daemon could not record it")
		return
	}
	if !registered {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		return
	}
	token := claim.ControllerToken(s.project)
	s.log.Info("api: controller registered", "claim", token, "generation", stored.Generation,
		"session", req.SessionID, "agent", req.AgentID)
	if s.controllerRegistered != nil {
		s.controllerRegistered(ctx, supervise.Claim{Token: token, Project: s.project, Role: claim.RoleController,
			Session: req.SessionID, SessionFile: req.OmpSessionFile})
	}
	s.writeAnswer(w, r, AnswerRegisterController, http.StatusOK, ControllerRegisterResponse{
		ClaimToken: token,
		Role:       claim.RoleController,
		Generation: stored.Generation,
		Secret:     secret,
	})
}

func (s *server) registerLaunchedController(w http.ResponseWriter, r *http.Request, req claim.RegisterRequest, launch BootToken, m *supervise.Machine) {
	ctx, decided := s.decision(r, launch.Claim)
	secret := rand.Text()
	s.controllerMu.Lock()
	defer s.controllerMu.Unlock()
	ended, err := s.registration(ctx, w, r, decided, m, supervise.RequestRegister{
		Claim: launch.Claim, Generation: launch.Generation, Session: req.SessionID, SessionFile: req.OmpSessionFile,
		CapabilityHash: capabilityHash(secret), PluginContract: req.PluginContract,
	})
	if !ended {
		return
	}
	defer decided()
	if err != nil {
		s.claimFailure(w, r, "register", launch.Claim, err)
		return
	}
	replaced := replacedSession(m.Claim(), req.SessionID)
	registered, err := RecordLaunchedController(ctx, s.controller, s.project, req.SessionID, capabilityHash(secret), req.PluginContract, s.revokeReplacedControllers)
	if err != nil || !registered {
		s.logFailure("api: record the launched controller's registration", "claim", launch.Claim, "registered", registered, "error", err)
		s.refuse(w, r, http.StatusInternalServerError, "register failed: the daemon could not record its controller")
		return
	}
	s.log.Info("api: launched controller registered", "claim", launch.Claim, "generation", launch.Generation,
		"session", req.SessionID, "agent", req.AgentID, "pluginContract", req.PluginContract)
	var skills []RepositorySkillFile
	if s.controllerSkills != nil {
		skills = s.controllerSkills()
	}
	s.writeAnswer(w, r, AnswerRegisterController, http.StatusOK, ControllerRegisterResponse{
		ClaimToken:       launch.Claim,
		Role:             claim.RoleController,
		Generation:       launch.Generation,
		Secret:           secret,
		Replaces:         replaced,
		RepositorySkills: skills,
	})
}

func (s *server) servingController(stored controller.Record) bool {
	if !s.controllerLaunched {
		return true
	}
	m, ok := s.supervisor.Machine(claim.ControllerToken(s.project))
	if !ok || m == nil {
		return false
	}
	c := m.Published()
	return c.Session != "" && storetext.Text(c.Session) == stored.Session && len(c.CapabilityHash) != 0 &&
		subtle.ConstantTimeCompare(c.CapabilityHash, stored.SecretHash) == 1 && s.bootTokens.serves(c)
}

func (s *server) controllerSessionGrant(w http.ResponseWriter, r *http.Request, req GrantRequest) {
	s.controllerMu.Lock()
	defer s.controllerMu.Unlock()
	stored, found, err := s.controller.Controller(r.Context(), s.project)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the controller record for a grant")
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return
	}
	if !found || !controllerSessionRegistered(stored, req.SessionID, req.Secret) || !s.servingController(stored) {
		s.writeFailure(w, r, http.StatusForbidden, "INVALID_SESSION_SECRET", claim.InvalidSecret.Message)
		return
	}
	if s.refuseIfStaleController(w, r, stored) {
		return
	}
	grant, err := s.grants.MintController(req.SessionID, stored.Generation)
	if errors.Is(err, credential.ErrReplaced) {
		s.writeFailure(w, r, http.StatusForbidden, "INVALID_SESSION_SECRET", claim.InvalidSecret.Message)
		return
	}
	s.writeControllerGrant(w, r, grant, err)
}

// controllerStartGrant is the login of the controller's own commands. The secret is the one that the
// controller was started with: the capability of legion controller start, or the boot token of the
// daemon's own launch. A later start replaces it.
func (s *server) controllerStartGrant(w http.ResponseWriter, r *http.Request, secret string) {
	s.controllerMu.Lock()
	defer s.controllerMu.Unlock()
	stored, current, err := s.controllerStartedWith(r.Context(), secret)
	switch {
	case err != nil:
		s.logRequestFailure(r, err, "api: read the controller record for a login")
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return
	case !current:
		s.writeFailure(w, r, http.StatusForbidden, invalidControllerCapability,
			"this is not the secret of the project's present controller: a later start of the controller replaced it, or the controller was stopped")
		return
	}
	// The grant is the controller's, whatever session it registered, and ends when a later start replaces it.
	grant, err := s.grants.MintController(string(claim.ControllerToken(s.project)), stored.Generation)
	s.writeControllerGrant(w, r, grant, err)
}

// controllerStartedWith answers the controller's record, and whether secret is the one that the present
// controller was started with.
func (s *server) controllerStartedWith(ctx context.Context, secret string) (controller.Record, bool, error) {
	stored, found, err := s.controller.Controller(ctx, s.project)
	if err != nil || s.controllerLaunched {
		current := false
		if err == nil {
			current, err = s.controllersBootToken(ctx, secret)
		}
		return stored, current, err
	}
	return stored, found && subtle.ConstantTimeCompare(stored.CapabilityHash, capabilityHash(secret)) == 1, nil
}

func (s *server) controllersBootToken(ctx context.Context, token string) (bool, error) {
	launch, known, err := s.bootTokens.Resolve(ctx, token)
	if err != nil || !known || launch.Claim != claim.ControllerToken(s.project) {
		return false, err
	}
	m, found := s.supervisor.Machine(launch.Claim)
	if !found {
		return false, nil
	}
	c := m.Claim()
	return c.Generation == launch.Generation && supervise.HoldsCapability(c.State), nil
}

func controllerSessionRegistered(stored controller.Record, session, secret string) bool {
	return controllerSecretHeld(stored, secret) && stored.Session == storetext.Text(session)
}

func controllerSecretHeld(stored controller.Record, secret string) bool {
	return stored.Registered() && subtle.ConstantTimeCompare(stored.SecretHash, capabilityHash(secret)) == 1
}

func (s *server) refuseIfStaleController(w http.ResponseWriter, r *http.Request, stored controller.Record) bool {
	if !s.controllerLaunched {
		if stored.PluginContract == DaemonAPIVersion() {
			return false
		}
		s.logStaleRefusal(r, "session", stored.Session, stored.PluginContract)
		refusal := claim.StaleControllerContract(stored.PluginContract, DaemonAPIVersion())
		s.writeFailure(w, r, http.StatusConflict, "STALE_PLUGIN_CONTRACT", refusal.Message)
		return true
	}
	m, found := s.supervisor.Machine(claim.ControllerToken(s.project))
	if !found {
		return false
	}
	c := m.Claim()
	got, stale := s.staleClaim(c)
	if !stale {
		return false
	}
	s.logStaleRefusal(r, "session", stored.Session, got)
	refusal := claim.StalePluginContract(got, DaemonAPIVersion())
	s.writeFailure(w, r, http.StatusConflict, "STALE_PLUGIN_CONTRACT", refusal.Message)
	return true
}

func (s *server) refuseIfStaleControllerSession(w http.ResponseWriter, r *http.Request, sessionID, secret string) bool {
	s.controllerMu.Lock()
	record, found, err := s.controller.Controller(r.Context(), s.project)
	s.controllerMu.Unlock()
	if err != nil || !found || !controllerSessionRegistered(record, sessionID, secret) {
		return false
	}
	return s.refuseIfStaleController(w, r, record)
}

func (s *server) writeControllerGrant(w http.ResponseWriter, r *http.Request, grant credential.Grant, err error) {
	if err != nil {
		s.log.Error("api: mint controller grant", "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return
	}
	s.writeAnswer(w, r, AnswerGrant, http.StatusOK, GrantResponse{GrantID: grant.ID, ExpiresAt: grant.ExpiresAt.UTC().Format(timeFormat)})
}
