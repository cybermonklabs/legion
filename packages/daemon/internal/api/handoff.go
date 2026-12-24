package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type HandoffCompleteRequest struct {
	GrantID           string                   `json:"grantId"`
	Summary           string                   `json:"summary"`
	Verdict           string                   `json:"verdict"`
	Commit            string                   `json:"commit,omitempty"`
	Report            string                   `json:"report,omitempty"`
	HandoffID         *string                  `json:"handoffId,omitempty"`
	HandoffVersion    *int                     `json:"handoffVersion,omitempty"`
	WakeAt            *time.Time               `json:"wakeAt,omitempty"`
	CheckOpenedAt     *time.Time               `json:"checkOpenedAt,omitempty"`
	LookID            string                   `json:"lookId,omitempty"`
	PlanRating        *int                     `json:"planRating,omitempty"`
	PlanReason        *string                  `json:"planReason,omitempty"`
	ReturnTo          *int                     `json:"returnTo,omitempty"`
	FailedTasks       []string                 `json:"failedTasks,omitempty"`
	MergedPullRequest *MergedPullRequestReport `json:"mergedPullRequest,omitempty"`
	Ready             *bool                    `json:"ready,omitempty"`
}

const readyRetired = "this completion sends ready: true, which at contract 85 and below armed the daemon's merge of the pull request. " +
	"No daemon at contract 86 or later acts on READY: the merger merges the pull request itself, and the daemon closes " +
	"the issue when it reads that merge. Nothing was recorded. Merge the pull request, then complete again without ready"

const handoffRecordRetired = "this completion names handoffId or handoffVersion, a handoff record the worker wrote itself. " +
	"The daemon writes that record now, from the report the completion carries. Nothing was recorded. " +
	"Complete again with report, the handoff as one JSON object, and without handoffId and handoffVersion"

type HandoffCompleteResponse struct {
	Notice *CompletionNotice `json:"notice,omitempty"`
}

// CompletionNotice tells the worker what the daemon did not act on in a completion it took: Code
// is a stable name and Message says why. It is no refusal: the completion is recorded, and the
// same completion sent again is answered HANDOFF_ALREADY_RECORDED.
type CompletionNotice struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// verdictNotTakenCode names the notice of a testing step's completion whose test record carries a
// check states serial (verdictNotTaken).
const verdictNotTakenCode = "VERDICT_NOT_TAKEN"

// verdictNotTaken is the notice of a testing step's completion taken with record, the test record
// of issue that Dispatch stored check states serial on: Dispatch's check states at the tested head
// decide the testing move, so the verdict the completion carried moves nothing and the step's row
// holds none. The core judges the completion by that verdict, so the serial only ever adds this
// notice, never a refusal.
func verdictNotTaken(issue, record string, serial int64, verdict string) *CompletionNotice {
	return &CompletionNotice{Code: verdictNotTakenCode, Message: fmt.Sprintf(
		"the test record %s of %s carries Dispatch's check states serial %d, so Dispatch's check states at the head you tested decide the testing move, and your verdict %s was not taken; the completion was recorded, and no further call is needed",
		record, issue, serial, verdict)}
}

func (s *server) handoffComplete(w http.ResponseWriter, r *http.Request) {
	began := time.Now()
	answer := &completionAnswer{ResponseWriter: w}
	grant, req, started, recorded, at := s.answerCompletion(answer, r)
	s.log.Info("api: handoff completion answered", "issue", grant.Issue, "role", grant.Role, "claim", grant.Claim,
		"task", at.task, "place", at.place, "run", at.run, "entry", at.entry,
		"handoffId", recorded.ID, "handoffVersion", recorded.Version, "commit", req.Commit,
		"status", answer.answered(), "code", answer.code, "took", time.Since(began), "started", startedWord(started))
}

type completedAt struct {
	task, place, run string
	entry            int64
}

func completedAtOf(position completionPosition) completedAt {
	at := completedAt{task: position.task}
	if position.at.Kind != "" {
		at.place = fmt.Sprintf("%s/%d", position.at.Kind, position.at.Position)
	}
	if position.ran {
		run := position.run.Ref.Place()
		at.run = fmt.Sprintf("%s %s/%d#%d", run.Task, run.Kind, run.Place, position.run.Entry.Entry)
	}
	return at
}

