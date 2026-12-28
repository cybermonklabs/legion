package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type HandoffCompleteRequest struct {
	GrantID           string                    `json:"grantId"`
	Summary           string                    `json:"summary"`
	Verdict           string                    `json:"verdict"`
	Commit            string                    `json:"commit,omitempty"`
	Report            string                    `json:"report,omitempty"`
	HandoffID         *string                   `json:"handoffId,omitempty"`
	HandoffVersion    *int                      `json:"handoffVersion,omitempty"`
	WakeAt            *time.Time                `json:"wakeAt,omitempty"`
	CheckOpenedAt     *time.Time                `json:"checkOpenedAt,omitempty"`
	LookID            string                    `json:"lookId,omitempty"`
	PlanRating        *int                      `json:"planRating,omitempty"`
	PlanReason        *string                   `json:"planReason,omitempty"`
	ReturnTo          *int                      `json:"returnTo,omitempty"`
	FailedTasks       []string                  `json:"failedTasks,omitempty"`
	MergedPullRequest *retiredMergedPullRequest `json:"mergedPullRequest,omitempty"`
	Ready             *bool                     `json:"ready,omitempty"`
	StartObservations []StartObservation        `json:"startObservations,omitempty"`
}

// StartObservation is a HEAD that `legion working-copy` read of a task branch's working copy when
// it prepared the copy, and when it read it. The claim's pane file keeps each one, earlier runs'
// among them, and a run's start is the first one on its branch at or after the run began.
type StartObservation struct {
	Branch     string    `json:"branch"`
	Head       string    `json:"head"`
	ObservedAt time.Time `json:"observedAt"`
}

type retiredMergedPullRequest struct {
	Repo        string `json:"repo"`
	Number      int    `json:"number"`
	MergeCommit string `json:"mergeCommit"`
}

const readyRetired = "this completion sends ready: true, which at contract 85 and below armed the daemon's merge of the pull request. " +
	"No daemon at contract 86 or later acts on READY: the merger merges the pull request itself, and the daemon closes " +
	"the issue when it reads that merge. Nothing was recorded. Merge the pull request, then complete again without ready"

const mergeReportRetired = "this completion sends mergedPullRequest, which before this contract reported the merge of the task's pull request for the daemon to verify on GitHub. " +
	"The daemon reads no pull request from GitHub now: Dispatch records the pull request's delivery. Nothing was recorded. " +
	"Complete again without mergedPullRequest"

const handoffRecordRetired = "this completion names handoffId or handoffVersion, a handoff record the worker wrote itself. " +
	"The daemon writes that record now, from the report the completion carries. Nothing was recorded. " +
	"Complete again with report, the handoff as one JSON object, and without handoffId and handoffVersion"

// errLegacyStepWaits marks the store's refusal of a new report at a step that
// waits for its inputs or its gate. stageLegacyCompletion answers it with the
// positional reader's own refusal.
var errLegacyStepWaits = errors.New("the step waits for its inputs or its gate")

