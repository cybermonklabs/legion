package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const maxRequestBytes = 1 << 20

// Supervisor is the claims the daemon supervises, as the routes reach them. Every change to a
// claim is a request posted to its machine, which decides it; the routes decide nothing about a
// claim themselves.
type Supervisor interface {
	Machine(token claim.Token) (*supervise.Machine, bool)
	MachineOf(ctx context.Context, token claim.Token) (*supervise.Machine, func(), bool, error)
	Create(ctx context.Context, c supervise.Claim, rolePrompt string) (*supervise.Machine, func(), bool, error)
	ShownClaims(ctx context.Context) ([]supervise.Claim, error)
	ShownClaimsPage(ctx context.Context, after claim.Token, limit int) ([]supervise.Claim, bool, error)
	ClaimOfProject(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	IssueClaims(ctx context.Context, issue string) ([]supervise.Claim, error)
	TreeLiveClaims(ctx context.Context, tree string) ([]supervise.Claim, error)
	GrantClaim(ctx context.Context, issue, tree, session string) (supervise.Claim, bool, error)
	ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	Step(ctx context.Context, token claim.Token) (supervise.StepRecord, error)
}

func (s *server) register(w http.ResponseWriter, r *http.Request) {
	var req claim.RegisterRequest
	if !s.readRegisterBody(w, r, &req) || !s.requireFields(w, r,
		field{"bootToken", req.BootToken}, field{"sessionId", req.SessionID},
		field{"ompSessionFile", req.OmpSessionFile}, field{"agentId", req.AgentID},
	) {
		return
	}
	launch, known, err := s.bootTokens.Resolve(r.Context(), req.BootToken)
	if err != nil {
		s.logRequestFailure(r, err, "api: resolve a registration's boot token")
		s.refuse(w, r, http.StatusInternalServerError, "register failed: the daemon could not resolve the boot token")
		return
	}
	if !known {
		if s.controllerLaunched {
			s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
			return
		}
		s.registerController(w, r, req)
		return
	}
	m, supervised := s.supervisor.Machine(launch.Claim)
	if !supervised {
		c, found, err := s.supervisor.ClaimOfProject(r.Context(), launch.Claim)
		if err != nil {
			s.logRequestFailure(r, err, "api: read a registration's claim")
			s.refuse(w, r, http.StatusInternalServerError, "register failed: the daemon could not read the claim")
			return
		}
		if found && c.State == supervise.StateRetired {
			if c.Role == claim.RoleController && !s.controllerLaunched {
				s.refuseOperatorControllerLaunch(w, r, launch, req.SessionID)
				return
			}
			if c.Role != claim.RoleController && s.refusedDeploymentRole(w, r, c, launch, req.PluginContract) {
				return
			}
			if refusal, retired := supervise.RetiredRegistrationRefusal(&c, launch.Generation, req.SessionID); retired {
				s.claimFailure(w, r, "register", launch.Claim, refusal)
				return
			}
		}
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		return
	}
	if m.Claim().Role == claim.RoleController {
		if !s.controllerLaunched {
			s.refuseOperatorControllerLaunch(w, r, launch, req.SessionID)
			return
		}
		s.registerLaunchedController(w, r, req, launch, m)
		return
	}
	if s.refusedDeploymentRole(w, r, m.Claim(), launch, req.PluginContract) {
		return
	}
	secret := rand.Text()
	ctx, decided := s.decision(r, launch.Claim)
	ended, err := s.registration(ctx, w, r, decided, m, supervise.RequestRegister{
		Claim:          launch.Claim,
		Generation:     launch.Generation,
		Session:        req.SessionID,
		SessionFile:    req.OmpSessionFile,
		CapabilityHash: capabilityHash(secret),
		PluginContract: req.PluginContract,
	})
	if !ended {
		return
	}
	defer decided()
	if err != nil {
		s.claimFailure(w, r, "register", launch.Claim, err)
		return
	}
	c := m.Claim()
	s.log.Info("api: claim registered", "claim", c.Token, "generation", launch.Generation,
		"session", req.SessionID, "agent", req.AgentID, "pluginContract", req.PluginContract)
	s.writeAnswer(w, r, AnswerRegister, http.StatusOK, claim.RegisterResponse{
		ClaimToken:   c.Token,
		Tree:         c.Tree,
		Issue:        c.Issue,
		Role:         c.Role,
		Generation:   launch.Generation,
		Secret:       secret,
		PromptAgents: s.promptAgentsList(),
		Replaces:     replacedSession(c, req.SessionID),
	})
}

func (s *server) registration(ctx context.Context, w http.ResponseWriter, r *http.Request, decided func(), m *supervise.Machine,
	ev supervise.RequestRegister) (ended bool, err error) {
	answered, written, done := m.HandleAnswering(pg.Worker(ctx, pg.ClassAPI), ev)
	var answer error
	select {
	case err := <-done:
		return true, err
	case answer = <-answered:
	}
	held := &heldAnswer{header: w.Header()}
	s.claimFailure(held, r, "register", ev.Claim, answer)
	w.Header().Set("Content-Length", strconv.Itoa(held.body.Len()))
	w.WriteHeader(held.status)
	_, _ = w.Write(held.body.Bytes())
	_ = http.NewResponseController(w).Flush()
	written()
	go func() {
		end := <-done
		decided()
		s.logRegistrationEnded(ev.Claim, answer, end)
	}()
	return false, nil
}

type heldAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (h *heldAnswer) Header() http.Header { return h.header }

func (h *heldAnswer) WriteHeader(status int) {
	if h.status == 0 {
		h.status = status
	}
}

func (h *heldAnswer) Write(b []byte) (int, error) {
	h.WriteHeader(http.StatusOK)
	return h.body.Write(b)
}

func (s *server) logRegistrationEnded(token claim.Token, answered, end error) {
	if end == nil || errors.Is(end, answered) {
		s.log.Info("api: a registration answered before its decision ended; the decision has ended", "claim", token, "answered", answered)
		return
	}
	s.logFailure("api: a registration answered before its decision ended ended in an error", "claim", token, "answered", answered, "error", end)
}

func (s *server) refuseOperatorControllerLaunch(w http.ResponseWriter, r *http.Request, launch BootToken, session string) {
	s.log.Warn("api: refused a launched controller's registration: this daemon leaves the controller to its operator",
		"claim", launch.Claim, "generation", launch.Generation, "session", session)
	s.refuse(w, r, http.StatusConflict, fmt.Sprintf(
		"%s is a launch of the daemon's own controller, and this daemon leaves the controller to its operator (controller: operator)", launch.Claim))
}

func (s *server) refusedDeploymentRole(w http.ResponseWriter, r *http.Request, c supervise.Claim, launch BootToken,
	pluginContract int) bool {
	first := entryNumber(deploymentRolesContract)
	if floorRole(c.Role) || pluginContract >= first {
		return false
	}
	installs, err := supervise.InstallsPlugin(r.Context(), c, s.noPluginInstall)
	if err != nil && r.Context().Err() == nil {
		s.log.Warn("api: the read of whether this claim's launch installs a plugin failed, so its registration is not refused as one whose launch installs no plugin",
			"claim", c.Token, "role", c.Role, "pluginContract", pluginContract, "error", err)
	}
	noInstall := err == nil && !installs
	var remedy string
	switch {
	case noInstall:
		remedy = "this claim's launch installs no plugin, so a newer pod image brings one"
	case !s.pluginRelaunchable:
		remedy = "this daemon relaunches onto no plugin until runtime.kubernetes.plugins names one"
	default:
		return false
	}
	s.log.Warn("api: refused the registration of a role outside Legion's six from a plugin below "+
		"the contract that reads such a role", "claim", c.Token, "role", c.Role,
		"generation", launch.Generation, "pluginContract", pluginContract, "contract", first,
		"remedy", remedy)
	s.refuse(w, r, http.StatusConflict, fmt.Sprintf("the role %s is outside Legion's six, "+
		"and the plugin speaks daemon API contract %d, which reads a claim's role as one of Legion's "+
		"six; a plugin of contract %d or later registers it, and %s", c.Role, pluginContract, first, remedy))
	return true
}

func replacedSession(c supervise.Claim, session string) string {
	if a := c.Abandoned; a.Session != session && a.Released.IsZero() && !a.OfAnotherAgent(c.SessionAgent) {
		return a.Session
	}
	return ""
}

func (s *server) promptAgentsList() []string {
	if len(s.promptAgents) == 0 {
		return []string{}
	}
	return s.promptAgents
}

func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	var req claim.ReadyRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) || !s.requireGeneration(w, r, req.Generation) {
		return
	}
	m, _, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseIfStaleClaim(w, r, m.Claim()) {
		return
	}
	ctx, decided := s.decision(r, req.ClaimToken)
	defer decided()
	if req.Capabilities == nil && s.roleHoldersChanged != nil {
		if c := m.Claim(); c.Issue != "" && c.Role != claim.RoleController {
			if err := s.roleHoldersChanged(ctx, c); err != nil {
				s.log.Warn("api: refused a ready: the daemon could not queue the publication of its issue's role sessions",
					"claim", c.Token, "issue", c.Issue, "error", err)
				s.refuse(w, r, http.StatusServiceUnavailable, "the daemon could not queue the role publication; try the ready again")
				return
			}
		}
	}
	err := m.Handle(ctx, supervise.RequestReady{
		Claim: req.ClaimToken, Generation: req.Generation, Session: req.SessionID,
	})
	if err != nil {
		s.claimFailure(w, r, "ready", req.ClaimToken, err)
		return
	}
	c := m.Claim()
	if req.Capabilities != nil {
		report := s.capabilityReport(c, req)
		if s.capabilityReported != nil {
			s.capabilityReported(ctx, c, report)
		}
	}
	if s.claimReady != nil {
		s.claimReady(c)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) capabilityReport(c supervise.Claim, req claim.ReadyRequest) capabilities.Report {
	kept, dropped := capabilities.Normalize(req.Capabilities.Rows)
	if len(dropped) > 0 {
		s.log.Warn("api: a ready's capability report named rows the table has no live row for",
			"claim", req.ClaimToken, "session", req.SessionID, "names", dropped)
	}
	locator := runtime.Locator{Claim: req.ClaimToken}
	if c.Locator != nil {
		locator = *c.Locator
	}
	return capabilities.Report{
		Claim:      req.ClaimToken,
		Generation: req.Generation,
		Locator:    locator,
		MeasuredAt: req.Capabilities.MeasuredAt,
		ReportedAt: time.Now().UTC(),
		ElapsedMs:  req.Capabilities.ElapsedMs,
		Rows:       kept,
	}
}