func startedWord(roles []claim.Role) string {
	var word strings.Builder
	for i, role := range roles {
		if i > 0 {
			word.WriteString(plan.JoinMark)
		}
		word.WriteString(string(role))
	}
	return word.String()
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

func (s *server) answerCompletion(w http.ResponseWriter, r *http.Request) (grant credential.Grant, req HandoffCompleteRequest, started []claim.Role, wrote dispatch.Handoff, at completedAt) {
	receivedAt := s.now().UTC()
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
	if req.Ready != nil && *req.Ready {
		s.writeFailure(w, r, http.StatusBadRequest, "READY_RETIRED", readyRetired)
		return
	}
	if req.HandoffID != nil || req.HandoffVersion != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "HANDOFF_RECORD_RETIRED", handoffRecordRetired)
		return
	}
	if req.MergedPullRequest != nil && (req.CheckOpenedAt != nil || req.LookID != "" || req.WakeAt != nil ||
		req.Verdict != "" || req.Report != "" || req.PlanRating != nil || req.PlanReason != nil || req.ReturnTo != nil || len(req.FailedTasks) != 0) {
		s.writeFailure(w, r, http.StatusBadRequest, "MERGE_REPORT_FIELDS", "a merge report names the pull request, its head and its merge commit alone")
		return
	}
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	_, running := s.supervisor.Machine(grant.Claim)
	if !running {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_CLAIM", "the daemon supervises no claim for this grant")
		return
	}
	var c supervise.Claim
	position, err := s.handoffPosition(r.Context(), grant.Issue, grant.Role, grant.Claim, req.CheckOpenedAt, &c, false)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	issue := position.issue
	at = completedAtOf(position)
	if issue == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return
	}
	if req.CheckOpenedAt != nil {
		if len(req.FailedTasks) > 0 {
			s.writeFailure(w, r, http.StatusBadRequest, "FAILED_TASKS_UNEXPECTED", "a production check reports no failed implementation inputs; nothing was recorded")
			return
		}
		s.checkReport(w, r, grant, position.issue, position.check, position.newestOpenCheck, req)
		return
	}
	if req.LookID != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_LOOK_ID_UNEXPECTED", fmt.Sprintf(
			"This completion of %s gives lookId and no checkOpenedAt. Only the report of a production check's look gives a look id, and that report also gives checkOpenedAt. Nothing was recorded. %s A phase completion gives neither.",
			grant.Issue, intake.LookIDRule))
		return
	}
	of, run := selectCompletion(position, &c, grant.Claim)
	unratedAfterReport := run > 0 && req.PlanRating == nil && req.PlanReason == nil && retroReportRecorded(position.retro, run)
	if run > 0 && !unratedAfterReport {
		s.retroReport(w, r, grant, *issue, position.retro, run, req)
		return
	}
	if issue.Phase == phase.Verifying && c.ServingCheck().Look > 0 {
		s.writeFailure(w, r, http.StatusConflict, "CHECK_LOOK_NOT_SERVED", fmt.Sprintf(
			"This claim serves a look of %s's production check. A report on that look must name its check with checkOpenedAt (check_opened_at in the tool). Nothing was recorded.",
			grant.Issue))
		return
	}
	if issue.Phase == phase.Done {
		s.writeFailure(w, r, http.StatusConflict, "CHECK_LOOK_NOT_SERVED", doneNotServed(grant.Issue, position.newestOpenCheck, position.retro, unratedAfterReport))
		return
	}
	if position.noStep {
		refusal := intake.NoStepOfPlan(grant.Role, grant.Issue)
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	stands := position.phase
	finished := stands == phase.Done
	role := position.stepRole(grant.Role)
	planRole := claim.IsPlanRoleName(role)
	if (role == claim.RoleImplementer || role == claim.RoleMerger || planRole) && !s.requireFailureFields(w, r, field{"commit", req.Commit}) {
		return
	}
	if role == claim.RoleTester && req.Verdict != "pass" && req.Verdict != "fail" {
		s.writeFailure(w, r, http.StatusBadRequest, "TESTER_VERDICT_REQUIRED", "tester verdict must be pass or fail")
		return
	}
	if planRole && req.Verdict != "pass" && req.Verdict != "fail" {
		s.writeFailure(w, r, http.StatusBadRequest, "STEP_VERDICT_REQUIRED", fmt.Sprintf("a step of the role %s reports the verdict pass or fail; nothing was recorded", role))
		return
	}
	if role != claim.RoleTester && !planRole && req.Verdict != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN", "only a tester or a role of the issue's plan reports a verdict")
		return
	}
	if refusal := returnToRefusal(req, req.Verdict == "fail", fmt.Sprintf("this completion of phase %s of %s", stands, grant.Issue)); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if req.WakeAt != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED", fmt.Sprintf(
			"this completion of phase %s of %s names wakeAt, which belongs to the pending report of a production check's look and to nothing else; send it again without a time, and nothing was recorded",
			stands, grant.Issue))
		return
	}
	completing := position.roleEntry(role)
	serving, entry, notCurrent := position.claimServes(c, role, completing.Entry.Entry)
	at.entry = entry
	works := serving != 0 && intake.StepWorkerFence(grant.Issue, role, grant.Claim, position.stepClaim) == nil
	if serving != 0 && serving != issue.Generation {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_STALE_GENERATION", staleCompletion(grant.Issue, issue.Generation, serving, c.Pending))
		return
	}
	rating, refusal := planRatingOf(req)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if of == "" {
		of = stands
	}
	rec := completionRecordOf(req, position, role, of, works)
	if rec.writes {
		if refusal := reportInvalid(rec.body); refusal != nil {
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
			return
		}
	}
	if req.MergedPullRequest != nil {
		repeat := serving == 0 && stands == phase.Verifying
		if grant.Role != claim.RoleMerger || role != claim.RoleMerger || (!works && !repeat) || position.lingers ||
			of != phase.Merging || (stands != phase.Merging && stands != phase.Verifying) ||
			record.EntriesDiffer(entry, completing.Entry.Entry) {
			s.writeFailure(w, r, http.StatusConflict, "MERGE_REPORT_NOT_CURRENT", mergeReportNotCurrent)
			return
		}
		if works {
			complete, recorded := s.takeReportedMerge(w, r, position, req.Commit, *req.MergedPullRequest)
			if !recorded {
				return
			}
			if !complete {
				s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
				return
			}
		} else if !s.repeatsRecordedMerge(w, r, position, req.Commit, *req.MergedPullRequest) {
			return
		}
	}
	treeGeneration, pass := position.treeGeneration, position.pass
	received := "at commit " + req.Commit
	if rec.reported {
		received = fmt.Sprintf("with its %s report", rec.word)
		if req.Commit != "" {
			received += " at commit " + req.Commit
		}
	}
	who := completionWho(grant)
	var suffix string
	if req.ReturnTo != nil {
		suffix = fmt.Sprintf(":%d", *req.ReturnTo)
	}
	if len(req.FailedTasks) > 0 {
		suffix += failedTasksKey(req.FailedTasks)
	}
	keyAt := func(at int) string {
		counted := fmt.Sprint(at)
		if position.task != "" {
			counted = position.task + ":" + counted
		}
		return fmt.Sprintf("handoff:%s:%d:%d:%d:%s:%s:%s:%d:%s:%s", grant.Issue, treeGeneration, issue.Generation, serving, who, of, counted,
			entry, req.Commit, req.Verdict) + suffix
	}
	eventID := keyAt(pass)
	returnTo := 0
	if req.ReturnTo != nil {
		returnTo = *req.ReturnTo
	}
	// A completion of a testing step its task has left, where its row there holds the completion
	// that step took, may be that completion sent again after the move back it caused, and the move
	// back raised the task's pass, which is part of the key, so it is also read under its key at each
	// lower pass. Any other such completion is refused by the workflow core's judgment before a
	// record is written, since its left-phase rule takes only a report the step never took, and the
	// refusal spends the key, so that completion sent again is answered as already recorded
	// (answerKeyApplied). A completion at the step the task stands at keeps its own pass's key alone,
	// so a report the step takes again at the same commit is a fact of its own. The step a task of a
	// plan left is read by the task's place beside its phase: every step of a role the issue's plan
	// defines runs as the phase step, so a task sent back from one such step to an earlier one stands
	// in the phase the completion is of, at another place than the step the completion reports.
	reportedStep := record.TaskPlace{Kind: record.PlaceStep, Position: position.runStep()}
	stepLeft := of != stands || position.task != "" && reportedStep.Position != 0 && position.at != reportedStep
	leftTaken := rec.testing && stepLeft && position.roleRow(role).Completed()
	keys := []string{eventID}
	if leftTaken {
		for lower := pass - 1; lower >= 0; lower-- {
			keys = append(keys, keyAt(lower))
		}
	}
	applied, err := intake.Applied(r.Context(), s.pool, "api", keys)
	if err != nil {
		s.logRequestFailure(r, err, "api: read whether a completion is already applied", "issue", issue.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this completion was already received")
		return
	}
	applying := appliedCompletion{role: role, task: position.task, of: of, pass: pass, received: received,
		issue: grant.Issue, word: rec.word, reportedMerge: req.MergedPullRequest != nil}
	if applied[eventID] {
		s.answerKeyApplied(w, r, applying, rec, c.Session, eventID)
		return
	}
	for i, key := range keys[1:] {
		if applied[key] {
			s.completionAlreadyRecorded(w, r, role, position.task, of, pass-1-i, received)
			return
		}
	}
	if finished {
		refusal := finishedTaskCompletion(grant.Role, grant.Issue, position.task, position.taskState)
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if works && role != claim.RoleArchitect && position.runLeftLine(role) && position.completion != stands {
		if record.EntriesDiffer(entry, completing.Entry.Entry) && !issue.RunsAt(stands, role) {
			s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE", notRunningPhaseCompletion(role, stands, grant.Issue))
			return
		}
	}
	var proof *intake.AttestationRead
	githubUnread := false
	if works {
		var goesOn bool
		if proof, goesOn = s.readAttestation(w, r, position, req, role, entry); !goesOn {
			return
		}
		if role == claim.RoleImplementer && stands == phase.Implementing && !position.lingers && req.Report != "" {
			if goesOn, githubUnread = s.implementationPullRequest(w, r, position, req.Commit, eventID); !goesOn {
				return
			}
		}
	}
	fact := intake.HandoffComplete{Generation: issue.Generation, Serving: serving, ClaimHolds: notCurrent,
		OwnClaim: ownClaim(*issue, role, grant.Claim), Issue: grant.Issue, Role: role, Claim: grant.Claim, Task: position.task, Place: position.runStep(),
		Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit, GitHubUnread: githubUnread, Report: req.Report,
		PlanRating: rating, ReturnTo: returnTo, Entry: entry, FailedTasks: req.FailedTasks, AttestationRead: proof, Received: receivedAt}
	judged := rec.writes && s.completions != nil
	ctx := r.Context()
	if judged {
		ctx = s.readOnce(ctx, fact)
		judgment, err := s.applyThrough(ctx, "api", eventID, fact, workflowcore.Judge(s.completions, eventID))
		if err == nil && (judgment.Duplicate || judgment.Refusal != nil && judgment.Refusal.Code == workflowcore.AlreadyRecordedCode) {
			s.answerKeyApplied(w, r, applying, rec, c.Session, eventID)
			return
		}
		if !errors.Is(err, workflowcore.ErrTakes) {
			started = s.answerApplied(w, r, applying, judgment, err, dispatch.Handoff{})
			return
		}
	}
	if rec.writes {
		written, refusal := s.writeHandoffRecord(r, issue.Key, rec.word, c.Session, rec.body, eventID)
		if refusal != nil {
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
			return
		}
		wrote = written
		fact.HandoffRecord, fact.HandoffVersion, fact.Session = wrote.ID, wrote.Version, recordedSession(wrote, c.Session)
	}
	// Dispatch's answer to the write of a test record carries the check states serial it stored on
	// that record, so the serial exists only here, after every refusal of this route and the core's
	// judgment. It rides the fact beside the verdict as sent, which the core judges either way and
	// then holds off the testing step's row where the serial lets the check states decide, and the
	// answer to a completion the core takes says the verdict was not taken.
	if rec.testing && wrote.CheckStatesSerial != nil {
		fact.StatesSerial = wrote.CheckStatesSerial
		applying.notice = verdictNotTaken(issue.Key, wrote.ID, *wrote.CheckStatesSerial, req.Verdict)
	}
	var result intake.Result
	switch {
	case judged:
		result, err = s.applyThrough(ctx, "api", eventID, fact, workflowcore.Completion(s.completions, eventID))
	case s.completions != nil:
		result, err = s.apply(ctx, "api", eventID, fact, workflowcore.Completion(s.completions, eventID))
	default:
		result, err = s.apply(ctx, "api", eventID, fact)
	}
	started = s.answerApplied(w, r, applying, result, err, wrote)
	return
}

type appliedCompletion struct {
	role          claim.Role
	task          string
	of            phase.Phase
	pass          int
	received      string
	issue         string
	word          string
	reportedMerge bool
	notice        *CompletionNotice
}

func (s *server) answerApplied(w http.ResponseWriter, r *http.Request, c appliedCompletion, result intake.Result, err error, wrote dispatch.Handoff) []claim.Role {
	if err != nil {
		s.logRequestFailure(r, err, "api: apply a completion", "issue", c.issue, "role", c.role)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply handoff fact")
		return nil
	}
	if result.Duplicate || result.Refusal != nil && result.Refusal.Code == workflowcore.AlreadyRecordedCode {
		if c.reportedMerge {
			s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
			return nil
		}
		s.completionAlreadyRecorded(w, r, c.role, c.task, c.of, c.pass, c.received)
		return nil
	}
	if result.Refusal != nil {
		message := result.Refusal.Message
		if wrote.ID != "" {
			s.log.Warn("api: the workflow refused a completion after its handoff record was written", "issue", c.issue, "role", c.role,
				"handoffId", wrote.ID, "handoffVersion", wrote.Version, "code", result.Refusal.Code)
			message = fmt.Sprintf("%s. Dispatch holds this completion's report as %s handoff record %s, version %d: the daemon wrote it once the workflow "+
				"had judged that it takes this completion, and another change of %s since made the workflow refuse it, so the workflow did not take that record",
				strings.TrimRight(message, ". "), c.word, wrote.ID, wrote.Version, c.issue)
		}
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, message)
		return nil
	}
	if s.handoffCompleted != nil && !c.reportedMerge {
		s.handoffCompleted(c.issue, c.task)
	}
	s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{Notice: c.notice})
	return result.Started
}

