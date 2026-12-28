package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type OwedRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
}

type OwedResponse struct {
	Owes      bool        `json:"owes"`
	Work      string      `json:"work"`
	WorkID    string      `json:"workId,omitempty"`
	Architect claim.Token `json:"architect,omitempty"`
	Wait      *WaitView   `json:"wait,omitempty"`
}

func (s *server) claimOwed(w http.ResponseWriter, r *http.Request) {
	var req OwedRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		return
	}
	_, c, ok := s.askingClaim(w, r, req.ClaimToken, req.SessionID, req.Secret, AnswerOwed, OwedResponse{},
		"an owed request", "the owed request")
	if !ok {
		return
	}
	architect := c.Role == claim.RoleArchitect
	if s.pool == nil && (architect || !isPhaseWorker(c.Role)) {
		s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
		return
	}
	if s.pool == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon reads no issue record, so it cannot say what this claim owes")
		return
	}
	var position *completionPosition
	var native OwedResponse
	var matched, confirmedLook bool
	if pending := c.Pending; pending != nil && pending.CheckLook.Look > 0 && !pending.ConfirmedAt.IsZero() {
		read, ok := s.readOwedPosition(w, r, c)
		if !ok {
			return
		}
		position = &read
		_, kind := owedOf(c, read, "")
		confirmedLook = kind == owedLook
	}
	if !confirmedLook {
		var err error
		native, matched, err = s.nativeTaskOwed(r.Context(), c)
		if err != nil {
			s.logRequestFailure(r, err, "api: the claim's task launch could not be read for what it owes", "claim", req.ClaimToken)
			s.writeFailure(w, r, http.StatusServiceUnavailable, "TASK_OWED_UNAVAILABLE", "could not read what the claim's task launch owes")
			return
		}
		if !matched && !architect && !isPhaseWorker(c.Role) {
			s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
			return
		}
	}
	if position == nil {
		read, ok := s.readOwedPosition(w, r, c)
		if !ok {
			return
		}
		position = &read
	}
	var owner claim.Token
	var err error
	if position.issue != nil && !architect {
		if owner, err = s.owningArchitect(r.Context(), *position.issue); err != nil {
			s.logRequestFailure(r, err, "api: the architect that owns a claim could not be read for what it owes", "claim", req.ClaimToken)
			s.refuse(w, r, http.StatusInternalServerError, "read the architect that owns the claim: "+err.Error())
			return
		}
	}
	answer := native
	if matched {
		answer.Architect = owner
	} else {
		var kind owedKind
		answer, kind = owedOf(c, *position, owner)
		if kind == owedPhase {
			bound, err := s.phaseCompletionBound(r.Context(), c, *position)
			if err != nil {
				s.logRequestFailure(r, err, "api: the binding of a claim could not be read for what it owes", "claim", req.ClaimToken)
				s.refuse(w, r, http.StatusInternalServerError, "read the binding of the claim: "+err.Error())
				return
			}
			if !bound {
				answer = OwedResponse{Architect: owner}
			}
		}
	}
	if position.issue != nil && answer.Wait == nil {
		run, standing, err := s.claimRun(r.Context(), c, *position.issue)
		if err != nil {
			s.writeFailure(w, r, http.StatusInternalServerError, "WAIT_READ_FAILED", "could not read the claim's wait")
			return
		}
		if standing {
			answer.Wait = WaitViewOf(*run)
		}
	}
	s.writeAnswer(w, r, AnswerOwed, http.StatusOK, answer)
}

func (s *server) askingClaim(w http.ResponseWriter, r *http.Request, token claim.Token, session, secret string, answer AnswerID, nothing any,
	one, the string,
) (*supervise.Machine, supervise.Claim, bool) {
	m, c, ok := s.authenticated(token, secret)
	if !ok {
		c, held, found, read := s.claimWithoutSecret(w, r, token, one, the, true)
		if !read {
			return nil, supervise.Claim{}, false
		}
		failed := held && c.State == supervise.StateFailed && (c.Session == "" || c.HoldsSession(session))
		ended := found && c.State == supervise.StateQueued && c.Session != "" && c.HoldsSession(session)
		if (failed || ended) && provesTerminalClaim(c, secret) {
			s.writeAnswer(w, r, answer, http.StatusOK, nothing)
			return nil, supervise.Claim{}, false
		}
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return nil, supervise.Claim{}, false
	}
	if c.Session != "" && !c.HoldsSession(session) {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return nil, supervise.Claim{}, false
	}
	if s.refuseIfStaleClaim(w, r, c) {
		return nil, supervise.Claim{}, false
	}
	return m, c, true
}