func (s *server) stageLegacyCompletion(w http.ResponseWriter, r *http.Request, grant credential.Grant, worker supervise.Claim, req HandoffCompleteRequest) {
	if !s.grants.StillMatches(grant, worker) {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return
	}
	if err := s.keepObservedStart(r.Context(), worker, worker.Generation, req.StartObservations); err != nil {
		s.logRequestFailure(r, err, "api: keep the observed start of a completing claim's run", "claim", worker.Token)
	}
	facts := req.reportFacts()
	problem, err := s.legacyAttestation(r.Context(), grant, worker, req)
	if err != nil {
		s.logRequestFailure(r, err, "api: read whether a legacy attestation already stands", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this completion was already received")
		return
	}
	// A step that waits for its inputs or its gate takes no new report, also
	// none bound by the import. The import's own records judge a replay first.
	var refuseNew error
	if problem != nil && problem.tryAgain {
		refuseNew = errLegacyStepWaits
	}
	var prior store.LegacyReviewReplay
	if grant.Role == claim.RoleReviewer && worker.Abandoned.Session != "" {
		prior = store.LegacyReviewReplay{Session: worker.Abandoned.Session,
			Generation: worker.ServingRun(), Entry: worker.ServingEntry(claim.RoleReviewer)}
	}
	scoped, err := store.StageNewLegacyTaskWorkflowReport(r.Context(), s.pool, grant.Issue, grant.Claim, worker.Session, worker.Generation, prior, facts, refuseNew)
	var invalid *store.InvalidLegacyTaskReport
	switch {
	case errors.Is(err, errLegacyStepWaits):
		s.writeFailure(w, r, problem.refusal.Status, problem.refusal.Code, problem.refusal.Message)
	case errors.As(err, &invalid):
		s.writeFailure(w, r, http.StatusBadRequest, invalid.Refusal.Code, invalid.Refusal.Message)
	case errors.Is(err, store.ErrLegacyTaskReportRecorded), errors.Is(err, store.ErrLegacyTaskReportUnproven):
		s.answerArchivedReplay(w, r, grant, worker, req, errors.Is(err, store.ErrLegacyTaskReportUnproven))
	case errors.Is(err, store.ErrLegacyTaskReportChanged):
		s.writeFailure(w, r, http.StatusConflict, retryChangedCode, err.Error())
	case errors.Is(err, store.ErrLegacyTaskReportNotCurrent):
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE", err.Error())
	case err != nil:
		s.logRequestFailure(r, err, "api: retain a legacy report", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not retain the original completion")
	case !scoped:
		// The positional reader only explains refusals for reports with no
		// retained launch. It must not decide a report bound by the import.
		if problem != nil {
			s.writeFailure(w, r, problem.refusal.Status, problem.refusal.Code, problem.refusal.Message)
			return
		}
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_RUN", "this claim does not serve an imported launch")
	default:
		if s.handoffCompleted != nil {
			s.handoffCompleted(grant.Issue, "")
		}
		s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
	}
}

// answerArchivedReplay answers a report whose own launch has an archived
// receipt with the same summary, body, commit and verdict. That receipt never
// kept returnTo or failedTasks. The earlier positional writer's key keeps both,
// so a completion it took at this claim's place decides them.
func (s *server) answerArchivedReplay(w http.ResponseWriter, r *http.Request, grant credential.Grant, worker supervise.Claim, req HandoffCompleteRequest, unproven bool) {
	taken, err := s.positionalHandoffTaken(r.Context(), grant, worker, req)
	switch {
	case err != nil:
		s.logRequestFailure(r, err, "api: read the earlier writer's key for an archived report", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this completion was already received")
	case taken == positionalMoved:
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE", store.ErrLegacyTaskReportNotCurrent.Error())
	case taken == positionalTookOther:
		s.writeFailure(w, r, http.StatusConflict, retryChangedCode, store.ErrLegacyTaskReportChanged.Error())
	case taken == positionalTookThis || !unproven:
		s.writeFailure(w, r, http.StatusConflict, workflowcore.AlreadyRecordedCode, "this completion was already received; this call changed nothing")
	default:
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_RUN", unprovenReplay(req))
	}
}

func unprovenReplay(req HandoffCompleteRequest) string {
	var named []string
	if req.ReturnTo != nil {
		named = append(named, "returnTo")
	}
	if len(req.FailedTasks) != 0 {
		named = append(named, "failedTasks")
	}
	return fmt.Sprintf("this completion names %s, and no earlier receipt of its launch holds that: the archived report keeps "+
		"no such fact, and the earlier writer took no completion at this claim's place that names it. "+
		"So this completion cannot be taken as a replay of that receipt; nothing was recorded", strings.Join(named, " and "))
}

type positionalTake uint8

const (
	positionalTookNothing positionalTake = iota
	positionalTookThis
	positionalTookOther
	positionalMoved
)

// positionalHandoffTaken reads which completion the earlier positional writer
// took at this claim's place, commit and verdict: this report's own key, or a
// key that names other returnTo or failedTasks. A key that the workflow
// refused took nothing.
func (s *server) positionalHandoffTaken(ctx context.Context, grant credential.Grant, worker supervise.Claim, req HandoffCompleteRequest) (positionalTake, error) {
	key, place, current, err := s.completionLocation().positionalHandoff(ctx, grant, worker, req)
	if err != nil || !current {
		return positionalMoved, err
	}
	if place == "" {
		return positionalTookNothing, nil
	}
	key, place = storetext.Text(key), storetext.Text(place)
	return store.ReadOnly(ctx, s.pool, "read the earlier writer's completion at a place", func(ctx context.Context, tx pgx.Tx) (positionalTake, error) {
		rows, err := tx.Query(ctx, `select event_id from processed_events
			where source = $1 and (event_id = $2 or starts_with(event_id, $2 || ':'))`, "api", place)
		if err != nil {
			return positionalTookNothing, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return positionalTookNothing, err
		}
		taken := positionalTookNothing
		for _, id := range ids {
			refused, err := workflowcore.SpentOnRefusal(ctx, tx, grant.Issue, id)
			switch {
			case err != nil:
				return positionalTookNothing, err
			case refused:
			case id == key:
				return positionalTookThis, nil
			default:
				taken = positionalTookOther
			}
		}
		return taken, nil
	})
}

// positionalHandoff gives the key that the earlier positional writer gave this
// report at the claim's current place, and that key without returnTo and
// failedTasks, which begins every key it gave at the same place, commit and
// verdict. Both are empty when the claim serves no place; current is false
// when the claim no longer names the worker's process.
func (s completionLocation) positionalHandoff(ctx context.Context, grant credential.Grant, worker supervise.Claim, req HandoffCompleteRequest) (key, place string, current bool, err error) {
	var stored supervise.Claim
	p, err := s.handoffPosition(ctx, grant.Issue, grant.Role, grant.Claim, nil, &stored, false)
	if err != nil {
		return "", "", false, err
	}
	if p.issue == nil {
		return "", "", true, nil
	}
	if stored.Generation != worker.Generation || stored.Session != worker.Session {
		return "", "", false, nil
	}
	role := p.stepRole(grant.Role)
	serving, entry, _ := p.claimServes(stored, role, p.roleEntry(role).Entry.Entry)
	if serving == 0 {
		return "", "", true, nil
	}
	of, _ := selectCompletion(p, &stored, grant.Claim)
	if of == "" {
		of = p.phase
	}
	key = phaseHandoffKey(p, grant, of, serving, entry, p.pass, req)
	place = phaseHandoffKey(p, grant, of, serving, entry, p.pass, HandoffCompleteRequest{Commit: req.Commit, Verdict: req.Verdict})
	return key, place, true, nil
}

type HandoffCompleteResponse struct{}

func (s *server) handoffComplete(w http.ResponseWriter, r *http.Request) {
	began := time.Now()
	answer := &completionAnswer{ResponseWriter: w}
	grant, req := s.answerCompletion(answer, r)
	s.log.Info("api: handoff completion answered", "issue", grant.Issue, "role", grant.Role, "claim", grant.Claim, "commit", req.Commit,
		"status", answer.answered(), "code", answer.code, "took", time.Since(began))
}

type completionAnswer struct {
	http.ResponseWriter
	status int
	code   string
}

func (a *completionAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *completionAnswer) noteRefusal(code string) {
	a.code = code
}

func (a *completionAnswer) answered() int {
	if a.status == 0 {
		return http.StatusOK
	}
	return a.status
}

func (s *server) answerCompletion(w http.ResponseWriter, r *http.Request) (grant credential.Grant, req HandoffCompleteRequest) {
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"summary", req.Summary}) {
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_INVALID", "grant is unavailable")
		return
	}
	s.answerClaimCompletion(w, r, grant, req)
	return
}

func (s *server) answerClaimCompletion(w http.ResponseWriter, r *http.Request, grant credential.Grant, req HandoffCompleteRequest) {
	if req.Ready != nil && *req.Ready {
		s.writeFailure(w, r, http.StatusBadRequest, "READY_RETIRED", readyRetired)
		return
	}
	if req.HandoffID != nil || req.HandoffVersion != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "HANDOFF_RECORD_RETIRED", handoffRecordRetired)
		return
	}
	if req.MergedPullRequest != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "MERGE_REPORT_RETIRED", mergeReportRetired)
		return
	}
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	machine, running := s.supervisor.Machine(grant.Claim)
	if !running {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_CLAIM", "the daemon supervises no claim for this grant")
		return
	}
	if req.CheckOpenedAt != nil {
		s.answerCheckCompletion(w, r, grant, req)
		return
	}
	s.answerUnboundCompletion(w, r, grant, machine.Claim(), req)
}