func (s *server) answerKeyApplied(w http.ResponseWriter, r *http.Request, c appliedCompletion, rec completionRecord, session, eventID string) {
	if c.reportedMerge {
		s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
		return
	}
	if rec.writes {
		refused, err := s.spentOnRefusal(r.Context(), c.issue, eventID)
		if err != nil {
			s.logRequestFailure(r, err, "api: read whether the workflow core refused a completion", "issue", c.issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this completion was already received")
			return
		}
		if !refused {
			if _, refusal := s.writeHandoffRecord(r, c.issue, rec.word, session, rec.body, eventID); refusal != nil && refusal.Code == retryChangedCode {
				s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
				return
			}
		}
	}
	s.completionAlreadyRecorded(w, r, c.role, c.task, c.of, c.pass, c.received)
}

func (s *server) spentOnRefusal(ctx context.Context, issue, key string) (bool, error) {
	var refused bool
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refused, err = workflowcore.SpentOnRefusal(ctx, tx, issue, key)
		return err
	})
	return refused, err
}

const retryChangedCode = "HANDOFF_RETRY_CHANGED"

func recordedSession(recorded dispatch.Handoff, session string) string {
	if recorded.ID == "" {
		return ""
	}
	return session
}

func reportInvalid(report string) *intake.Refusal {
	stored := dispatch.StoredHandoffBody(report)
	if length := len(stored); length > dispatch.DispatchHandoffBodyMax {
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "HANDOFF_REPORT_INVALID", Message: fmt.Sprintf(
			"the report is %d bytes, over the %d-byte limit of a handoff: shorten it and complete again; nothing was recorded", length, dispatch.DispatchHandoffBodyMax)}
	}
	if !json.Valid([]byte(stored)) || !strings.HasPrefix(strings.TrimLeft(stored, " \t\n"), "{") {
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "HANDOFF_REPORT_INVALID", Message: "the report is not one JSON object: send the handoff as one JSON object written as text and complete again; nothing was recorded"}
	}
	return nil
}