func (s *server) exit(w http.ResponseWriter, r *http.Request) {
	var req claim.ExitRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
		field{"reason", req.Reason},
	) || !s.requireGeneration(w, r, req.Generation) {
		return
	}
	m, _, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseIfStaleClaim(w, r, m.Claim()) {
		return
	}
	ctx, decided := s.decision(r, req.ClaimToken)
	defer decided()
	err := m.Handle(ctx, supervise.RequestExit{
		Claim: req.ClaimToken, Generation: req.Generation, Session: req.SessionID, Reason: req.Reason,
	})
	if err != nil {
		s.claimFailure(w, r, "exit", req.ClaimToken, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) turnOutcome(w http.ResponseWriter, r *http.Request) {
	var req claim.TurnOutcomeRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireGeneration(w, r, req.Generation) {
		return
	}
	if req.Sequence == 0 {
		s.refuse(w, r, http.StatusBadRequest, "sequence is required, counted from 1 within the generation")
		return
	}
	if req.Outcome != claim.TurnClean && req.Outcome != claim.TurnRefused {
		s.refuse(w, r, http.StatusBadRequest, fmt.Sprintf("outcome %q is neither %q nor %q", req.Outcome, claim.TurnClean, claim.TurnRefused))
		return
	}
	token, m, ok := s.turnOutcomeCaller(w, r, req)
	if !ok {
		return
	}
	status, valid := fault.ProviderReportStatus(req.HTTPStatus)
	if !valid {
		s.log.Warn("api: a turn outcome named an HTTP status outside 100 to 599; it is taken as no status",
			"claim", token, "generation", req.Generation, "sequence", req.Sequence, "httpStatus", req.HTTPStatus)
	}
	code := req.Code
	if code != "" && code != claim.TurnCodeCyberPolicy {
		s.log.Warn("api: a turn outcome named a code the daemon does not read; it is taken as no code",
			"claim", token, "generation", req.Generation, "sequence", req.Sequence, "code", code)
		code = ""
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	answer, err := m.HandleTurnOutcome(ctx, supervise.RequestTurnOutcome{
		Claim: token, Generation: req.Generation, Sequence: req.Sequence,
		Refused: req.Outcome == claim.TurnRefused, Message: req.Message,
		HTTPStatus: status, Unprompted: req.Unprompted, Code: code,
	})
	if err != nil {
		var refused *supervise.RefusedError
		if errors.As(err, &refused) && refused.State == supervise.StateRetired {
			s.refuseRetiredReport(w, r)
		} else {
			s.claimFailure(w, r, "turn outcome", token, err)
		}
		return
	}
	s.writeAnswer(w, r, AnswerTurnOutcome, http.StatusOK, claim.TurnOutcomeResponse{RefusedRun: answer.RefusedRun, Failed: answer.Failed})
}

func (s *server) turnOutcomeCaller(w http.ResponseWriter, r *http.Request, req claim.TurnOutcomeRequest) (claim.Token, *supervise.Machine, bool) {
	if caller, named := req.Caller(); named {
		switch caller := caller.(type) {
		case claim.BootCaller:
			return s.claimByBootToken(w, r, caller, req.Generation, bootTurnOutcome)
		case claim.AgentCaller:
			return s.turnOutcomeBySecret(w, r, caller)
		}
	}
	s.refuse(w, r, http.StatusBadRequest, "a turn outcome names its caller with claimToken, sessionId and secret, or with bootToken; give one")
	return "", nil, false
}

func (s *server) claimByBootToken(w http.ResponseWriter, r *http.Request, caller claim.BootCaller, generation uint64, operation bootOperation) (claim.Token, *supervise.Machine, bool) {
	name := string(operation)
	launch, known, err := s.bootTokens.Resolve(r.Context(), caller.BootToken)
	if err != nil {
		s.log.Error("api: resolve a "+name+"'s boot token", "error", err)
		s.refuse(w, r, http.StatusInternalServerError, name+" failed: the daemon could not resolve the boot token")
		return "", nil, false
	}
	m, supervised := s.supervisor.Machine(launch.Claim)
	if !known || launch.Stale {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		return "", nil, false
	}
	if !supervised {
		c, _, found, read := s.claimWithoutSecret(w, r, launch.Claim, "a "+name, "the "+name)
		if !read {
			return "", nil, false
		}
		if found && c.State == supervise.StateRetired {
			if generation != launch.Generation {
				s.refuseStaleGeneration(w, r, name, launch, generation)
				return "", nil, false
			}
			if c.Generation == launch.Generation {
				s.writeFailure(w, r, http.StatusConflict, claim.RetiredClaimCode, operation.retiredRefusal())
				return "", nil, false
			}
		}
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		return "", nil, false
	}
	if generation != launch.Generation {
		s.refuseStaleGeneration(w, r, name, launch, generation)
		return "", nil, false
	}
	if held := m.View(); held.State == supervise.StateRetired {
		if held.Generation == launch.Generation {
			s.writeFailure(w, r, http.StatusConflict, claim.RetiredClaimCode, operation.retiredRefusal())
		} else {
			s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
		}
		return "", nil, false
	}
	return launch.Claim, m, true
}

func (s *server) refuseStaleGeneration(w http.ResponseWriter, r *http.Request, name string, launch BootToken, generation uint64) {
	s.log.Warn("api: refused a "+name+" reported for another generation", "claim", launch.Claim,
		"launch", launch.Generation, "reported", generation)
	s.writeAnswer(w, r, AnswerRefusal, claim.StaleGeneration.Status, claim.StaleGeneration)
}

func (s *server) turnOutcomeBySecret(w http.ResponseWriter, r *http.Request, caller claim.AgentCaller) (claim.Token, *supervise.Machine, bool) {
	if !s.requireFields(w, r,
		field{"claimToken", string(caller.ClaimToken)}, field{"sessionId", caller.SessionID}, field{"secret", caller.Secret},
	) {
		return "", nil, false
	}
	m, _, ok := s.authenticated(caller.ClaimToken, caller.Secret)
	if !ok {
		s.refuseReportClaim(w, r, caller.ClaimToken)
		return "", nil, false
	}
	if s.refuseIfStaleClaim(w, r, m.Claim()) {
		return "", nil, false
	}
	return caller.ClaimToken, m, true
}

func (s *server) activity(w http.ResponseWriter, r *http.Request) {
	var req claim.ActivityRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) {
		return
	}
	if !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "a required field is missing")
		return
	}
	if req.Activity.At.IsZero() {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "activity.at is required")
		s.refuse(w, r, http.StatusBadRequest, "activity.at is required")
		return
	}
	m, held, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		reason := s.refuseReportClaim(w, r, req.ClaimToken)
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", reason)
		return
	}
	if s.refuseIfStaleClaim(w, r, m.Claim()) {
		return
	}
	if s.claimActivity == nil {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "the daemon has no store to record session activity in")
		s.refuse(w, r, http.StatusInternalServerError, "the daemon has no store to record session activity in")
		return
	}
	known, err := s.claimActivity.PutClaimActivity(r.Context(), req.ClaimToken, held.Generation, req.Activity)
	if err != nil {
		s.logRequestFailure(r, err, "api: a session's activity report was not recorded", "claim", req.ClaimToken,
			"session", req.SessionID)
		s.refuse(w, r, http.StatusInternalServerError, "record session activity: "+err.Error())
		return
	}
	if !known {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", claim.InvalidSecret.Message)
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ReleaseRecord is one release of an issue pod as a reader of the records sees it: the run it
// released, the roles whose claims it suspended, when it completed, and how many bytes of
// unpushed work it saved as a bundle (zero when the workspace held none).
type ReleaseRecord struct {
	ID          int64    `json:"id"`
	Issue       string   `json:"issue"`
	Generation  uint64   `json:"generation"`
	Roles       []string `json:"roles"`
	At          string   `json:"at"`
	BundleBytes int      `json:"bundleBytes"`
}

// ResumeRecord is one wake of a released pod and what it cost: the release it ended (0 when no
// release row is recorded for it), the role the wake was for and what woke it, when the daemon
// took the wake, when the replacement pod was Ready and when the woken role took its first
// turn — each absent until it is observed — and whether the wake went ten minutes with no turn.
// Pause is the project pause that held the wake (store.PodResume.Pause), absent for a wake no
// pause held: a held wake pairs with no release, and its wait to the first turn measures the
// pause, so a reader of the release measurements counts it apart (decision 15 of
// dispatch://INFRA-3759).
type ResumeRecord struct {
	ID          int64  `json:"id"`
	Release     int64  `json:"release"`
	Issue       string `json:"issue"`
	Role        string `json:"role"`
	Kind        string `json:"kind"`
	At          string `json:"at"`
	PodReadyAt  string `json:"podReadyAt,omitempty"`
	FirstTurnAt string `json:"firstTurnAt,omitempty"`
	Stuck       bool   `json:"stuck"`
	Pause       int64  `json:"pause,omitempty"`
}

// HoldRecord is one streak of the idle rule keeping a pod past the idle period, with the rule's
// own name for what held it (workflow.IdleHold's String) and the detail that word leaves out
// (the kinds a background-work hold's session reported), absent where there is none. A streak
// that the rule read again is one record, not one per pass: `firstAt` is its first pass, `at`
// its newest, and `passes` how many it has made.
type HoldRecord struct {
	ID      int64  `json:"id"`
	Issue   string `json:"issue"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail,omitempty"`
	FirstAt string `json:"firstAt"`
	At      string `json:"at"`
	Passes  int64  `json:"passes"`
}

// ReleaseRecordsRequest is the body of POST /legion/v1/claims/release-records: the claim the
// reading pod holds, that claim's secret, and the start of the window it reads as an RFC 3339
// instant.
type ReleaseRecordsRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	Secret     string      `json:"secret"`
	Since      string      `json:"since"`
}