func (s *server) answerCheckCompletion(w http.ResponseWriter, r *http.Request, grant credential.Grant, req HandoffCompleteRequest) {
	var issue *record.Issue
	var check, newest *record.ProductionCheck
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = s.records.Issue(ctx, tx, grant.Issue)
		if err != nil || issue == nil {
			return err
		}
		check, err = s.records.ProductionCheckAt(ctx, tx, grant.Issue, *req.CheckOpenedAt)
		if err != nil {
			return err
		}
		newest, err = s.records.NewestOpenProductionCheck(ctx, tx, grant.Issue)
		return err
	})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	if issue == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return
	}
	if len(req.FailedTasks) > 0 {
		s.writeFailure(w, r, http.StatusBadRequest, "FAILED_TASKS_UNEXPECTED", "a production check reports no failed implementation inputs; nothing was recorded")
		return
	}
	s.checkReport(w, r, grant, issue, check, newest, req)
}

func (s *server) answerUnboundCompletion(w http.ResponseWriter, r *http.Request, grant credential.Grant, worker supervise.Claim, req HandoffCompleteRequest) {
	if req.LookID != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_LOOK_ID_UNEXPECTED", fmt.Sprintf(
			"This completion of %s gives lookId and no checkOpenedAt. Only the report of a production check's look gives a look id, and that report also gives checkOpenedAt. Nothing was recorded. %s A phase completion gives neither.",
			grant.Issue, intake.LookIDRule))
		return
	}
	if req.WakeAt == nil && req.PlanRating == nil && req.PlanReason == nil && worker.ServingRetro() == 0 && worker.ServingCheck().Look == 0 {
		s.stageLegacyCompletion(w, r, grant, worker, req)
		return
	}
	var issue *record.Issue
	var served supervise.Claim
	var retro *record.RunRetro
	var newest *record.ProductionCheck
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = s.records.Issue(ctx, tx, grant.Issue)
		if err != nil || issue == nil {
			return err
		}
		served, err = store.ClaimTx(ctx, tx, grant.Claim)
		if err != nil {
			return err
		}
		retro, err = s.completionLocation().completionRetro(ctx, tx, *issue, &served, record.Run{})
		if err != nil || issue.Phase != phase.Done {
			return err
		}
		newest, err = s.records.NewestOpenProductionCheck(ctx, tx, grant.Issue)
		return err
	})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	if issue == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return
	}
	run := servedRetroRun(served, grant.Claim, retro)
	unratedAfterReport := run > 0 && req.PlanRating == nil && req.PlanReason == nil && retroReportRecorded(retro, run)
	if run > 0 && !unratedAfterReport {
		s.retroReport(w, r, grant, *issue, retro, run, req)
		return
	}
	if issue.Phase == phase.Verifying && served.ServingCheck().Look > 0 {
		s.writeFailure(w, r, http.StatusConflict, "CHECK_LOOK_NOT_SERVED", fmt.Sprintf(
			"This claim serves a look of %s's production check. A report on that look must name its check with checkOpenedAt (check_opened_at in the tool). Nothing was recorded.",
			grant.Issue))
		return
	}
	if issue.Phase == phase.Done {
		s.writeFailure(w, r, http.StatusConflict, "CHECK_LOOK_NOT_SERVED", doneNotServed(grant.Issue, newest, retro, unratedAfterReport))
		return
	}
	if req.WakeAt != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED", fmt.Sprintf(
			"this completion of phase %s of %s names wakeAt, which belongs to the pending report of a production check's look and to nothing else; send it again without a time, and nothing was recorded",
			issue.Phase, grant.Issue))
		return
	}
	if _, refusal := planRatingOf(req); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	s.stageLegacyCompletion(w, r, grant, worker, req)
}