// planTestingBody is the body of the test record the daemon writes for req, a completion of a step
// of the type testing of a role the issue's plan defines, which carries no report: one JSON object
// of the head the completion names, as a tester's report names it, and its verdict, both of which
// the completion's key holds. Dispatch compares every byte of a keyed write's body, and the
// summary is no more in it than in the tester's: a resend that only rewords the summary writes the
// same body, which Dispatch replays, as it replays the tester's report. The summary reaches the
// step's row through the fact, which tells it to the next step and to the architect.
func planTestingBody(req HandoffCompleteRequest) string {
	body, _ := json.Marshal(struct {
		Head    string `json:"head"`
		Verdict string `json:"verdict"`
	}{Head: req.Commit, Verdict: req.Verdict})
	return string(body)
}

// completionRecord is the handoff record a completion ends with, read once for every answer the
// route gives it: writes says the daemon writes one, word is the phase its record is written as,
// body is what that record holds, reported says that body is the report the completion carried,
// and testing says the record is a test record, whose check states serial can decide the step
// (verdictNotTaken). The write, the keys of a completion whose move sent its task back (leftTaken)
// and the write a replay under a spent key makes (answerKeyApplied) read this one value, so a step
// of the type testing of a role the issue's plan defines is answered as the tester's testing is.
type completionRecord struct {
	writes   bool
	testing  bool
	reported bool
	word     string
	body     string
}