// ReleaseRecordsResponse is the body POST /legion/v1/claims/release-records answers: every
// release, resume and hold of the project recorded at or after the `since` the caller named,
// oldest first. Each list is never null, so a window with nothing in it reads as three empty
// lists rather than three absent ones.
type ReleaseRecordsResponse struct {
	Releases []ReleaseRecord `json:"releases"`
	Resumes  []ResumeRecord  `json:"resumes"`
	Holds    []HoldRecord    `json:"holds"`
}

func (s *server) releaseRecords(w http.ResponseWriter, r *http.Request) {
	var req ReleaseRecordsRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"secret", req.Secret}, field{"since", req.Since},
	) {
		return
	}
	token := req.ClaimToken
	from, err := time.Parse(time.RFC3339, req.Since)
	if err != nil {
		s.refuse(w, r, http.StatusBadRequest, "since must be an RFC 3339 time: "+err.Error())
		return
	}
	m, _, ok := s.authenticated(token, req.Secret)
	if !ok {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseIfStaleClaim(w, r, m.Claim()) {
		return
	}
	if s.releaseRecordStore == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon keeps no release records")
		return
	}
	records, err := s.releaseRecordStore.PodReleaseRecords(r.Context(), s.project, from.UTC())
	if err != nil {
		s.logRequestFailure(r, err, "api: the release records could not be read", "claim", token)
		s.refuse(w, r, http.StatusInternalServerError, "read the release records: "+err.Error())
		return
	}
	s.writeAnswer(w, r, AnswerReleaseRecords, http.StatusOK, releaseRecordsBody(records))
}