const retryChangedCode = "HANDOFF_RETRY_CHANGED"

func (req HandoffCompleteRequest) reportFacts() report.Facts {
	return report.Facts{Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit, Body: req.Report,
		ReturnTo: req.ReturnTo, FailedTasks: req.FailedTasks}
}

func ownClaim(issue record.Issue, role claim.Role, token claim.Token) bool {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false
	}
	own, err := claim.NewToken(project, issue.Key, role)
	return err == nil && own == token
}

func phaseHandoffKey(position completionPosition, grant credential.Grant, of phase.Phase, serving uint64, entry int64, pass int, req HandoffCompleteRequest) string {
	counted := fmt.Sprint(pass)
	if position.task != "" {
		counted = position.task + ":" + counted
	}
	key := fmt.Sprintf("handoff:%s:%d:%d:%d:%s:%s:%s:%d:%s:%s", grant.Issue, position.treeGeneration,
		position.issue.Generation, serving, completionWho(grant), of, counted, entry, req.Commit, req.Verdict)
	if req.ReturnTo != nil {
		key += fmt.Sprintf(":%d", *req.ReturnTo)
	}
	if len(req.FailedTasks) > 0 {
		key += failedTasksKey(req.FailedTasks)
	}
	return key
}

func completionWho(grant credential.Grant) string {
	who := string(grant.Role)
	if _, agent, ok := grant.Claim.Cut(); ok && string(agent) != string(grant.Role) {
		who += "@" + string(agent)
	}
	return who
}

