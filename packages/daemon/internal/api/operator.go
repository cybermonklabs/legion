package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const invalidOperatorToken = "Invalid operator token"

// SpawnRequest is the operator's spawn: the claim on Role of Issue, in the tree Tree roots.
// Prompt is an optional test override; without it the daemon composes the role prompt itself.
// Task, when set, is its first delivery, queued before the agent is ready and sent once it is.
// PlanTask, when set, names the task of the issue's plan whose step of Role the claim works, which
// a request needs where two or more open runs are Role's (workerToken). One on an issue with no
// registered plan, one that is no task of the plan, and one whose task has no step of Role are
// refused 409, whatever the plan's count of tasks (planTaskOfRole).
type SpawnRequest struct {
	Tree     string     `json:"tree"`
	Issue    string     `json:"issue"`
	Role     claim.Role `json:"role"`
	Prompt   string     `json:"prompt,omitempty"`
	Task     string     `json:"task,omitempty"`
	PlanTask string     `json:"planTask,omitempty"`
}

// DeliverRequest gives a claim a task.
type DeliverRequest struct {
	Task string `json:"task"`
}

// RetryRequest is the operator's retry, whose body is optional: a retry that sends none, as every
// caller before this contract did, resumes the claim's recorded session, or a new one once
// supervise's Machine.forgetSession has dropped it. FreshSession is `legion claims retry
// --fresh-session`, which starts the agent in a new session instead. It is the one effect the
// controller's fresh_session runs as well (freshSession), and it reaches every agent of the
// project that is not in a turn and whose launch is not in flight, where the plain retry reaches
// only an agent that failed or that a stop retired (supervise's onAskedRetry row).
type RetryRequest struct {
	FreshSession bool `json:"freshSession,omitempty"`
}

// ForgetSessionRequest names the claim's recorded session that the operator is abandoning.
type ForgetSessionRequest struct {
	Session string `json:"session"`
}

func (s *server) operator(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.operatorAuthorized(r) {
			s.refuse(w, r, http.StatusForbidden, invalidOperatorToken)
			return
		}
		next(w, r)
	}
}

func secureBearerEqual(expected [sha256.Size]byte, given string) bool {
	presented := sha256.Sum256([]byte(given))
	return subtle.ConstantTimeCompare(presented[:], expected[:]) == 1
}