func releaseRecordsBody(records store.PodReleaseRecords) ReleaseRecordsResponse {
	body := ReleaseRecordsResponse{
		Releases: make([]ReleaseRecord, 0, len(records.Releases)),
		Resumes:  make([]ResumeRecord, 0, len(records.Resumes)),
		Holds:    make([]HoldRecord, 0, len(records.Holds)),
	}
	for _, release := range records.Releases {
		roles := release.Roles
		if roles == nil {
			roles = []string{}
		}
		body.Releases = append(body.Releases, ReleaseRecord{ID: release.ID, Issue: release.Issue,
			Generation: release.Generation, Roles: roles, At: recordedAt(release.At), BundleBytes: release.BundleBytes})
	}
	for _, resume := range records.Resumes {
		body.Resumes = append(body.Resumes, ResumeRecord{ID: resume.ID, Release: resume.Release, Issue: resume.Issue,
			Role: resume.Role, Kind: resume.Kind, At: recordedAt(resume.At), PodReadyAt: recordedAt(resume.PodReadyAt),
			FirstTurnAt: recordedAt(resume.FirstTurnAt), Stuck: resume.Stuck, Pause: resume.Pause})
	}
	for _, hold := range records.Holds {
		body.Holds = append(body.Holds, HoldRecord{ID: hold.ID, Issue: hold.Issue, Reason: hold.Reason,
			Detail: hold.Detail, FirstAt: recordedAt(hold.FirstAt), At: recordedAt(hold.At), Passes: hold.Passes})
	}
	return body
}