func returnToRefusal(req HandoffCompleteRequest, failsAStep bool, what string) *intake.Refusal {
	if refusal := report.ValidateReturnTo(req.ReturnTo, failsAStep, what); refusal != nil {
		return &intake.Refusal{Status: http.StatusBadRequest, Code: refusal.Code, Message: refusal.Message}
	}
	return nil
}

func (p completionPosition) claimServes(c supervise.Claim, role claim.Role, runEntry int64) (serving uint64, entry int64, notCurrent string) {
	issue, at := p.issue, p.phase
	if held := c.Pending; c.ServingGeneration == 0 && held != nil && held.ConfirmedAt.IsZero() && held.DeliveredAt.IsZero() &&
		supervise.HoldsTaskOf(held, issue.Generation, at) && at == phase.Step {
		step, found := record.StepOfPlace(p.steps, p.at)
		if !found {
			return 0, 0, fmt.Sprintf("the task this claim holds (%s) is the step phase's, and task %q of %s has no step at its current place",
				held.ID, p.task, issue.Key)
		}
		if claim.Role(step.Role) != role {
			return 0, 0, fmt.Sprintf("the task this claim holds (%s) is the step phase's, and step %d of task %q of %s is the %s's, not this claim's %s",
				held.ID, p.at.Position, p.task, issue.Key, step.Role, role)
		}
	}
	serving, entry = c.ServingAt(issue.Generation, at, role)
	if serving == 0 {
		if role == claim.RoleMerger && at == phase.Verifying {
			if run, held := c.ServingAt(issue.Generation, phase.Merging, role); run != 0 && !record.EntriesDiffer(held, runEntry) {
				return run, held, ""
			}
		}
		notCurrent = heldTaskNotCurrent(issue.Key, issue.Generation, at, role, runEntry, c.Pending)
	}
	return serving, entry, notCurrent
}

func heldTaskNotCurrent(issue string, current uint64, p phase.Phase, role claim.Role, runEntry int64, pending *supervise.Delivery) string {
	switch {
	case !supervise.HoldsTask(pending):
		if pending == nil {
			return fmt.Sprintf("this claim holds no task at all, and %s is on generation %d in %s", issue, current, p)
		}
		return fmt.Sprintf("this claim holds no task, only the daemon's own delivery of what its relaunch ended (%s), and %s is on generation %d in %s",
			pending.ID, issue, current, p)
	case pending.Generation != current:
		run := fmt.Sprintf("generation %d's", pending.Generation)
		if pending.Generation == 0 {
			run = "no run's (an operator's own task carries no generation)"
		}
		return fmt.Sprintf("the task this claim holds (%s) is %s, and %s is on generation %d", pending.ID, run, issue, current)
	case role == claim.RoleMerger && p == phase.Verifying && pending.Phase == phase.Merging && record.EntriesDiffer(pending.Entry, runEntry):
		return fmt.Sprintf("the task this claim holds (%s) is entry %d of the merging phase, and the merger's run of %s stands on entry %d",
			pending.ID, pending.Entry, issue, runEntry)
	case pending.Phase != p:
		of := "names no phase"
		if pending.Phase != "" {
			of = fmt.Sprintf("is the %s phase's", pending.Phase)
		}
		return fmt.Sprintf("the task this claim holds (%s) %s, and %s is in %s", pending.ID, of, issue, p)
	}
	return ""
}

