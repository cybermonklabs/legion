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
	GrantClaim(ctx context.Context, issue, tree, session string) (supervise.Claim, bool, error)
	Step(ctx context.Context, token claim.Token) (supervise.StepRecord, error)
}

func (s *server) register(w http.ResponseWriter, r *http.Request) {
	var req claim.RegisterRequest
	if !s.readRegisterBody(w, r, &req) || !s.requireFields(w, r,
		field{"bootToken", req.BootToken}, field{"sessionId", req.SessionID},
		field{"agentId", req.AgentID},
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
		if !s.requireFields(w, r, field{"ompSessionFile", req.OmpSessionFile}) {
			return
		}
		s.registerController(w, r, req)
		return
	}
	if req.OmpSessionFile == "" && (s.agentRun == nil || !s.agentRun(launch.Claim, launch.Generation)) {
		if s.agentRun != nil {
			s.refuse(w, r, http.StatusConflict, fmt.Sprintf("register refused: this registration supplies no transcript, and the daemon does not hold agent run generation %d of %s. A legacy process must supply its native transcript.", launch.Generation, launch.Claim))
		} else {
			s.requireFields(w, r, field{"ompSessionFile", req.OmpSessionFile})
		}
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
		if found && c.State == supervise.StateQueued {
			if c.Role == claim.RoleController && !s.controllerLaunched {
				s.refuseOperatorControllerLaunch(w, r, launch, req.SessionID)
				return
			}
			if c.Role != claim.RoleController && s.refusedPlanRole(w, r, c, launch, req.PluginContract) {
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
	if s.refusedPlanRole(w, r, m.Claim(), launch, req.PluginContract) {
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
	if s.claimRegistered != nil {
		s.claimRegistered(c)
	}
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

func (s *server) refusedPlanRole(w http.ResponseWriter, r *http.Request, c supervise.Claim, launch BootToken,
	pluginContract int) bool {
	first := entryNumber(deploymentRolesContract)
	if floorRole(c.Role) || pluginContract >= first || s.pluginRelaunchable {
		return false
	}
	const remedy = "this daemon relaunches onto no plugin until runtime.kubernetes.plugins names one"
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
	m, held, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseOtherGeneration(w, r, "ready", held, req.Generation) || s.refuseIfStaleClaim(w, r, held) {
		return
	}
	ctx, decided := s.decision(r, req.ClaimToken)
	defer decided()
	var accepted supervise.Claim
	err := m.Handle(ctx, supervise.RequestReady{
		Claim: req.ClaimToken, Generation: req.Generation, Session: req.SessionID,
		Publish: s.readyPublication(req),
		Accepted: func(ctx context.Context, c supervise.Claim) {
			accepted = c
			if req.Capabilities == nil {
				return
			}
			report := s.capabilityReport(c, req)
			if s.capabilityReported != nil {
				s.capabilityReported(ctx, c, report)
			}
		},
	})
	if errors.Is(err, errRolePublication) {
		s.refuse(w, r, http.StatusServiceUnavailable, "the daemon could not queue the role publication; try the ready again")
		return
	}
	if err != nil {
		s.claimFailure(w, r, "ready", req.ClaimToken, err)
		return
	}
	if s.claimReady != nil {
		s.claimReady(accepted)
	}
	w.WriteHeader(http.StatusNoContent)
}

var errRolePublication = errors.New("the daemon could not queue the publication of the issue's role sessions")

func (s *server) readyPublication(req claim.ReadyRequest) func(context.Context, supervise.Claim) error {
	if req.Capabilities != nil || s.roleHoldersChanged == nil {
		return nil
	}
	return func(ctx context.Context, c supervise.Claim) error {
		if c.Issue == "" || c.Role == claim.RoleController {
			return nil
		}
		if err := s.roleHoldersChanged(ctx, c); err != nil {
			s.log.Warn("api: refused a ready: the daemon could not queue the publication of its issue's role sessions",
				"claim", c.Token, "issue", c.Issue, "error", err)
			return errRolePublication
		}
		return nil
	}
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
	m, held, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseOtherGeneration(w, r, "exit", held, req.Generation) || s.refuseIfStaleClaim(w, r, held) {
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
		HTTPStatus: status, Unprompted: req.Unprompted, Code: code, Carried: req.Carried,
	})
	if err != nil {
		var refused *supervise.RefusedError
		if errors.As(err, &refused) && refused.State == supervise.StateQueued {
			s.writeFailure(w, r, http.StatusConflict, claimRetired, "the claim's session has ended; the report was not recorded")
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
		c, _, found, read := s.claimWithoutSecret(w, r, launch.Claim, "a "+name, "the "+name, false)
		if !read {
			return "", nil, false
		}
		if found && c.State == supervise.StateQueued {
			if generation != launch.Generation {
				s.refuseStaleGeneration(w, r, name, launch, generation)
				return "", nil, false
			}
			if c.Generation == launch.Generation {
				s.writeFailure(w, r, http.StatusConflict, claimRetired, operation.endedRefusal())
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
	if held := m.View(); held.State == supervise.StateQueued {
		if held.Generation == launch.Generation {
			s.writeFailure(w, r, http.StatusConflict, claimRetired, operation.endedRefusal())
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

func (s *server) refuseOtherGeneration(w http.ResponseWriter, r *http.Request, name string, held supervise.Claim, generation uint64) bool {
	if generation == held.Generation {
		return false
	}
	s.refuseStaleGeneration(w, r, name, BootToken{Claim: held.Token, Generation: held.Generation}, generation)
	return true
}

func (s *server) turnOutcomeBySecret(w http.ResponseWriter, r *http.Request, caller claim.AgentCaller) (claim.Token, *supervise.Machine, bool) {
	if !s.requireFields(w, r,
		field{"claimToken", string(caller.ClaimToken)}, field{"sessionId", caller.SessionID}, field{"secret", caller.Secret},
	) {
		return "", nil, false
	}
	m, _, ok := s.authenticated(caller.ClaimToken, caller.Secret)
	if !ok {
		s.refuseReportClaim(w, r, caller.ClaimToken, caller.Secret)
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
	hasActivity := !req.Activity.At.IsZero() || req.Activity.BackgroundWork.Running ||
		req.Activity.BackgroundWork.Kinds != nil || req.Activity.Phase.NextReminderAt != nil
	hasCapacity := req.CapacityRefusalCount != 0 || req.CapacityRefusals != nil
	var received time.Time
	if hasCapacity {
		received = s.capacityRefusalNow()
		if !s.requireGeneration(w, r, req.Generation) || !s.validCapacityActivity(w, r, req) {
			return
		}
	}
	if req.BootToken != "" {
		if req.ClaimToken != "" || req.SessionID != "" || req.Secret != "" || hasActivity || !hasCapacity {
			s.refuse(w, r, http.StatusBadRequest, "the boot token is for a refusal-only report and cannot name a session capability")
			return
		}
		if s.bootTokens == nil {
			s.writeAnswer(w, r, AnswerRefusal, claim.InvalidBootToken.Status, claim.InvalidBootToken)
			return
		}
		token, machine, ok := s.claimByBootToken(w, r, claim.BootCaller{BootToken: req.BootToken}, req.Generation, bootCapacityRefusal)
		if ok && s.takeCapacityActivity(w, r, token, machine, req, received) {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	if !hasCapacity && req.Generation != 0 {
		s.refuse(w, r, http.StatusBadRequest, "generation is for a capacity refusal report")
		return
	}
	if !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "a required field is missing")
		return
	}
	if (hasActivity || !hasCapacity) && req.Activity.At.IsZero() {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "activity.at is required")
		s.refuse(w, r, http.StatusBadRequest, "activity.at is required")
		return
	}
	m, held, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		reason := s.refuseReportClaim(w, r, req.ClaimToken, req.Secret)
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", reason)
		return
	}
	if s.refuseIfStaleClaim(w, r, m.Claim()) {
		return
	}
	if hasCapacity {
		if s.refuseOtherGeneration(w, r, string(bootCapacityRefusal), held, req.Generation) {
			return
		}
		if !held.HoldsSession(req.SessionID) {
			s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
			return
		}
	}
	if hasActivity && !s.storeSessionActivity(w, r, req, held.Generation) {
		return
	}
	if hasCapacity && !s.takeCapacityActivity(w, r, req.ClaimToken, m, req, received) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) storeSessionActivity(w http.ResponseWriter, r *http.Request, req claim.ActivityRequest, generation uint64) bool {
	if s.claimActivity == nil {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "the daemon has no store to record session activity in")
		s.refuse(w, r, http.StatusInternalServerError, "the daemon has no store to record session activity in")
		return false
	}
	known, err := s.claimActivity.PutClaimActivity(r.Context(), req.ClaimToken, generation, req.Activity)
	if err != nil {
		s.logRequestFailure(r, err, "api: a session's activity report was not recorded", "claim", req.ClaimToken,
			"session", req.SessionID)
		s.refuse(w, r, http.StatusInternalServerError, "record session activity: "+err.Error())
		return false
	}
	if !known {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", claim.InvalidSecret.Message)
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return false
	}
	return true
}

func (s *server) validCapacityActivity(w http.ResponseWriter, r *http.Request, req claim.ActivityRequest) bool {
	if req.CapacityRefusalCount == 0 || req.CapacityRefusals == nil || len(req.CapacityRefusals) > claim.MaxCapacityRefusals {
		s.refuse(w, r, http.StatusBadRequest, "a capacity report requires a positive count and a list of at most eight refusals")
		return false
	}
	for _, refusal := range req.CapacityRefusals {
		if refusal.Ordinal == 0 || refusal.Ordinal > req.CapacityRefusalCount || refusal.AgeMS == nil || *refusal.AgeMS < 0 ||
			(refusal.Status != 429 && refusal.Status != 529) {
			s.refuse(w, r, http.StatusBadRequest, "each capacity refusal requires a launch ordinal, an age in milliseconds, and status 429 or 529")
			return false
		}
	}
	return true
}

func (s *server) takeCapacityActivity(w http.ResponseWriter, r *http.Request, token claim.Token, m *supervise.Machine, req claim.ActivityRequest, received time.Time) bool {
	if s.agentRun != nil && s.agentRun(token, req.Generation) {
		s.refuse(w, r, http.StatusConflict, "this launch reports capacity refusals with its turn ends")
		return false
	}
	accepted, err := m.TakeCapacityRefusals(r.Context(), req, received)
	if err != nil {
		s.claimFailure(w, r, string(bootCapacityRefusal), token, err)
		return false
	}
	for _, refusal := range accepted {
		if s.onCapacityRefusal != nil {
			s.onCapacityRefusal(string(token), refusal.Status, refusal.At, received)
		}
	}
	return true
}

const claimRetired = "CLAIM_RETIRED"

func (s *server) refuseReportClaim(w http.ResponseWriter, r *http.Request, token claim.Token, secret string) string {
	c, _, found, read := s.claimWithoutSecret(w, r, token, "a report", "the report", true)
	if !read {
		return "could not read the claim of the report"
	}
	if found && c.State == supervise.StateQueued && provesTerminalClaim(c, secret) {
		reason := bootTurnOutcome.endedRefusal()
		s.writeFailure(w, r, http.StatusConflict, claimRetired, reason)
		return reason
	}
	s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
	return claim.InvalidSecret.Message
}

func (s *server) removedReleaseRecordsRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED",
		"This route is removed: the daemon releases no issue pod that a claim holds, so it keeps no release records, and nothing replaces this read.")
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

func (s *server) refuseIfStaleClaim(w http.ResponseWriter, r *http.Request, c supervise.Claim) bool {
	got, stale := s.staleClaim(c)
	if !stale {
		return false
	}
	s.logStaleRefusal(r, "claim", string(c.Token), got)
	refusal := claim.StalePluginContract(got, DaemonAPIVersion())
	s.writeAnswer(w, r, AnswerRefusal, refusal.Status, refusal)
	return true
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