func (s *server) spawn(w http.ResponseWriter, r *http.Request) {
	var req SpawnRequest
	if !s.readBody(w, r, &req, nil) || !s.requireFields(w, r,
		field{"tree", req.Tree}, field{"issue", req.Issue}, field{"role", string(req.Role)},
	) {
		return
	}
	for _, key := range []field{{"tree", req.Tree}, {"issue", req.Issue}} {
		if !claim.IsIssueKey(key.value) {
			s.refuse(w, r, http.StatusBadRequest, fmt.Sprintf("%s %q is not an issue key", key.name, key.value))
			return
		}
	}
	if !claim.IsRole(req.Role) {
		s.refuse(w, r, http.StatusBadRequest, fmt.Sprintf("role %q is not one of %s", req.Role, roleList()))
		return
	}
	if !claim.IsBuiltin(req.Role) && !s.spawnableDeploymentRole(string(req.Role)) {
		s.refuse(w, r, http.StatusBadRequest, fmt.Sprintf("role %q is not a spawnable role; deployment-defined roles: %s",
			req.Role, s.deploymentRoleNames()))
		return
	}
	token, err := s.workerToken(r.Context(), req.Issue, req.Role, req.PlanTask)
	var several *tasksOfRole
	var notOfRole *planTaskNotOfRole
	if errors.As(err, &notOfRole) {
		s.refuse(w, r, http.StatusConflict, "spawn refused: "+notOfRole.Error()+". This request launched no agent and sent no task.")
		return
	}
	if req.PlanTask == "" {
		tokens, readErr := s.ambiguousRoleClaims(r.Context(), req.Issue, req.Role)
		if readErr != nil {
			s.operationFailure(w, r, supervise.SuspendedByOperator, "spawn", token, readErr)
			return
		}
		if len(tokens) > 0 {
			s.refuse(w, r, http.StatusConflict, fmt.Sprintf(
				"spawn refused: role %s of %s has claims %s; name the task with planTask, or act on one claim with `legion claims retry --claim <token>`. This request launched no agent and sent no task.",
				req.Role, req.Issue, strings.Join(tokens, ", ")))
			return
		}
	}
	if errors.As(err, &several) {
		s.refuse(w, r, http.StatusConflict, "spawn refused: "+several.Error()+". This request launched no agent and sent no task.")
		return
	}
	if err != nil {
		s.operationFailure(w, r, supervise.SuspendedByOperator, "spawn", token, err)
		return
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	if s.stopped(w, r, "spawn") || s.releaseRefused(w, r, "spawn") {
		return
	}
	c := supervise.Claim{
		Token: token, Project: s.project, Tree: req.Tree, Issue: req.Issue, Role: req.Role, State: supervise.StateQueued,
	}
	if s.refusedWhilePaused(w, r, "spawn", c) {
		return
	}
	if claim.IsTreeArchitect(req.Role, req.Issue, req.Tree) {
		if _, err := s.trees.OpenOperatorTreeLifecycle(ctx, s.project, req.Tree, s.drawExperiments(req.Tree)); errors.Is(err, treelifecycle.ErrCleanupReserved) {
			s.refuse(w, r, http.StatusConflict, fmt.Sprintf("operator tree %s is waiting for durable cleanup: %v", req.Tree, err))
			return
		} else if err != nil {
			s.operationFailure(w, r, supervise.SuspendedByOperator, "spawn", token, err)
			return
		}
	}
	m, release, created, err := s.supervisor.Create(ctx, c, req.Prompt)
	if err != nil {
		s.operationFailure(w, r, supervise.SuspendedByOperator, "spawn", token, err)
		return
	}
	defer release()
	judged := supervise.Standing(ctx, s.worksStep(req.Issue, req.Role, req.PlanTask, token))
	if err := m.Handle(judged, supervise.RequestSpawn{Claim: token, Exempt: true}); err != nil && !waitsForPodRound(m, err) {
		if errors.Is(err, supervise.ErrStepLeft) {
			message := fmt.Sprintf("spawn refused: the step %s was read on is another claim's now (%v). This request launched no agent and sent no task, so ask again.", token, err)
			if created {
				var refused *supervise.RefusedError
				switch err := m.Handle(ctx, supervise.RequestSpawnRetire{Claim: token}); {
				case err == nil:
					message += " It retired the claim it stored."
				case !errors.As(err, &refused):
					s.logFailure("api: retire a claim the spawn stored for a step that moved", "claim", token, "error", err)
				}
			}
			s.refuse(w, r, http.StatusConflict, message)
			return
		}
		s.operationFailure(w, r, supervise.SuspendedByOperator, "spawn", token, err)
		return
	}
	if req.Task != "" {
		if err := m.Handle(judged, supervise.RequestDeliver{Claim: token, Task: req.Task}); err != nil {
			s.operationFailure(w, r, supervise.SuspendedByOperator, "deliver", token, err)
			return
		}
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.operatorDone(r, token)
	s.writeUnparsedAnswer(w, r, status, s.operatorAnswer(ctx, m.Claim()))
}

func waitsForPodRound(m *supervise.Machine, err error) bool {
	pod, _ := m.AwaitsPod()
	return pod != nil && errors.Is(err, runtime.ErrAwaitingPodRound)
}

func (s *server) spawnableDeploymentRole(role string) bool {
	return plan.RunsAs(role) == phase.Step && !claim.IsBuiltin(claim.Role(role)) && s.deployment.Defines(role)
}

func (s *server) deploymentRoleNames() string {
	var names []string
	for role := range s.deployment.Roles {
		if s.spawnableDeploymentRole(role) {
			names = append(names, role)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func (s *server) drawExperiments(tree string) func(ctx context.Context, tx pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		return experiment.DrawAndRecord(ctx, tx, s.records, tree, s.experiments, config.ExperimentTree, s.source, s.now(), time.Time{})
	}
}

func (s *server) operatorMachine(w http.ResponseWriter, r *http.Request, token claim.Token) (*supervise.Machine, func(), bool) {
	m, release, found, err := s.supervisor.MachineOf(r.Context(), token)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the operator's claim")
		s.refuse(w, r, http.StatusInternalServerError, "the daemon could not read claim "+string(token))
		return nil, nil, false
	}
	if !found {
		s.refuse(w, r, http.StatusNotFound, "no claim "+string(token))
		return nil, nil, false
	}
	return m, release, true
}

func (s *server) claimRequest(request string, event func(http.ResponseWriter, *http.Request, supervise.Claim) (supervise.Event, bool),
	post func(http.ResponseWriter, *http.Request, *supervise.Machine, claim.Token, string, supervise.Event) (int, bool)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := claim.Token(r.PathValue("token"))
		m, release, ok := s.operatorMachine(w, r, token)
		if !ok {
			return
		}
		defer release()
		ev, ok := event(w, r, m.View().Claim)
		if !ok {
			return
		}
		status, ok := post(w, r, m, token, request, ev)
		if !ok {
			return
		}
		s.operatorDone(r, token)
		s.writeUnparsedAnswer(w, r, status, s.operatorAnswer(r.Context(), m.View().Claim))
	}
}

func (s *server) answeredStatus(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	request string, ev supervise.Event) (int, bool) {
	held, ok := s.claimEvent(w, r, m, token, supervise.SuspendedByOperator, request, ev)
	switch {
	case !ok:
		return 0, false
	case held:
		return http.StatusAccepted, true
	}
	return http.StatusOK, true
}

func (s *server) startedStatus(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	request string, ev supervise.Event) (int, bool) {
	underWay, stopping, err := s.startUnderWay(r, m, token, request, ev)
	switch {
	case stopping != "":
		s.refuse(w, r, http.StatusServiceUnavailable, stopping)
		return 0, false
	case underWay, errors.Is(err, supervise.ErrSuspendHeld):
		return http.StatusAccepted, true
	case err != nil:
		s.operationFailure(w, r, supervise.SuspendedByOperator, request, token, err)
		return 0, false
	}
	return http.StatusOK, true
}

func (s *server) claimEvent(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.SuspendSource, request string, ev supervise.Event) (held, ok bool) {
	posted, err := s.postClaimEvent(w, r, m, token, request, ev)
	switch {
	case !posted:
		return false, false
	case errors.Is(err, supervise.ErrSuspendHeld):
		return true, true
	case err != nil:
		s.operationFailure(w, r, by, request, token, err)
		return false, false
	}
	return false, true
}

func (s *server) postClaimEvent(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	request string, ev supervise.Event) (posted bool, err error) {
	ctx, decided := s.decision(r, token)
	defer decided()
	if s.stopped(w, r, request) {
		return false, nil
	}
	return true, m.Handle(ctx, ev)
}

func (s *server) startUnderWay(r *http.Request, m *supervise.Machine, token claim.Token, request string,
	ev supervise.Event) (underWay bool, stopping string, err error) {
	ctx, decided := s.decision(r, token)
	if stopping := s.stopRefusal(request); stopping != "" {
		decided()
		return false, stopping, nil
	}
	launched, done := m.HandleStart(pg.Worker(ctx, pg.ClassAPI), ev)
	select {
	case err := <-done:
		decided()
		return err == nil && wasClosed(launched), "", err
	case <-launched:
	}
	select {
	case err := <-done:
		decided()
		return err == nil, "", err
	default:
	}
	go func() {
		err := <-done
		decided()
		s.logStartEnded(token, request, err)
	}()
	return true, "", nil
}

func wasClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (s *server) logStartEnded(token claim.Token, request string, err error) {
	if err != nil {
		s.logFailureAt(supervise.DecisionErrorLevel(err), "api: a start answered while it ran ended in an error",
			"request", request, "claim", token, "error", err)
		return
	}
	s.log.Info("api: a start answered while it ran ended", "request", request, "claim", token)
}

func (s *server) deliverEvent(w http.ResponseWriter, r *http.Request, c supervise.Claim) (supervise.Event, bool) {
	if s.releaseRefused(w, r, "deliver") {
		return nil, false
	}
	var req DeliverRequest
	if !s.readBody(w, r, &req, nil) || !s.requireFields(w, r, field{"task", req.Task}) {
		return nil, false
	}
	if s.refusedWhilePaused(w, r, "deliver", c) {
		return nil, false
	}
	return supervise.RequestDeliver{Claim: c.Token, Task: req.Task}, true
}

func suspendEvent(_ http.ResponseWriter, _ *http.Request, c supervise.Claim) (supervise.Event, bool) {
	return supervise.RequestSuspend{Claim: c.Token, Reason: "the operator suspended it", By: supervise.SuspendedByOperator, Asked: true}, true
}

func (s *server) resumeEvent(w http.ResponseWriter, r *http.Request, c supervise.Claim) (supervise.Event, bool) {
	if s.releaseRefused(w, r, "resume") {
		return nil, false
	}
	if s.refusedWhilePaused(w, r, "resume", c) {
		return nil, false
	}
	return supervise.RequestResume{Claim: c.Token, By: supervise.SuspendedByOperator}, true
}

func stopEvent(_ http.ResponseWriter, _ *http.Request, c supervise.Claim) (supervise.Event, bool) {
	return supervise.RequestStop{Claim: c.Token, By: supervise.SuspendedByOperator, Asked: true}, true
}

func (s *server) readOptionalBody(w http.ResponseWriter, r *http.Request, into any) bool {
	body, err := decodeJSON(w, r, into, true)
	if err == nil {
		return true
	}
	if errors.Is(err, io.EOF) && len(bytes.TrimSpace(body)) == 0 {
		return true
	}
	s.refuseBadBody(w, r, err)
	return false
}

func (s *server) forgetSession(w http.ResponseWriter, r *http.Request) {
	var req ForgetSessionRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if !s.requireFields(w, r, field{"session", req.Session}) {
		return
	}
	token := claim.Token(r.PathValue("token"))
	m, release, ok := s.operatorMachine(w, r, token)
	if !ok {
		return
	}
	defer release()
	c := m.Claim()
	if !c.HoldsSession(req.Session) {
		s.refuse(w, r, http.StatusConflict, fmt.Sprintf(
			"forget-session refused: %s records session %s; pass --session %s to start fresh", c.Token, c.Session, c.Session))
		return
	}
	if !forgettable(c.State) {
		s.refuse(w, r, http.StatusConflict, fmt.Sprintf(
			"forget-session refused: %s is %s; suspend, fail, or retire it before starting fresh", c.Token, c.State))
		return
	}
	if s.beforeForgetSessionHandle != nil {
		s.beforeForgetSessionHandle()
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	if s.stopped(w, r, "forget-session") {
		return
	}
	if err := m.Handle(ctx, supervise.RequestForgetSession{Claim: token, Session: req.Session, By: supervise.SuspendedByOperator}); err != nil {
		s.operationFailure(w, r, supervise.SuspendedByOperator, "forget-session", token, err)
		return
	}
	s.log.Info("api: operator forgot session", "claim", token, "session", c.Session, "sessionFile", c.SessionFile)
	s.operatorDone(r, token)
	view := s.operatorAnswer(ctx, m.Claim())
	view.ForgottenSession, view.ForgottenSessionFile = c.Session, c.SessionFile
	s.writeUnparsedAnswer(w, r, http.StatusOK, view)
}

func forgettable(state supervise.ClaimState) bool {
	return state == supervise.StateQueued || state == supervise.StateSuspended || state == supervise.StateFailed || state == supervise.StateRetired
}

func (s *server) retryClaim(w http.ResponseWriter, r *http.Request) {
	token := claim.Token(r.PathValue("token"))
	m, release, ok := s.operatorMachine(w, r, token)
	if !ok {
		return
	}
	defer release()
	var req RetryRequest
	if !s.readOptionalBody(w, r, &req) || s.releaseRefused(w, r, "retry") {
		return
	}
	var (
		status       int
		notRestarted string
	)
	if req.FreshSession {
		status, notRestarted, _, ok = s.freshSession(w, r, m, token, supervise.SuspendedByOperator)
	} else if s.refusedWhilePaused(w, r, "retry", m.View().Claim) {
		return
	} else {
		status, notRestarted, _, ok = s.retryStart(w, r, m, token, false, "", supervise.SuspendedByOperator)
	}
	if !ok {
		return
	}
	s.operatorDone(r, token)
	view := s.operatorAnswer(r.Context(), m.View().Claim)
	view.PhaseNotRestarted = notRestarted
	s.writeUnparsedAnswer(w, r, status, view)
}

func (s *server) closeTree(w http.ResponseWriter, r *http.Request) {
	token := claim.Token(r.PathValue("token"))
	root, release, ok := s.operatorMachine(w, r, token)
	if !ok {
		return
	}
	defer release()
	c := root.Claim()
	ctx, decided := s.decision(r, token)
	defer decided()
	claims, err := s.supervisor.TreeLiveClaims(ctx, c.Tree)
	if err != nil {
		s.logFailure("api: read the claims of a tree the operator closes", "tree", c.Tree, "error", err)
		s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf("closed nothing: the daemon could not read the claims of tree %s", c.Tree))
		return
	}
	defer s.decisions.begin(treeOthers(claims, c.Tree, token))()
	if s.stopped(w, r, "close") {
		return
	}
	if err := root.Handle(ctx, supervise.RequestOperatorClose{Claim: token}); err != nil {
		s.operationFailure(w, r, supervise.SuspendedByOperator, "close", token, err)
		return
	}
	lifecycle, cleanup, err := s.trees.ReserveOperatorTreeCleanup(ctx, s.project, c.Tree)
	if err != nil {
		s.logFailure("api: reserve cleanup of an operator-closed tree", "tree", c.Tree, "error", err)
		s.refuse(w, r, http.StatusConflict, fmt.Sprintf("closed %s's root claim, but its durable tree cleanup could not be reserved: %v. Retry legion claims close once that is resolved", c.Tree, err))
		return
	}
	claims, err = s.supervisor.TreeLiveClaims(ctx, c.Tree)
	if err != nil {
		s.logFailure("api: read the claims of a tree the operator closed", "tree", c.Tree, "error", err)
		s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf("closed %s's root claim %s, but the daemon could not read the tree's other claims to stop them", c.Tree, token))
		return
	}
	others := treeOthers(claims, c.Tree, token)
	defer s.decisions.begin(others)()
	var unstopped []string
	for _, other := range others {
		m, release, ok, err := s.supervisor.MachineOf(ctx, other)
		if err != nil {
			s.logFailure("api: read a claim of a tree the operator closed", "claim", other, "error", err)
			unstopped = append(unstopped, fmt.Sprintf("%s (%v)", other, err))
			continue
		}
		if !ok {
			s.log.Error("api: a claim of a tree the operator closed has no machine to stop", "claim", other)
			unstopped = append(unstopped, fmt.Sprintf("%s (the claim is no longer stored)", other))
			continue
		}
		err = m.Handle(ctx, supervise.RequestStop{Claim: other, By: supervise.SuspendedByOperator, Asked: true})
		release()
		if err != nil {
			s.logFailure("api: stop a claim of a tree the operator closed", "claim", other, "error", err)
			unstopped = append(unstopped, fmt.Sprintf("%s (%v)", other, err))
		}
	}
	if len(unstopped) > 0 {
		s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf("closed %s's root claim %s, but these claims of the tree were not stopped: %s. Stop each now with legion claims stop, then close again: the tree's durable cleanup waits for every claim of it",
			c.Tree, token, strings.Join(unstopped, "; ")))
		return
	}
	if cleanup {
		if err := s.trees.CleanupReservedTree(ctx, s.project, c.Tree, lifecycle.Epoch, s.releaser); err != nil {
			s.logFailure("api: cleanup an operator-closed tree", "tree", c.Tree, "error", err)
			s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf("closed %s's claims, but durable resource cleanup is pending: %v. Retry legion claims close after the reported cleanup error is resolved", c.Tree, err))
			return
		}
		intake.TellCleanupConfirmed(s.handlers...)
	}
	s.operatorDone(r, token)
	s.writeUnparsedAnswer(w, r, http.StatusOK, s.operatorAnswer(ctx, root.Claim()))
}