// completionRecordOf is the record of req, the completion of role of the phase of, where the
// completing task stands at position and works says its claim works the run it is of. The role
// that writes the phase's handoff record (phase.Handoff) writes the report the completion carries.
// A role the issue's plan defines at a step of the type testing writes a test record too, so that
// the check states decide its step as they decide the tester's; that role sends no report (the
// core's HANDOFF_REPORT_UNEXPECTED), so the record's body is the completion's head and verdict
// (planTestingBody) and the fact carries no report. Every other completion writes no record.
func completionRecordOf(req HandoffCompleteRequest, position completionPosition, role claim.Role, of phase.Phase, works bool) completionRecord {
	word, writer, handoffPhase := phase.Handoff(of)
	reported := works && handoffPhase && writer == role && req.Report != ""
	rec := completionRecord{writes: reported, testing: reported && role == claim.RoleTester, reported: reported, word: word, body: req.Report}
	if works && claim.IsPlanRoleName(role) && of == phase.Step && position.testingStep() {
		rec.word, _, _ = phase.Handoff(phase.Testing)
		rec.writes, rec.testing, rec.body = true, true, planTestingBody(req)
	}
	return rec
}

func ownClaim(issue record.Issue, role claim.Role, token claim.Token) bool {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false
	}
	own, err := claim.NewToken(project, issue.Key, role)
	return err == nil && own == token
}