func recordedAt(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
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

func (s *server) claimFailure(w http.ResponseWriter, r *http.Request, request string, token claim.Token, err error) {
	var refusal claim.Refusal
	if errors.As(err, &refusal) {
		s.log.Info("api: refused a claim request", "request", request, "claim", token, "reason", err)
		s.writeAnswer(w, r, AnswerRefusal, refusal.Status, refusal)
		return
	}
	var refused *supervise.RefusedError
	if errors.As(err, &refused) {
		s.refuse(w, r, http.StatusConflict, refused.Error())
		return
	}
	s.logFailure("api: a claim request failed", "request", request, "claim", token, "error", err)
	s.refuse(w, r, http.StatusInternalServerError, request+" failed: the daemon could not record it")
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

func (s *server) staleClaim(ctx context.Context, c supervise.Claim) (int, bool) {
	if c.State == supervise.StateWorking {
		return c.PluginContract, false
	}
	stale, err := supervise.StaleRefusesCalls(ctx, c, DaemonAPIVersion(), s.pluginRelaunchable, s.noPluginInstall)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("api: the read of whether this claim's launch installs a plugin failed, so the call is not refused as one from a stale plugin",
				"claim", c.Token, "pluginContract", c.PluginContract, "daemonApiVersion", DaemonAPIVersion(), "error", err)
		}
		return c.PluginContract, false
	}
	return c.PluginContract, stale
}