func (s *server) operatorDone(r *http.Request, token claim.Token) {
	s.log.Info("api: operator request", "route", r.Pattern, "claim", token, "caller", r.RemoteAddr)
}

func treeOthers(claims []supervise.Claim, tree string, root claim.Token) []claim.Token {
	var others []claim.Token
	for _, c := range claims {
		if c.Tree == tree && c.Token != root && c.State != supervise.StateRetired {
			others = append(others, c.Token)
		}
	}
	return others
}

func (s *server) list(w http.ResponseWriter, r *http.Request) {
	asked, refusal := operatorClaimsAsked(r.URL.Query())
	if refusal != "" {
		s.refuse(w, r, http.StatusBadRequest, refusal)
		return
	}
	ctx := r.Context()
	var claims []supervise.Claim
	var next string
	var err error
	switch {
	case asked.token != "":
		var c supervise.Claim
		var found bool
		if c, found, err = s.supervisor.ClaimOfProject(ctx, asked.token); found {
			claims = []supervise.Claim{c}
		}
	case asked.issue != "":
		claims, err = s.supervisor.IssueClaims(ctx, asked.issue)
	case asked.page:
		var more bool
		if claims, more, err = s.supervisor.ShownClaimsPage(ctx, asked.after, asked.limit); more && len(claims) > 0 {
			next = string(claims[len(claims)-1].Token)
		}
	default:
		claims, err = s.supervisor.ShownClaims(ctx)
	}
	if err != nil {
		s.logRequestFailure(r, err, "api: read the claims")
		s.refuse(w, r, http.StatusInternalServerError, "the daemon could not read its claims")
		return
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].Token < claims[j].Token })
	views := make([]OperatorClaim, len(claims))
	for i, c := range claims {
		step := c.Step
		if m, ok := s.supervisor.Machine(c.Token); ok {
			c = m.View().Claim
		}
		views[i] = operatorView(c, step)
	}
	rounds := PodUpdateRounds{}
	if s.podUpdateRounds != nil {
		rounds = s.podUpdateRounds()
	}
	s.writeUnparsedAnswer(w, r, http.StatusOK, OperatorClaims{Claims: views, PodUpdateRounds: &rounds, Next: next})
}