func handoffRecordKey(eventID string) string {
	sum := sha256.Sum256([]byte(eventID))
	return "legion-handoff-" + hex.EncodeToString(sum[:])
}

func (s *server) writeHandoffRecord(r *http.Request, issue, word, session, report, eventID string) (dispatch.Handoff, *intake.Refusal) {
	if s.dispatch == nil {
		return dispatch.Handoff{}, &intake.Refusal{Status: http.StatusInternalServerError, Code: "DISPATCH_UNAVAILABLE", Message: "Dispatch is unavailable"}
	}
	written, err := s.dispatch.WriteHandoff(r.Context(), dispatch.HandoffWrite{Issue: issue, Phase: word, Session: session, Body: report, Key: handoffRecordKey(eventID)})
	if err == nil {
		return storetext.Strings(written), nil
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Status == http.StatusUnprocessableEntity && refusal.Code == dispatch.IdempotencyKeyReused {
		return dispatch.Handoff{}, &intake.Refusal{Status: http.StatusConflict, Code: retryChangedCode, Message: fmt.Sprintf(
			"this completion of %s was sent before with another report, and Dispatch holds the %s handoff record of the first report under this completion's key: send this completion with the report it first carried; nothing was recorded",
			issue, word)}
	}
	s.logRequestFailure(r, err, "api: write the handoff record of a completion", "issue", issue, "phase", word)
	return dispatch.Handoff{}, &intake.Refusal{Status: http.StatusBadGateway, Code: "DISPATCH_WRITE_FAILED", Message: fmt.Sprintf(
		"Dispatch did not take the %s handoff record of %s (%v): send the same completion again; nothing was recorded", word, issue, err)}
}

func (s *server) completionAlreadyRecorded(w http.ResponseWriter, r *http.Request, role claim.Role, task string, of phase.Phase, pass int, received string) {
	phaseOf := string(of)
	if task != "" {
		phaseOf += " of task " + task
	}
	s.writeFailure(w, r, http.StatusConflict, "HANDOFF_ALREADY_RECORDED", fmt.Sprintf(
		"the %s completion of phase %s (pass %d through it) %s was already received; this call changed nothing",
		role, phaseOf, pass, received))
}

func completionWho(grant credential.Grant) string {
	who := string(grant.Role)
	if _, agent, ok := grant.Claim.Cut(); ok && string(agent) != string(grant.Role) {
		who += "@" + string(agent)
	}
	return who
}

func returnToRefusal(req HandoffCompleteRequest, failsAStep bool, what string) *intake.Refusal {
	switch {
	case req.ReturnTo == nil:
		return nil
	case *req.ReturnTo < 1:
		return intake.InvalidReturnTo(int64(*req.ReturnTo))
	case !failsAStep:
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "RETURN_TO_NEEDS_FAIL", Message: fmt.Sprintf(
			"%s names returnTo, and only the completion of a step that failed, with the verdict fail, names the step its task returns to: send it again without returnTo; nothing was recorded", what)}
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

func staleCompletion(issue string, current, serving uint64, pending *supervise.Delivery) string {
	stale := fmt.Sprintf("%s is on generation %d and this completion is generation %d's; nothing was recorded", issue, current, serving)
	if pending != nil && pending.Generation == current {
		return fmt.Sprintf("%s: your turn began before the daemon's generation-%d task (%s) reached this session. End this turn without completing; that task arrives as your next prompt, and the same handoff_complete in its turn is applied",
			stale, current, pending.ID)
	}
	return fmt.Sprintf("%s: the daemon has queued no task of generation %d for this claim, and may queue none (the new run's phase may be another claim's). End this turn without completing and tell the architect; if that task arrives, call the same handoff_complete in its turn", stale, current)
}

func (s *server) implementationPullRequest(w http.ResponseWriter, r *http.Request, position completionPosition, commit, eventID string) (goesOn, unread bool) {
	issue, branch, recorded := position.issue, position.branch, position.pullRequest
	ctx := githubrate.WithCaller(r.Context(), HandoffPullRequestCaller)
	applied, err := intake.Applied(ctx, s.pool, "api", []string{eventID})
	if err != nil {
		s.logRequestFailure(r, err, "api: read whether a completion is already applied", "issue", issue.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this completion was already received")
		return false, false
	}
	if applied[eventID] {
		return true, false
	}
	if s.tokens == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE", "GitHub token source is unavailable")
		return false, false
	}
	goesOnUnread := func(err error) (bool, bool) {
		attributes := []any{"issue", issue.Key, "repo", issue.GitHubRepo, "branch", branch, "error", err}
		var answer *githubrest.Answer
		if errors.As(err, &answer) {
			attributes = append(attributes, "status", answer.Status)
		}
		s.log.Warn("api: read the open pull request on a completing implementer's branch; the completion is applied unread, and the per-issue read records the pull request it finds", attributes...)
		return true, true
	}
	recordedRepo, err := ghrepo.Parse("the GitHub repository of "+issue.Key, issue.GitHubRepo)
	if err != nil {
		return goesOnUnread(err)
	}
	repository := s.serving(recordedRepo)
	lease, err := s.tokens.Token(ctx, appauth.Implement, repository.Owner())
	if err != nil {
		return goesOnUnread(fmt.Errorf("mint the implement App token for %s: %w", repository, err))
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repository)}
	var at intake.StreamPoint
	if s.streamPoint != nil {
		if at, err = s.streamPoint(ctx); err != nil {
			return goesOnUnread(fmt.Errorf("read the notification stream's position before the read of %s's open pull requests on %s: %w", repository, branch, err))
		}
	}
	pulls, err := github.OpenPullRequestsOn(ctx, repository.Owner(), branch)
	if err != nil {
		return goesOnUnread(err)
	}
	if len(pulls) == 0 {
		if record.LetsImplementationMove(recorded) && recorded.State != record.PullRequestOpen {
			return true, false
		}
		var message string
		if record.OnNextChange(*issue) && issue.Merge.Merged() {
			message = fmt.Sprintf("no open pull request on %s %s. Nothing was recorded. "+
				"For repository work, open a new pull request. Complete on that new pull request. "+
				"For a record change outside the repository, use independent results only if this change opened no pull request. "+
				"For that no-PR route, write your report to your architect as one Dispatch comment on this issue. "+
				"In that comment, name the exact changed record by its name or link. "+
				"Give the record's version in that comment. "+
				"Write the evidence itself in that comment. "+
				"The evidence is what changed, for a Dispatch document the `Content: sha256:` line that `dispatch doc-read --version <n>` prints, and what you observed in each check you ran. "+
				"A comment that only repeats this refusal is not the report. "+
				"A comment that only points to a handoff or another record for the evidence is not the report. "+
				"In that comment, ask your architect to have a checker that did not make the change, the issue's tester unless it made it, run each carried failed check the Verification document still holds on that record version and record each with `dispatch result` (the record version, surface, command, observation and negative control), with no `test` handoff and no completion, and then to confirm a standing pass for each in `dispatch results`. "+
				"A carried check that this record version removes from that document needs no result, and a person approves that version, since removing a check is a weaker check: at the read of the checks after that approval, the removed check holds the change no longer. "+
				"Send your architect the comment's link. "+
				"cybermonklabs/legion's docs/site/src/content/docs/legion/concepts.md, section \"A next change without a pull request\", gives the whole route. "+
				"Stop without an empty pull request or a completion claim. The previous merge does not authorize this completion.",
				issue.GitHubRepo, branch)
		} else {
			message = fmt.Sprintf("no open pull request on %s %s; nothing was recorded. Open the pull request and complete again.", issue.GitHubRepo, branch)
		}
		if recorded != nil && recorded.State == record.PullRequestClosed {
			message += fmt.Sprintf(" pull request #%d is closed; your architect was told and decides this issue's phase.", recorded.Number)
		}
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_PULL_REQUEST", message)
		return false, false
	}
	pull := taskPullRequest(pulls, issue.DefaultBranch)
	if pull.Head.SHA != commit {
		working := s.workingCopyArg(*issue, branch)
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_PULL_REQUEST", fmt.Sprintf(
			"the open pull request #%d on %s %s is at head %s, not at this completion's commit %s; nothing was recorded. "+
				"If %s holds %s, stand on it (`jj -R %s git fetch`, then, if it succeeds, `jj -R %s new %s`), and complete again with a report whose `head` is %s. "+
				"If %s is newer, GitHub did not move the pull request onto your push: carry it with an empty commit of your own (`jj -R %s new --no-edit --insert-after @- -m '%s: carry the pull request to the pushed commit'`), push it, and complete there with a report whose `head` is that new `@-`.",
			pull.Number, issue.GitHubRepo, branch, pull.Head.SHA, commit, pull.Head.SHA, commit, working, working, jjrevset.OneOriginShell(branch), pull.Head.SHA, commit, working, issue.Key))
		return false, false
	}
	if recorded != nil && recorded.State == record.PullRequestOpen && recorded.Number == pull.Number {
		return s.recordOtherPullRequests(ctx, w, r, issue, branch, pulls, pull.Number, at), false
	}
	fact, read := intake.OpenedRead(issue.Project, issue.GitHubRepo, branch, pull, issue.Generation, recorded)
	fact.StreamAt = at
	if _, err := s.apply(ctx, "github", read, fact); err != nil {
		s.logRequestFailure(r, err, "api: apply the open pull request a completing implementer's branch shows", "issue", issue.Key, "pullRequest", pull.Number)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", openedApplyFailure(err, "could not apply the open pull request read from GitHub", "this completion changed nothing"))
		return false, false
	}
	return s.recordOtherPullRequests(ctx, w, r, issue, branch, pulls, pull.Number, at), false
}