func (s *server) logStaleRefusal(r *http.Request, identityKey, identityValue string, got int) {
	s.log.Warn("api: refused a call from a process on another plugin contract",
		"route", r.URL.Path, identityKey, identityValue, "pluginContract", got, "daemonApiVersion", DaemonAPIVersion())
}

func (s *server) refuseIfStaleClaim(w http.ResponseWriter, r *http.Request, c supervise.Claim) bool {
	got, stale := s.staleClaim(r.Context(), c)
	if !stale {
		return false
	}
	s.logStaleRefusal(r, "claim", string(c.Token), got)
	refusal := claim.StalePluginContract(got, DaemonAPIVersion())
	s.writeAnswer(w, r, AnswerRefusal, refusal.Status, refusal)
	return true
}

func (s *server) refuseIfStaleClaimFailure(w http.ResponseWriter, r *http.Request, c supervise.Claim) bool {
	got, stale := s.staleClaim(r.Context(), c)
	if !stale {
		return false
	}
	s.logStaleRefusal(r, "claim", string(c.Token), got)
	s.writeFailure(w, r, http.StatusConflict, "STALE_PLUGIN_CONTRACT", claim.StalePluginContract(got, DaemonAPIVersion()).Message)
	return true
}

func (s *server) claimSecretCheck(w http.ResponseWriter, r *http.Request, body []byte) bool {
	var id struct {
		ClaimToken claim.Token `json:"claimToken"`
		Secret     string      `json:"secret"`
	}
	if json.Unmarshal(body, &id) != nil || id.ClaimToken == "" || id.Secret == "" {
		return false
	}
	m, _, ok := s.authenticated(id.ClaimToken, id.Secret)
	if !ok {
		return false
	}
	return s.refuseIfStaleClaim(w, r, m.Claim())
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

func (s *server) requireGeneration(w http.ResponseWriter, r *http.Request, generation uint64) bool {
	if generation == 0 {
		s.refuse(w, r, http.StatusBadRequest, "generation is required")
		return false
	}
	return true
}