type operatorClaimsRequest struct {
	token claim.Token
	issue string
	page  bool
	after claim.Token
	limit int
}

func operatorClaimsAsked(query url.Values) (operatorClaimsRequest, string) {
	var asked operatorClaimsRequest
	named := 0
	for _, key := range []string{"token", "issue", "after", "limit"} {
		if query.Has(key) {
			named++
		}
	}
	switch {
	case query.Has("token"):
		asked.token = claim.Token(query.Get("token"))
		if named > 1 || asked.token == "" {
			return operatorClaimsRequest{}, "token names one claim, and takes no other parameter"
		}
	case query.Has("issue"):
		asked.issue = query.Get("issue")
		if named > 1 || asked.issue == "" {
			return operatorClaimsRequest{}, "issue names one issue's claims, and takes no other parameter"
		}
	case named > 0:
		asked.page, asked.after, asked.limit = true, claim.Token(query.Get("after")), store.ClaimsPageLimit
		if query.Has("limit") {
			limit, err := strconv.Atoi(query.Get("limit"))
			if err != nil || limit < 1 || limit > store.ClaimsPageLimit {
				return operatorClaimsRequest{}, fmt.Sprintf("limit is a number of claims from 1 to %d", store.ClaimsPageLimit)
			}
			asked.limit = limit
		}
	}
	return asked, ""
}

func (s *server) operationFailure(w http.ResponseWriter, r *http.Request, by supervise.SuspendSource, request string,
	token claim.Token, err error) {
	var refused *supervise.RefusedError
	switch {
	case errors.As(err, &refused):
		s.refuse(w, r, http.StatusConflict, refused.Error())
		return
	case errors.Is(err, supervise.ErrStepLeft):
		s.refuse(w, r, http.StatusConflict, fmt.Sprintf(
			"%s refused: the step %s was read on is another claim's now, and nothing of %s changed, so ask again: %v", request, token, token, err))
		return
	}
	s.logFailure("api: an agent action failed", "by", string(by), "request", request, "claim", token, "error", err)
	s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf("%s %s: %v", request, token, err))
}