func (s *server) checkReport(w http.ResponseWriter, r *http.Request, grant credential.Grant, recorded *record.Issue, check, newestOpen *record.ProductionCheck, req HandoffCompleteRequest) {
	if check == nil || !check.Open() || !check.OpenedAt.Equal(*req.CheckOpenedAt) {
		message := fmt.Sprintf("%s has no open production check opened at %s; this completion changed nothing",
			grant.Issue, req.CheckOpenedAt.UTC().Format(time.RFC3339Nano))
		if newestOpen != nil {
			message += ". " + intake.AnotherCheckOpen(newestOpen.Looks)
		}
		s.writeFailure(w, r, http.StatusConflict, "CHECK_NOT_OPEN", message)
		return
	}
	if grant.Role != check.Role {
		s.writeFailure(w, r, http.StatusConflict, "CHECK_ROLE_MISMATCH", fmt.Sprintf(
			"%s's production check is the %s's, and this completion is the %s's: only the role the check records reports on it; the record is unchanged, so the check's own role may send this report",
			grant.Issue, check.Role, grant.Role))
		return
	}
	if req.LookID == "" || !namesCurrentLook(*check, req.LookID) {
		status, code, gives := http.StatusConflict, "CHECK_LOOK_NOT_OPEN", "gives a look id that is not the id of the current look"
		if req.LookID == "" {
			status, code, gives = http.StatusBadRequest, "CHECK_LOOK_ID_REQUIRED", "gives no lookId"
		}
		s.writeFailure(w, r, status, code, fmt.Sprintf(
			"This report on %s's production check %s. The current look of the check is look %d. %s Nothing was recorded. Send the report again with the look id from the task of look %d.",
			grant.Issue, gives, check.Looks, intake.LookIDRule, check.Looks))
		return
	}
	if req.Verdict != "pass" && req.Verdict != "pending" && req.Verdict != "fail" {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_VERDICT_REQUIRED", "a production check report names a verdict of pass, pending or fail")
		return
	}
	if req.Verdict == "pending" && req.WakeAt == nil && !check.Last {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_WAKE_REQUIRED", fmt.Sprintf(
			"a pending report names wakeAt, when the next look of %s's production check is due; look %d stays open and nothing was recorded, so send this report again with a time",
			grant.Issue, check.Looks))
		return
	}
	if req.WakeAt != nil && (req.Verdict != "pending" || check.Last) {
		why := fmt.Sprintf("and no look follows it: a %s report closes the check", req.Verdict)
		if req.Verdict == "pending" {
			why = fmt.Sprintf("and no look follows it: look %d is the check's last, after which it closes as not run", check.Looks)
			if recorded != nil && record.VerificationParked(*recorded) {
				why = fmt.Sprintf("for the check's last look, look %d, which names no wake: while the issue is parked the check stays open until the issue's resume starts that look again", check.Looks)
			}
		}
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED", fmt.Sprintf(
			"this report names wakeAt %s; send it again without a time, and nothing was recorded", why))
		return
	}
	if req.Commit != "" || req.Report != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_PHASE_FIELDS_UNEXPECTED",
			"a check report carries no commit or report. Remove those phase fields and send the report again. Nothing was recorded.")
		return
	}
	what := fmt.Sprintf("this report on look %d of %s's production check", check.Looks, grant.Issue)
	if _, refusal := planRatingOf(req); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if refusal := returnToRefusal(req, false, what); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	var floor int64
	if req.Verdict == "fail" || req.Verdict == "pending" && check.Last && recorded != nil && check.Reassesses(*recorded) {
		read, ok := s.reportPrefix(w, r, check.Issue)
		if !ok {
			return
		}
		floor = read
	}
	eventID := fmt.Sprintf("check:%s:%s:%d:%s", grant.Issue, check.ID(), check.Looks, req.Verdict)
	result, err := s.apply(r.Context(), "api", eventID, intake.CheckReport{Issue: grant.Issue, Claim: grant.Claim, Look: check.Looks,
		OpenedAt: check.OpenedAt, Verdict: req.Verdict, Summary: req.Summary, WakeAt: req.WakeAt, ResultFloor: floor})
	if err != nil {
		s.logRequestFailure(r, err, "api: apply a check report", "issue", grant.Issue, "event", eventID)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply handoff fact")
		return
	}
	if result.Duplicate {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_ALREADY_RECORDED", fmt.Sprintf(
			"the %s report on look %d of %s's production check was already received; this call changed nothing", req.Verdict, check.Looks, grant.Issue))
		return
	}
	if result.Refusal != nil {
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
		return
	}
	s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
}