func (s *server) readOwedPosition(w http.ResponseWriter, r *http.Request, c supervise.Claim) (completionPosition, bool) {
	position, err := s.claimPosition(r.Context(), c)
	if err != nil {
		s.logRequestFailure(r, err, "api: the record of a claim's issue could not be read for what it owes", "claim", c.Token)
		s.refuse(w, r, http.StatusInternalServerError, "read the issue record: "+err.Error())
		return completionPosition{}, false
	}
	return position, true
}

func (s *server) claimPosition(ctx context.Context, c supervise.Claim) (completionPosition, error) {
	var openedAt *time.Time
	if look := c.ServingCheck(); look.Look > 0 {
		openedAt = &look.OpenedAt
	}
	var held supervise.Claim
	return s.handoffPosition(ctx, c.Issue, c.Role, c.Token, openedAt, &held, true)
}

func (s *server) claimRun(ctx context.Context, c supervise.Claim, issue record.Issue) (*record.Run, bool, error) {
	var held *record.Run
	standing := false
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := s.records.RunOfClaim(ctx, tx, c.Issue, issue.Generation, c.Token)
		if err != nil || !found {
			return err
		}
		held = &run
		if run.Wait == nil || run.Wait.EndedAt != nil {
			return nil
		}
		cause, err := record.WaitEndCause(ctx, s.records, tx, issue, run)
		standing = err == nil && cause == ""
		return err
	})
	return held, standing, err
}

func (s *server) owningArchitect(ctx context.Context, issue record.Issue) (claim.Token, error) {
	var owner claim.Token
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		walk, err := record.ReadOwnerWalk(ctx, s.records, tx, s.project, issue.Tree)
		if err != nil {
			return err
		}
		owner, err = walk.Architect(issue, false)
		return err
	})
	return owner, err
}

func owedBy(c supervise.Claim, position completionPosition, owner claim.Token) OwedResponse {
	answer, _ := owedOf(c, position, owner)
	return answer
}

// phaseCompletionBound reports whether the completion route takes this claim's phase completion,
// so that owed names no phase the route refuses (R34: only the current authorized launch supplies a
// current result). The route stages a plain completion only where the task workflow import binds
// the claim, or sends it to Dispatch where a live task launch binds the process of a plugin below
// the dispatch-run-reports entry (stageLegacyCompletion, forwardTaskLaunchCompletion), and refuses
// every other one HANDOFF_NO_RUN. A merger in merging completes with a merge report, which the route
// takes from its merge run with no import (answerClaimCompletion).
func (s *server) phaseCompletionBound(ctx context.Context, c supervise.Claim, position completionPosition) (bool, error) {
	if position.stepRole(c.Role) == claim.RoleMerger && position.phase == phase.Merging {
		return true, nil
	}
	bound, err := store.LegacyTaskReportBinds(ctx, s.pool, c.Issue, c.Token, c.Session, c.Generation)
	if err != nil || bound || c.PluginContract >= DaemonAPIDispatchRunReports() {
		return bound, err
	}
	_, launched, err := store.LiveTaskLaunchOfClaim(ctx, s.pool, c.Token, c.Session, c.Generation)
	return launched, err
}

type owedKind int

const (
	owedNone owedKind = iota
	owedLook
	owedRetro
	owedPhase
)

func owedOf(c supervise.Claim, position completionPosition, owner claim.Token) (OwedResponse, owedKind) {
	issue := position.issue
	if issue == nil {
		return OwedResponse{}, owedNone
	}
	nothing := OwedResponse{Architect: owner}
	if look := c.ServingCheck(); look.Look > 0 {
		if check := position.check; check != nil && check.Open() && check.LookOpen && check.Looks == look.Look &&
			check.NamedBy(look.OpenedAt) && check.IsReportRole(c.Role) {
			return OwedResponse{Owes: true, Work: "the production check of " + issue.Key, WorkID: lookWorkID(*issue, *check, look.Look),
				Architect: owner}, owedLook
		}
	}
	if run := servedRetroRun(c, c.Token, position.retro); run > 0 {
		if retro := position.retro; retro != nil && retro.Open() && retro.Generation == run && retro.Agent == c.Token {
			return OwedResponse{Owes: true, Work: "the " + record.RetroName(*issue, run) + " of " + issue.Key,
				WorkID: retroWorkID(issue.Key, retro.Generation, retro.Entry), Architect: owner}, owedRetro
		}
	}
	at := position.phase
	role := position.stepRole(c.Role)
	if role == claim.RoleArchitect {
		return nothing, owedNone
	}
	works := issue.RunsAt(at, role)
	notTheStepsWorker := position.stepClaim != "" && c.Token != "" && c.Token != position.stepClaim
	if position.lingers || !works || notTheStepsWorker {
		return nothing, owedNone
	}
	run := position.roleEntry(role)
	entered := run.Entry.Entry
	if !position.stands(role, entered) {
		return nothing, owedNone
	}
	serving, entry, _ := position.claimServes(c, role, entered)
	row := position.roleRow(role)
	if !record.PhaseOwed(serving, issue.Generation, entry, entered, row.Completed(),
		record.MergedInMerging(position.pullRequest, at)) {
		return nothing, owedNone
	}
	return OwedResponse{Owes: true, Work: fmt.Sprintf("the %s phase of %s", at, issue.Key),
		WorkID: position.phaseWorkID(role, at, max(entry, entered), run), Architect: owner}, owedPhase
}