func taskPullRequest(pulls []githubrest.PullRequest, base string) githubrest.PullRequest {
	first, onBase := 0, -1
	for at, pull := range pulls {
		if pull.Number < pulls[first].Number {
			first = at
		}
		if base != "" && pull.Base.Ref == base && (onBase < 0 || pull.Number < pulls[onBase].Number) {
			onBase = at
		}
	}
	if onBase >= 0 {
		return pulls[onBase]
	}
	return pulls[first]
}

func (s *server) recordOtherPullRequests(ctx context.Context, w http.ResponseWriter, r *http.Request, issue *record.Issue, branch string, pulls []githubrest.PullRequest, own int,
	at intake.StreamPoint) bool {
	if len(pulls) < 2 {
		return true
	}
	var unrecorded []githubrest.PullRequest
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		for _, pull := range pulls {
			if pull.Number == own {
				continue
			}
			row, err := ghrepo.Under(s.renames, issue.GitHubRepo, func(name string) (*record.PullRequest, error) {
				return s.records.PullRequestRowByNumber(ctx, tx, name, pull.Number)
			})
			if err != nil {
				return err
			}
			if row == nil {
				unrecorded = append(unrecorded, pull)
			}
		}
		return nil
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read which open pull requests on a completing implementer's branch the record holds", "issue", issue.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read which open pull requests on this branch are recorded; the completion was not applied")
		return false
	}
	for _, other := range unrecorded {
		_, read := intake.OpenedRead(issue.Project, issue.GitHubRepo, branch, other, issue.Generation, nil)
		opened := intake.OpenedOn(issue.GitHubRepo, branch, other)
		opened.StreamAt = at
		if _, err := s.apply(ctx, "github", read, opened); err != nil {
			s.logRequestFailure(r, err, "api: apply an open pull request a completing implementer's branch shows beside the task's own", "issue", issue.Key, "pullRequest", other.Number)
			s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", openedApplyFailure(err,
				fmt.Sprintf("could not apply the open pull request #%d read from GitHub", other.Number), "the completion was not applied"))
			return false
		}
	}
	return true
}