func (s *server) reportPrefix(w http.ResponseWriter, r *http.Request, issue string) (int64, bool) {
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return 0, false
	}
	row, err := s.dispatch.IssueRow(r.Context(), issue)
	if err == nil && row.LastSeq > 0 {
		return row.LastSeq, true
	}
	if err == nil {
		err = fmt.Errorf("the answer names no position in the issue's event log (last_seq %d)", row.LastSeq)
	}
	s.log.Warn("api: read the event log position a closing check report carries", "issue", issue, "error", err)
	s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_READ_FAILED", fmt.Sprintf(
		"Dispatch did not answer the read of %s's event log position (%v): report again once Dispatch answers; this report changed nothing",
		issue, err))
	return 0, false
}

func namesCurrentLook(check record.ProductionCheck, lookID string) bool {
	current := check.CurrentLookID()
	return current != "" && subtle.ConstantTimeCompare([]byte(lookID), []byte(current)) == 1
}

func servedRetroRun(c supervise.Claim, caller claim.Token, retro *record.RunRetro) uint64 {
	if run := c.ServingRetro(); run > 0 {
		return uint64(run)
	}
	if retro != nil && retro.Open() && retro.Entry > 0 && retro.Agent == caller &&
		c.ServingRun() == retro.Generation && c.ServingEntry(record.PlaceRole(record.PlaceRetro, record.PlanStep{})) == retro.Entry {
		return retro.Generation
	}
	return 0
}

func retroReportRecorded(retro *record.RunRetro, run uint64) bool {
	return retro != nil && retro.Generation == run && retro.EndedAt != nil && retro.EndedBy == record.RetroEndReport
}

func (s *server) retroReport(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue record.Issue, retro *record.RunRetro, run uint64, req HandoffCompleteRequest) {
	if len(req.FailedTasks) > 0 {
		s.writeFailure(w, r, http.StatusBadRequest, "FAILED_TASKS_UNEXPECTED", "a retro reports no failed implementation inputs; nothing was recorded")
		return
	}
	name := record.RetroName(issue, run)
	if retro == nil || retro.Generation != run || (retro.EndedAt != nil && retro.EndedBy != record.RetroEndReport) {
		s.logRetroNotOpen(r, grant, retro, run)
		s.writeFailure(w, r, http.StatusConflict, "RETRO_NOT_OPEN", retroNotOpen(grant.Issue, run, retro, name))
		return
	}
	if grant.Claim != retro.Agent {
		s.writeFailure(w, r, http.StatusConflict, "RETRO_AGENT_MISMATCH", fmt.Sprintf(
			"the %s of %s run %d is the %s's, and this completion is the %s's: only that agent reports it; nothing was recorded",
			name, grant.Issue, run, agentRole(retro.Agent), grant.Role))
		return
	}
	what := fmt.Sprintf("this report of the %s of %s run %d", name, grant.Issue, run)
	if req.Verdict != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "RETRO_VERDICT_UNEXPECTED", fmt.Sprintf(
			"%s names verdict %q, and a retro gives none: it rates the plan in planRating and planReason; send it again without the verdict, and nothing was recorded",
			what, req.Verdict))
		return
	}
	if req.WakeAt != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED", fmt.Sprintf(
			"%s names wakeAt, which belongs to the pending report of a production check's look and to nothing else; send it again without a time, and nothing was recorded", what))
		return
	}
	if refusal := returnToRefusal(req, false, what); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	rating, refusal := planRatingOf(req)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if req.Report != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "HANDOFF_REPORT_UNEXPECTED", fmt.Sprintf(
			"%s carries a report, and a retro ends with no handoff: its report rates the plan; send it again without report, and nothing was recorded", what))
		return
	}
	event := fmt.Sprintf("retro-after-close:%s:%d", grant.Issue, run)
	if retro.Task != "" && !retro.Legacy {
		event += ":" + retro.Task
	}
	result, err := s.apply(r.Context(), "api", event, intake.RetroReport{Issue: grant.Issue,
		Claim: grant.Claim, Generation: run, Task: retro.Task, PlanRating: rating})
	if err != nil {
		s.logRequestFailure(r, err, "api: apply a retro report", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply handoff fact")
		return
	}
	if result.Duplicate {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_ALREADY_RECORDED", fmt.Sprintf(
			"the report of the %s of %s run %d was already received; this call changed nothing", name, grant.Issue, run))
		return
	}
	if result.Refusal != nil {
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
		return
	}
	s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
}

