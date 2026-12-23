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

// ControllerCredentialCaller is the caller kind (githubrate.WithCaller) of the GitHub calls the
// controller's credential route makes (controllerGitHubCredential): its read of the review App's
// installations and its mints of the controller's tokens, which the daemon's rate reading counts
// on each installation by it.
const ControllerCredentialCaller = "controller_credential"

// ControllerStore is the project's controller record: the capability `legion controller start`
// was last issued, and the session that registered with it (`store.Store`).
type ControllerStore interface {
	MintControllerThen(ctx context.Context, project string, capabilityHash []byte, onCommit func(generation uint64)) (uint64, error)
	Controller(ctx context.Context, project string) (controller.Record, bool, error)
	RegisterController(ctx context.Context, project string, generation uint64, session string, secretHash []byte, at time.Time, pluginContract int) (bool, error)
}

// ControllerSecretRequest is `POST /legion/v1/controller/secret`'s body: the daemon API contract
// `legion controller start` held the controller's plugin to before it asked (its own
// DaemonAPIVersion, which its probe found the plugin's manifest declares). The daemon compares it
// before it mints, since the mint revokes the incumbent controller.
type ControllerSecretRequest struct {
	PluginContract int `json:"pluginContract"`
}

// ControllerSecretResponse is `POST /legion/v1/controller/secret`'s answer: the capability the
// controller's Oh My Pi registers with, the design-gate steps the project gates
// (`gates.design`), in the order it gates them, which `legion controller start` tells the
// controller so its take comment promises a design approval only where the deployment gates a
// step, and the watched workflows, which this daemon answers as the empty list, since it sends
// each failed run of the project's `watched_workflows` to its alert route itself
// (watchedWorkflowsAlertRouteContract). `legion controller start` refuses an answer that omits
// the steps, which is a daemon from before contract 55.
// `legion controller start` reads it; the plugin never does.
type ControllerSecretResponse struct {
	Secret           string                `json:"secret"`
	DesignGateSteps  []record.DesignStep   `json:"designGateSteps"`
	WatchedWorkflows []WatchedWorkflow     `json:"watchedWorkflows"`
	RoleProfile      string                `json:"roleProfile,omitempty"`
	RepositoryRole   string                `json:"repositoryRole,omitempty"`
	RepositorySkills []RepositorySkillFile `json:"repositorySkills,omitempty"`
}

// RepositorySkillFile is one file of a skill the controller's project's default repository holds
// for an agent's harness, `.omp/skills/<skill>/...` or `.claude/skills/<skill>/...`, read at the
// commit the controller's repository role file was read at: its path in the repository, its bytes,
// base64 in JSON, and whether git holds it executable. A skill's `SKILL.md` comes with every other
// file of its directory, so a reference it names is there to read.
type RepositorySkillFile struct {
	Path       string `json:"path"`
	Content    []byte `json:"content"`
	Executable bool   `json:"executable,omitempty"`
}

// RepositorySkillDirs are the directories of a repository, each relative to its root with `/`
// between its elements, under which an agent's harness on a checkout finds the repository's
// skills: Oh My Pi's own and Claude Code's. Each RepositorySkillFile's path is under one of them.
var RepositorySkillDirs = [...]string{".omp/skills", ".claude/skills"}

// ControllerRepository is what the daemon read for the controller of its project's default
// repository, at the commit that repository's default branch stood at: the controller's repository
// role file, front matter included, "" for none, and the files of the repository's skill
// directories (RepositorySkillFile), none for none.
type ControllerRepository struct {
	Role   string
	Skills []RepositorySkillFile
}

// WatchedWorkflow is an entry of the `watchedWorkflows` the controller's registration and the
// controller secret's answer declare (watchedWorkflowsContract): the owner, the repository and the
// workflow file, each as the project's `watched_workflows` spells it, and the trigger events whose
// completed runs on that repository's default branch count, in the entry's order, never empty.
// This daemon writes none (watchedWorkflowsAlertRouteContract): the secret's list is empty and the
// registration leaves the key out.
type WatchedWorkflow struct {
	Owner    string   `json:"owner"`
	Repo     string   `json:"repo"`
	Workflow string   `json:"workflow"`
	Events   []string `json:"events"`
}