func openedApplyFailure(err error, failed, outcome string) string {
	var held *intake.KeptReviewHold
	if errors.As(err, &held) {
		return fmt.Sprintf("%s: %v. The review stays kept; %s. Complete again once GitHub answers the review's read.", failed, held, outcome)
	}
	return failed + "; " + outcome
}

const HandoffPullRequestCaller = "handoff_pull_request"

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
		why := fmt.Sprintf("a %s report closes the check", req.Verdict)
		if req.Verdict == "pending" {
			why = fmt.Sprintf("look %d is the check's last, after which it closes as not run", check.Looks)
		}
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED", fmt.Sprintf(
			"this report names wakeAt and no look follows it: %s; send it again without a time, and nothing was recorded", why))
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
	result, err := s.apply(r.Context(), "api", fmt.Sprintf("retro-after-close:%s:%d", grant.Issue, run), intake.RetroReport{Issue: grant.Issue,
		Claim: grant.Claim, Generation: run, PlanRating: rating})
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
	if retro != nil && retro.Generation == run {
		endedBy = retro.EndedBy
	}
	task, err := store.ReadOnly(r.Context(), s.pool, "read the task of the retro of "+grant.Issue,
		func(ctx context.Context, tx pgx.Tx) (string, error) {
			return record.RetroTaskOf(ctx, tx, grant.Issue, run)
		})
	readErr := ""
	if err != nil {
		readErr = err.Error()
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

func notRunningPhaseCompletion(role claim.Role, p phase.Phase, issue string) string {
	return fmt.Sprintf("the %s does not run phase %s of %s; this completion changed nothing", role, p, issue)
}

func (p completionPosition) runLeftLine(role claim.Role) bool {
	if !p.ran || p.task == "" || p.plan == nil {
		return false
	}
	switch p.run.Ref.Kind() {
	case record.PlaceStep:
		return record.PlaceRoleAt(p.steps, record.TaskPlace{Kind: record.PlaceStep, Position: p.run.Ref.Position()}) != role
	case record.PlaceMerge:
		return !p.merges
	}
	return false
}

func agentRole(agent claim.Token) string {
	if _, name, ok := agent.Cut(); ok {
		return string(name)
	}
	return string(agent)
}