func (s *server) logRetroNotOpen(r *http.Request, grant credential.Grant, retro *record.RunRetro, run uint64) {
	var endedBy record.RetroEndCause
	task, readErr := "", ""
	if retro != nil && retro.Generation == run {
		endedBy = retro.EndedBy
		task = retro.Task
	}
	if task == "" {
		legacyTask, err := store.ReadOnly(r.Context(), s.pool, "read the task of the retro of "+grant.Issue,
			func(ctx context.Context, tx pgx.Tx) (string, error) {
				return record.RetroTaskOf(ctx, tx, grant.Issue, run)
			})
		task = legacyTask
		if err != nil {
			readErr = err.Error()
		}
	}
	s.log.Info("api: a report of a retro that is not open is refused", "issue", grant.Issue, "task", task, "run", run,
		"ended_by", endedBy, "claim", grant.Claim, "code", "RETRO_NOT_OPEN", "task_read_error", readErr)
}

func retroNotOpen(key string, run uint64, retro *record.RunRetro, name string) string {
	switch {
	case retro == nil:
		return fmt.Sprintf("%s holds no %s, and this report is of run %d's; nothing was recorded", key, name, run)
	case retro.Generation != run:
		return fmt.Sprintf("the %s of %s is run %d's, and this report is of run %d's; nothing was recorded", name, key, retro.Generation, run)
	}
	return fmt.Sprintf("the %s of %s run %d ended %s %s, and takes no report now; nothing was recorded", name, key, run, retro.Outcome, retro.EndedHow())
}

func doneNotServed(key string, check *record.ProductionCheck, retro *record.RunRetro, reported bool) string {
	var whose []string
	if check != nil && check.Open() {
		whose = append(whose, fmt.Sprintf(
			"Its production check is the %s's. Only that role reports on it, with the verdict pass, pending or fail. "+intake.LookIDRule,
			check.Role))
	}
	if retro != nil && retro.Open() {
		whose = append(whose, fmt.Sprintf(
			"The retro Legion runs after its close (of run %d) is the %s's, and only a turn of that agent's own retro task reports it, with planRating and planReason and no verdict.",
			retro.Generation, agentRole(retro.Agent)))
	}
	says := strings.Join(whose, " ") + " Every other role has nothing to report here."
	if len(whose) == 0 {
		says = "It has no open production check and no open retro after its close, so there is nothing here for any role to report."
		if retro != nil && retro.EndedBy == record.RetroEndBound {
			says = fmt.Sprintf("It has no open production check, and the retro Legion ran after its close (of run %d) ended %s, so there is nothing here for any role to report.",
				retro.Generation, retro.EndedHow())
		}
	}
	works := "this session works no retro after its close"
	if reported {
		works = "the retro after its close that this session works already holds its report, and a completion with no rating does not report it again"
	}
	return fmt.Sprintf("%s is done, and no phase of it is open. This completion names no check with checkOpenedAt, and %s. This completion reported on nothing and recorded nothing. %s",
		key, works, says)
}

func finishedTaskCompletion(role claim.Role, issue, task string, state record.TaskState) *intake.Refusal {
	stands := "is done"
	if state == record.TaskPassed {
		stands = "passed its own steps and waits for attestation"
	}
	if state == record.TaskLeft {
		stands = "left the workflow with its issue before it was done"
	}
	return &intake.Refusal{Status: http.StatusConflict, Code: "HANDOFF_NOT_CURRENT_PHASE", Message: fmt.Sprintf(
		"task %s of %s %s, so the %s runs no phase of it; this completion changed nothing", task, issue, stands, role)}
}

func agentRole(agent claim.Token) string {
	if _, name, ok := agent.Cut(); ok {
		return string(name)
	}
	return string(agent)
}