// ControllerCredentialRequest is `POST /legion/v1/controller/github-credential`'s body: the
// current controller capability, the same secret `legion controller start` holds from
// `ControllerSecretResponse`, and Default, the owner whose directory the controller's
// GH_CONFIG_DIR names once a first answer named it; empty on that first fetch.
type ControllerCredentialRequest struct {
	Secret  string `json:"secret"`
	Default string `json:"default,omitempty"`
}

// ControllerCredentialResponse is `POST /legion/v1/controller/github-credential`'s answer: the
// review App's read-only token for every owner that App is installed on, and for an owner a
// configured rename moved a repository away from (appauth.ControllerCredential), each one
// rendered as the two
// files gh reads (`ghconfig.Rendered`: Hosts for hosts.yml, Config for config.yml) and keyed by
// lowercased owner; Default, the owner whose directory the controller's GH_CONFIG_DIR names (the
// request's, or the first owner, sorted); the App name; the soonest of the tokens' expiries;
// Renames, the configured pairs the bundle routes a moved repository by, each `<owner>/<name>`
// as GitHub spells it, which a project configuring none answers without; and Installed, the
// owner accounts the review App is installed on.
// `legion controller start` writes them under `<state_dir>/gh`, the owners' two files each in a
// directory of its own and the pairs in the root's one file (ghconfig.WriteBundle), and
// refreshes them every minute; the plugin never reads this route or that directory.
type ControllerCredentialResponse struct {
	Owners    map[string]ControllerOwnerCredential `json:"owners"`
	Default   string                               `json:"default"`
	App       string                               `json:"app"`
	ExpiresAt string                               `json:"expiresAt"`
	Renames   []ControllerRename                   `json:"renames,omitempty"`
	Installed []string                             `json:"installed"`
}

// ControllerOwnerCredential is one owner's two gh files in a ControllerCredentialResponse.
type ControllerOwnerCredential struct {
	Hosts  string `json:"hosts"`
	Config string `json:"config"`
}

// ControllerRename is one configured pair of a ControllerCredentialResponse: the repository as
// it was recorded and the one GitHub holds it under now, each `<owner>/<name>`. A request for
// the first is answered from the gh directory of the second's owner (ghconfig.Bundle.Pairs).
type ControllerRename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ControllerRegisterResponse is `POST /legion/v1/claims/register`'s answer to a session that
// registered as the project's controller: the project's controller role token
// (claim.ControllerToken), the role claim.RoleController, a generation, the secret its
// controller grants authenticate with, the session it replaces, if any, and the daemon's own
// controller's repository skills. It has no tree and no issue; a claim's registration is
// claim.RegisterResponse.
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
			"legion controller start %s; this daemon requires %d: run the legion built with this daemon",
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
	s.writeUnparsedAnswer(w, r, http.StatusOK, ControllerSecretResponse{Secret: secret, DesignGateSteps: s.steps, WatchedWorkflows: []WatchedWorkflow{},
		RoleProfile: runtime.RebuiltRoleProfile, RepositoryRole: repository.Role, RepositorySkills: repository.Skills})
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
		s.log.Warn("api: refused a controller GitHub credential: INVALID_CONTROLLER_CAPABILITY")
		s.writeFailure(w, r, http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY",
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
	generation, err := s.controller.MintControllerThen(ctx, s.project, controller.UnheldCapability(), s.revokeReplacedControllers)
	if err != nil {
		s.logFailure("api: record the launched controller's capability", "claim", launch.Claim, "error", err)
		s.refuse(w, r, http.StatusInternalServerError, "register failed: the daemon could not record its controller")
		return
	}
	registered, err := s.controller.RegisterController(ctx, s.project, generation, req.SessionID, capabilityHash(secret), time.Now().UTC(), req.PluginContract)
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

func (s *server) controllerSessionGrant(w http.ResponseWriter, r *http.Request, req GrantRequest) {
	s.controllerMu.Lock()
	defer s.controllerMu.Unlock()
	stored, found, err := s.controller.Controller(r.Context(), s.project)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the controller record for a grant")
		s.writeFailure(w, r, http.StatusInternalServerError, "GRANT_MINT_FAILED", "could not mint grant")
		return
	}
	if !found || !controllerSessionRegistered(stored, req.SessionID, req.Secret) {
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