func lookWorkID(issue record.Issue, check record.ProductionCheck, look int) string {
	return fmt.Sprintf("look:%s:%d:%d", issue.Key, check.OpenedAt.UnixMicro(), look)
}

func retroWorkID(key string, generation uint64, entry int64) string {
	return fmt.Sprintf("retro:%s:%d:%d", key, generation, entry)
}

func (p completionPosition) phaseWorkID(role claim.Role, at phase.Phase, entry int64, run record.Run) string {
	if at == phase.Retro && entry > 0 {
		return retroWorkID(p.issue.Key, p.issue.Generation, entry)
	}
	head := fmt.Sprintf("phase:%s:%d:%s:%d", p.issue.Key, p.issue.Generation, role, entry)
	place, placed := p.runPlace(role)
	switch ref := run.Ref; {
	case placed && ref.Kind() != "" && ref.Place() == place && ref.Generation() == p.issue.Generation:
		return fmt.Sprintf("%s:run:%s:%d:%d:%s", head, place.Kind, place.Place, ref.Starts(), place.Task)
	case placed:
		return fmt.Sprintf("%s:place:%s:%d:%s", head, place.Kind, place.Place, place.Task)
	case role == claim.RoleMerger && at == phase.Verifying:
		at = phase.Merging
	}
	return fmt.Sprintf("%s:at:%s", head, at)
}

func (s *server) nativeTaskOwed(ctx context.Context, c supervise.Claim) (OwedResponse, bool, error) {
	launches, err := store.TaskWaitLaunches(ctx, s.pool, c.Token, c.Generation, c.Session)
	if err != nil {
		return OwedResponse{}, false, err
	}
	if len(launches) == 0 {
		exact, err := store.TaskClaimHeld(ctx, s.pool, c.Token)
		return OwedResponse{}, exact, err
	}
	client, ok := s.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return OwedResponse{}, true, errors.New("the daemon has no current task launch authority")
	}
	var current store.SavedTaskLaunch
	for _, launch := range launches {
		eligible, err := client.TaskLaunchEligible(ctx, launch.TaskLaunch, c.Session, launch.TaskLaunchProof)
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && (refusal.Status == http.StatusConflict || refusal.Status == http.StatusNotFound) {
			continue
		}
		if err != nil {
			return OwedResponse{}, true, err
		}
		if !eligible {
			continue
		}
		held, err := store.TaskDeliveryHeld(ctx, s.pool, launch.TaskLaunch, launch.TaskLaunchProof, c.Token, c.Generation, c.Session)
		if err != nil {
			return OwedResponse{}, true, err
		}
		if !held {
			continue
		}
		if current.BindingID != "" {
			return OwedResponse{}, true, errors.New("the claim has more than one current task launch")
		}
		current = launch
	}
	if current.BindingID == "" {
		return OwedResponse{}, true, nil
	}
	answer := OwedResponse{
		Owes: true,
		Work: fmt.Sprintf("task %s of %s", current.Task, current.Issue),
		WorkID: fmt.Sprintf("task:%s:%s:%d:%d:%s", current.Issue, current.Attempt, current.Launch,
			current.ProcessGeneration, current.Task),
	}
	if current.Issue != c.Issue {
		return answer, true, nil
	}
	snapshot, err := client.WorkflowSnapshot(ctx, current.Issue)
	if err != nil {
		return OwedResponse{}, true, err
	}
	for _, waiting := range snapshot.TaskWaits() {
		if waiting.Current && waiting.Task == current.Task && waiting.Attempt == current.Attempt &&
			waiting.Launch == current.Launch && waiting.Session == current.Session {
			answer.Wait = &WaitView{ID: waiting.ID, Issue: current.Issue, Generation: c.ServingRun(), Claim: c.Token,
				Kind: "task", Task: waiting.Task, TaskAttempt: waiting.Attempt, TaskLaunch: waiting.Launch, WaitingOn: waiting.WaitingOn,
				WakeAt: waiting.WakeAt, DeclaredAt: waiting.DeclaredAt}
			break
		}
	}
	return answer, true, nil
}
