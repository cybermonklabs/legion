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

// HandoffCompleteRequest completes a phase, reports a production check's look when
// CheckOpenedAt names that check, or reports a retro Legion runs as a task of no phase, after an
// issue's close or beside its merge, when the caller's claim serves that retro (answerCompletion).
// No state makes a call a check report: only CheckOpenedAt does. A phase with a handoff
// (planning, implementing, testing, reviewing; phase.Handoff) ends with a handoff record on the
// Dispatch issue, and its completion by the role that writes it carries that handoff as Report,
// one JSON object as text of at most dispatch.DispatchHandoffBodyMax bytes: the daemon writes the
// record itself under the session the claim registered, keyed by the completion, before it applies
// the fact (writeHandoffRecord), so one call finishes the step. Commit is the commit the
// completion is of: for the planner, the implementer's implementing round, the tester and the
// reviewer the head their report names, the commit their work was done against, which the `legion`
// tool reads out of the report and, for the implementer, holds to be its pushed @- on its task's
// branch at origin (legion/<issue>@origin for the task that holds the issue's own branch); the
// commit the implementer stands on for retro; and the commit the merger's own completion stands
// on. The entry fence reads it against the head the record holds (intake.BehindEntryClause). The
// implementer's completion of implementing is also held to an open pull request on its branch at
// its commit, or a merged one recorded (implementationPullRequest: HANDOFF_NO_PULL_REQUEST). If
// the task's base is a need's branch or its join branch, the open pull request must be against
// that base (HANDOFF_PULL_REQUEST_BASE). A check report carries no commit and no report (nothing
// was pushed or written) and a Verdict of pass, pending or fail; a tester's completion a Verdict
// of pass or fail.
// WakeAt is the check report's alone: on a pending it is when the checking agent asks to be woken
// for its next look, which no other verdict and no phase completion carries (checkReport). It is a
// pointer so that a report naming no time is told from one naming a time at all: with the field
// left out it decodes to nil, and a pending of it is refused (CHECK_WAKE_REQUIRED). A time on the
// wire is a named time whatever it reads — `"0001-01-01T00:00:00Z"` decodes to a non-nil pointer
// and passes that refusal — and the workflow moves a time already past out to the wake floor, a
// minute from now (workflow.CheckWakeFloor), so such a report starts the next look a minute on.
// PlanRating and PlanReason are the rating of the plan the issue ran, which the completion that
// ends the retro carries and no other completion does (PlanRatingContract). Both are pointers for
// the reason WakeAt is: a completion naming no rating is told from one naming 0, which is refused
// as outside 1 to 5, and a completion naming no reason from one naming "", which with a rating is
// refused as blank, so a completion that names either member with a value is held to the rule of
// the rating.
// A member written null reads as left out, since encoding/json decodes null into a pointer as nil;
// the contract's LegionHandoffCompleteRequest, which the plugins' daemon client
// (packages/pi-shared/src/daemon-client.ts) parses each completion with, refuses null, so no
// plugin sends one. ReturnTo is the step of the issue's running task that a failed
// step names as the one its task returns to, by its place in the task, 1 for its first: only
// the completion of a tester or of a role of the deployment or of the issue's plan with the
// verdict fail names one (returnToRefusal), and it is a pointer for
// the reason PlanRating is, so a completion naming 0 is refused rather than read as naming none.
// Which step it may name is the workflow's to judge against the task's steps (RETURN_REFUSED).
type HandoffCompleteRequest struct {
	GrantID string `json:"grantId"`
	Summary string `json:"summary"`
	Verdict string `json:"verdict"`
	Commit  string `json:"commit,omitempty"`
	// Report is the step's handoff report, which the daemon writes as the record of the phase's
	// handoff (answerCompletion, reportRefusal): required on the completion of a phase with a
	// handoff by the role that writes it, and refused on every other completion, on a check report
	// and on a retro's report.
	Report string `json:"report,omitempty"`
	// HandoffID and HandoffVersion are read only so that the body of a plugin from before
	// oneCallCompletionContract is refused with a sentence of its own rather than as an unknown
	// member: such a plugin names a record its worker wrote, and the daemon writes the record now
	// (handoffRecordRetired). Each is a pointer so that a body naming either is refused whatever
	// value it names, "" and 0 among them, as the field's row in AcceptedByName says; a member
	// written null reads as left out, as every pointer member of this request does.
	HandoffID      *string    `json:"handoffId,omitempty"`
	HandoffVersion *int       `json:"handoffVersion,omitempty"`
	WakeAt         *time.Time `json:"wakeAt,omitempty"`
	CheckOpenedAt  *time.Time `json:"checkOpenedAt,omitempty"`
	// LookID is the check report's alone: the secret id of the look the report is of
	// (record.ProductionCheck.LookID), which only that look's task gives the checking role, as
	// look_id. The route takes the report's look from it and never from the turn the claim is in:
	// a report whose id is not the current look's records nothing (checkReport), and a phase
	// completion that gives one is refused (CHECK_LOOK_ID_UNEXPECTED).
	LookID     string  `json:"lookId,omitempty"`
	PlanRating *int    `json:"planRating,omitempty"`
	PlanReason *string `json:"planReason,omitempty"`
	ReturnTo   *int    `json:"returnTo,omitempty"`
	// FailedTasks identifies each failed implementation input of an attesting step.
	FailedTasks []string `json:"failedTasks,omitempty"`
	// Ready is read only so that the body of a plugin below contract 86 is read: such a plugin
	// sends `ready` on every call, and readBody refuses a member no field names. What each value
	// means is the sentence of the field's row in requests.go's AcceptedByName.
	Ready *bool `json:"ready,omitempty"`
}

// readyRetired is the refusal of a completion that sends `ready: true`. Accepting it would change
// what the call means: at 85 it armed the daemon's merge, and on this daemon nothing would merge.
const readyRetired = "this completion sends ready: true, which at contract 85 and below armed the daemon's merge of the pull request. " +
	"No daemon at contract 86 or later acts on READY: the merger merges the pull request itself, and the daemon closes " +
	"the issue when it reads that merge. Nothing was recorded. Merge the pull request, then complete again without ready"

// handoffRecordRetired is the refusal of a completion that names handoffId or handoffVersion, the
// record a worker wrote with `dispatch handoff-write` before oneCallCompletionContract. Accepting
// it would change what the call means: the daemon would apply a completion whose report it never
// wrote, so it is refused rather than ignored.
const handoffRecordRetired = "this completion names handoffId or handoffVersion, a handoff record the worker wrote itself. " +
	"The daemon writes that record now, from the report the completion carries. Nothing was recorded. " +
	"Complete again with report, the handoff as one JSON object, and without handoffId and handoffVersion"

// HandoffCompleteResponse confirms that the completion fact committed. It carries nothing: the
// daemon merges nothing and reads no head, so no completion has anything to answer with.
type HandoffCompleteResponse struct{}

// handoffComplete is the completion route: it answers the call (answerCompletion) and writes one
// line in the daemon's log for that answer, `api: handoff completion answered`, naming the issue,
// the role and the claim of the grant the call redeemed (empty for a call refused before it
// redeemed one), as `handoffId` and `handoffVersion` the handoff record the daemon wrote for it
// (empty and 0 where it wrote none), the key the line has always named the completion's record by,
// so a reader of the log reads lines of every release alike, and the commit the call named, the
// status and the refusal code it was answered with, took from arrival to answer, and each
// next-step worker it queued (started), joined by `+` (startedWord).
// Every return of answerCompletion writes its answer through the one
// completionAnswer, so every answer is one line and one call is one line: a client's retry is a
// line of its own, which is how a reader of the log counts the requests one tool call made. The
// status is the first one the answer's WriteHeader named, or net/http's 200 when it named none.
// The code is the one writeFailure, which writes every coded refusal of this route, tells the
// writer as it writes the refusal (refusalNoter); it is "" for a success and for a refusal that
// carries none, an undecodable body's (refuseBadBody). Nothing reads the answer's body back.
func (s *server) handoffComplete(w http.ResponseWriter, r *http.Request) {
	began := time.Now()
	answer := &completionAnswer{ResponseWriter: w}
	grant, req, started, recorded := s.answerCompletion(answer, r)
	s.log.Info("api: handoff completion answered", "issue", grant.Issue, "role", grant.Role, "claim", grant.Claim,
		"handoffId", recorded.ID, "handoffVersion", recorded.Version, "commit", req.Commit,
		"status", answer.answered(), "code", answer.code, "took", time.Since(began), "started", startedWord(started))
}

// startedWord is the roles a completion started (intake.Result.Started) as the completion line
// names them: joined by plan.JoinMark, `tester+reviewer` where a join started two, one role where
// the completion started one, and "" where it started none.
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

// completionAnswer is the writer answerCompletion answers through: it keeps the first status
// written and the code writeFailure tells it of the refusal it writes (noteRefusal), which the
// route's line names. It has no Write of its own, so the body goes to the wrapped writer as
// writeAnswerFrom wrote it, under the Content-Type writeAnswerFrom set.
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

// noteRefusal is writeFailure telling the answer the code (Failure.Code) of the refusal it writes.
func (a *completionAnswer) noteRefusal(code string) {
	a.code = code
}

// answered is the status the answer went out with: the first WriteHeader named, and
// http.StatusOK, which net/http sends, when none was named.
func (a *completionAnswer) answered() int {
	if a.status == 0 {
		return http.StatusOK
	}
	return a.status
}

// answerCompletion records a phase completion, a check report when CheckOpenedAt is present, or
// the report of a retro Legion runs as a task of no phase (retroReport): the retro after an
// issue's close, or the retro beside the merge. The grant and issue are read first. On the check
// path, the named open check, its role and the look id are held before any fact is applied
// (checkReport): the report's look is the look its id names, and nothing of the claim — what it
// serves, what it holds, whether a turn confirmed it — decides it. A completion that names no
// check and gives a look id, which only a check report gives, is refused
// (CHECK_LOOK_ID_UNEXPECTED). A completion that names no check is the retro's report when the
// caller's own live assignment is the task of that retro (supervise.Claim.ServingRetro, or the
// retro's own turn that was running at the close: servedRetroRun), since no field of the request
// names that retro, unless it carries no rating once the record holds that retro's own report
// (retroReportRecorded); otherwise it is a phase completion. On the phase path, the claim
// supplies the run and entry, never the meaning of the call. The phase completion is held to its
// commit, report, role's verdict and entry (intake.EntryFence); the engine takes a late
// report only where this run's role actually started its step (workflow's ranUnreported). A
// completion that names no check from a claim that serves a look of an issue in verifying is the
// look's report without its check: CHECK_LOOK_NOT_SERVED, before any fact, whatever commit it
// carries, since only the checking role's claim serves a look and a merger's owed completion
// serves none. A completion of a done issue, which runs no phase, that names no check and is no
// retro's report is none of the three: CHECK_LOOK_NOT_SERVED, naming whose report the issue
// takes (doneNotServed).
func (s *server) answerCompletion(w http.ResponseWriter, r *http.Request) (grant credential.Grant, req HandoffCompleteRequest, started []claim.Role, wrote dispatch.Handoff) {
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
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	_, running := s.supervisor.Machine(grant.Claim)
	if !running {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_CLAIM", "the daemon supervises no claim for this grant")
		return
	}
	// c is the stored claim of grant.Claim, which handoffPosition reads through its transaction
	// only where no check is named. The check route returns below before any read of c.
	var c supervise.Claim
	position, err := s.handoffPosition(r.Context(), grant.Issue, grant.Role, grant.Claim, req.CheckOpenedAt, &c)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	issue := position.issue
	if issue == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return
	}
	// Only the request field chooses the check route. A check report reads nothing of the claim:
	// its look id names its look (checkReport).
	if req.CheckOpenedAt != nil {
		if len(req.FailedTasks) > 0 {
			s.writeFailure(w, r, http.StatusBadRequest, "FAILED_TASKS_UNEXPECTED", "a production check reports no failed implementation inputs; nothing was recorded")
			return
		}
		s.checkReport(w, r, grant, position.issue, position.check, position.newestOpenCheck, req)
		return
	}
	// A look id is a check report's alone, as a wake is (CHECK_WAKE_UNEXPECTED, below): it names
	// the look a report is of, and a phase completion reports on no look. It is refused before the
	// done issue's refusal, so a done issue's completion that gives a look id and no checkOpenedAt
	// is answered with this code, and before any fact, so nothing is recorded and the same call
	// without the field, or a check report that names its check, is taken. The answer holds no
	// look id: it never echoes the one the call gave.
	if req.LookID != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_LOOK_ID_UNEXPECTED", fmt.Sprintf(
			"This completion of %s gives lookId and no checkOpenedAt. Only the report of a production check's look gives a look id, and that report also gives checkOpenedAt. Nothing was recorded. %s A phase completion gives neither.",
			grant.Issue, intake.LookIDRule))
		return
	}
	// One snapshot supplies the stored claim, the served retro, the phase this completion is of,
	// and the run and entry of a phase completion: two reads could straddle a delivery's
	// confirmation. The retro the claim serves chooses the retro's route (the doc above), but for a
	// completion that carries no rating, by the test planRatingOf and checkReport read, once that
	// retro's report is recorded. The phase is the phase of the stored run the claim runs, or last
	// ran, at the issue's generation, else for an architect claim the phase its task stands in
	// (selectCompletion), the phase the claimed record serves as completionPhase; the retro never
	// overrides it, and a retro served with no phase selected still takes the retro's route.
	of, run := selectCompletion(position, &c, grant.Claim)
	unratedAfterReport := run > 0 && req.PlanRating == nil && req.PlanReason == nil && retroReportRecorded(position.retro, run)
	if run > 0 && !unratedAfterReport {
		s.retroReport(w, r, grant, *issue, position.retro, run, req)
		return
	}
	// Only the checking role's claim serves a look, and a merger serves none, so in verifying a
	// served look's completion that names no check is that look's report without its check.
	if issue.Phase == phase.Verifying && c.ServingCheck().Look > 0 {
		s.writeFailure(w, r, http.StatusConflict, "CHECK_LOOK_NOT_SERVED", fmt.Sprintf(
			"This claim serves a look of %s's production check. A report on that look must name its check with checkOpenedAt (check_opened_at in the tool). Nothing was recorded.",
			grant.Issue))
		return
	}
	// A done issue runs no phase, so a completion that names no check and is no retro's report is
	// none of the three, and the cause is named here rather than left to the phase path below,
	// which would refuse an implementer's or a merger's completion that carries no commit for that
	// field (MISSING_FIELD) rather than for its cause. A late implementer or merger turn after the
	// close lands here, the turn of another phase the retro's agent was in at the close among them
	// (its retro's task follows that turn), an architect's on a done root does, a look's report
	// that left out checkOpenedAt does, and so does the retro's agent's completion with no rating
	// once its retro's report is recorded. Nothing of this call is recorded either way, so the
	// answer is the whole of it, and it says who reports here and who has nothing to
	// (doneNotServed). It reads the issue's own record (completionPosition.issue), never where
	// the completing task stands: a done task of an issue that runs its other tasks is refused
	// below.
	if issue.Phase == phase.Done {
		s.writeFailure(w, r, http.StatusConflict, "CHECK_LOOK_NOT_SERVED", doneNotServed(grant.Issue, position.newestOpenCheck, position.retro, unratedAfterReport))
		return
	}
	// A completion of an issue with plan rows is of one task of its plan (handoffPosition's
	// completingTask: the task of the claim's open run at the issue's generation, else of its latest
	// run there, record.Store.RunOfClaim, else the task that merges), and it stands where that task
	// stands from here on (completionPosition.phase). A completion of no task of the plan completes
	// no phase of it, and nothing is recorded; its refusal says so (intake.NoStepOfPlan), since the
	// phase the issue stands in may be the role's.
	if position.noStep {
		refusal := intake.NoStepOfPlan(grant.Role, grant.Issue)
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	stands := position.phase
	// A task of a plan of several tasks that is done, or that left the workflow, stands in done
	// (record.StandingOfTask) while its issue runs its other tasks: no phase of it is open, so a
	// completion of it, a late report of its last step among them, completes nothing, and it is
	// refused naming the task before anything is recorded (finishedTaskCompletion). An issue of one
	// task stands where it stands itself, which the refusal above has read.
	if stands == phase.Done {
		refusal := finishedTaskCompletion(grant.Role, grant.Issue, position.task, position.taskState)
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	// The stored run's role chooses the report rules, since a keyed claim can run another role's
	// step. A role of the deployment or the issue's plan reports a commit and pass or fail and
	// writes no handoff record; its type gives a built-in role's rules to no claim.
	role := position.stepRole(grant.Role)
	deploymentRole := claim.IsDeploymentRole(role)
	if (role == claim.RoleImplementer || role == claim.RoleMerger || deploymentRole) && !s.requireFailureFields(w, r, field{"commit", req.Commit}) {
		return
	}
	if role == claim.RoleTester && req.Verdict != "pass" && req.Verdict != "fail" {
		s.writeFailure(w, r, http.StatusBadRequest, "TESTER_VERDICT_REQUIRED", "tester verdict must be pass or fail")
		return
	}
	if deploymentRole && req.Verdict != "pass" && req.Verdict != "fail" {
		s.writeFailure(w, r, http.StatusBadRequest, "STEP_VERDICT_REQUIRED", fmt.Sprintf("a step of the role %s reports the verdict pass or fail; nothing was recorded", role))
		return
	}
	if role != claim.RoleTester && !deploymentRole && req.Verdict != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN", "only a tester, a role of the deployment or a role of the issue's plan reports a verdict")
		return
	}
	// The step a failed step's task returns to is named by a fail alone, the tester's or a role of
	// the deployment's or of the issue's plan's (returnToRefusal), refused here on every other
	// completion before anything is read or recorded.
	if refusal := returnToRefusal(req, req.Verdict == "fail", fmt.Sprintf("this completion of phase %s of %s", stands, grant.Issue)); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	// A wake is a production check's pending report alone: it names when that check's next look is
	// due, and a phase ends with no look to follow it. The contract says so for every client
	// (contracts' LegionHandoffCompleteRequest), so the daemon holds a phase completion to it
	// rather than dropping the field unread. Written before the fact is applied, as every refusal
	// of this route is, so nothing is recorded and the same completion without a time is applied.
	if req.WakeAt != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED", fmt.Sprintf(
			"this completion of phase %s of %s names wakeAt, which belongs to the pending report of a production check's look and to nothing else; send it again without a time, and nothing was recorded",
			stands, grant.Issue))
		return
	}
	// The run and the phase entry this completion is of are what the claim serves, or, for a claim
	// that has retired no run and holds the issue's own current task unconfirmed, that task's
	// (claimServes), at the phase the task stands at, for the role of the run the claim works
	// (role). For a merger's completion in verifying, that task may also be the merging task of
	// the entry the merger's run stands on, whose merge moved the task on before the completion
	// came, so the function reads the entry of the completing role's run (completing, roleEntry,
	// which the entry fence below reads too). A completion the function attributes to no run is
	// refused here, with the reason it gives for the task the claim holds (noRunCompletion). The
	// owed route reads the same function (owedBy), so it never tells a claim it owes a completion
	// this route refuses for its run or its entry.
	//
	// A merger's completion that function attributes to no run can be one the workflow already
	// accepted: once the task has left merging, the claim's next send drops the merging task the
	// completion was taken from (supervise's dropPhaseLeft), so the same completion sent again
	// finds a claim that holds no task. Such a retry is answered HANDOFF_ALREADY_RECORDED only
	// where the record shows positive evidence that the workflow accepted this completion, this
	// claim's at this commit, in verifying of the issue's current generation
	// (recordedMergerCompletion): its receipt, or its row's completion time after the issue's
	// newest entry into verifying. It takes that completion's run and entry (recovered), applies
	// no fact and admits nothing. A retry of a completion whose receipt is of an earlier
	// generation, which the issue has advanced past, is refused naming both generations
	// (recordedEarlier). Every other retry keeps the refusal of no run, a completion accepted in
	// merging before the merge and one the workflow refused among them.
	completing := position.roleEntry(role)
	reportRow := position.roleRow(role)
	serving, entry, notCurrent := position.claimServes(c, role, completing.Entry.Entry)
	recovered := false
	if serving == 0 && role == claim.RoleMerger {
		recorded, recordedEntry, err := s.recordedMergerCompletion(r.Context(), *issue, stands, grant.Claim, req.Commit,
			reportRow, completing.Entry.Entry)
		if err != nil {
			s.logRequestFailure(r, err, "api: read the merger's recorded completion", "issue", grant.Issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the merger's recorded completion of the issue")
			return
		}
		switch {
		case recorded == 0:
		case recorded < issue.Generation:
			s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_RUN", recordedEarlier(grant.Issue, recorded, issue.Generation))
			return
		case recorded == issue.Generation && stands == phase.Verifying:
			serving, entry, recovered = recorded, recordedEntry, true
		}
	}
	if serving == 0 {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_RUN", noRunCompletion(grant.Issue, issue.Generation, stands, notCurrent))
		return
	}
	// A completion of a run that is over is refused here, before the fact is applied, so nothing is
	// recorded under its key: a refusal the workflow committed would be stored as processed, and the
	// worker's retry at the same commit would be answered HANDOFF_ALREADY_RECORDED, "received", while
	// the phase waits. The worker's turn began before the current run's task reached it; that task
	// arrives as its next prompt, and the same completion in its turn is applied.
	if serving != issue.Generation {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_STALE_GENERATION", staleCompletion(grant.Issue, issue.Generation, serving, c.Pending))
		return
	}
	// Refuse another worker before recording any pull request read.
	if refusal := intake.StepWorkerFence(grant.Issue, role, grant.Claim, position.stepClaim); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	// The entry fence holds the completion to the phase entry its claim serves (intake.EntryFence),
	// on this route's read, before the fact's lock: the refusal here is the early one, and the
	// workflow judges the same rule again on the run its own transaction reads. The entry the role
	// stands on is its run's, the run of its step where the task stands (roleEntry, completing). A
	// completion of an entry behind it also queues the task of that entry to the claim, in a
	// transaction of its own under the fact lock (sendStaleEntry), so the worker the refusal tells
	// to end its turn waits on no sweep for that task.
	if refusal := intake.EntryFence(*issue, stands, role, entry, completing.Entry.Entry, completing.Entry.MovedBack, req.Commit, position.pullRequest, c.Pending); refusal != nil {
		if refusal.Code == intake.StaleEntryCode && entry < completing.Entry.Entry && !s.sendStaleEntry(w, r, intake.HandoffComplete{
			Generation: serving, Issue: grant.Issue, Role: role, Claim: grant.Claim, Task: position.task, Entry: entry}) {
			return
		}
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	// The rating of the plan is held here to its form alone (planRatingOf), which no state of the
	// issue changes; which completion ends the retro, and so carries a rating or must, is the
	// workflow's to judge where it ends the retro, on the issue its transaction reads under the
	// fact's lock (PlanRatingContract). It is read past the fences above, which decide whether
	// this completion is the turn's own work at all, and before the report is written to Dispatch
	// and the pull request read, so a rating of the wrong form costs no write and no read.
	rating, refusal := planRatingOf(req)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	// of, the phase this completion is of, is the phase of the stored run its claim runs, or last
	// ran, at the issue's generation (selectCompletion, record.Run.Phase, read with the position):
	// the phase of that run's place on its task's line, which the workflow reads too (workflow's
	// reportedRun). An architect claim that runs no run there, the architect's at admitted among
	// them, completes the phase its task stands in. selectCompletion names no phase for any other
	// claim that runs no run with a known phase, and the claimed record serves it none, so the
	// `legion` tool refuses that completion unsent; a plugin before the completion-phase entry can
	// still send one. The workflow judges such a completion against the phase its task stands in
	// (reportedRun's own reading of a claim with no run), so this route holds its report to that
	// phase as well. The report of a phase with a handoff is required from the role that writes it
	// where that phase is the one the task stands in, or the one whose step the claim runs as a
	// step of a join (runsJoinedAt), so the role reports when its own phase runs, a joined step's
	// included, and a reviewer in tester+reviewer completes reviewing with its report while its
	// task stands in testing; and it is taken from it for a phase the run's task has left. A
	// completion of a left phase that carries none is the engine's to decide (workflow's
	// leftItsPhase), which answers HANDOFF_NOT_CURRENT_PHASE when the role's completion of that
	// phase already stands or no role works the issue's phase, and HANDOFF_REPORT_REQUIRED
	// otherwise. Every other completion carrying a report is refused (reportRefusal).
	if of == "" {
		of = stands
	}
	word, writer, handoffPhase := phase.Handoff(of)
	writes := handoffPhase && writer == role
	required := writes && (of == stands || runsJoinedAt(position, role))
	if refusal := reportRefusal(req.Report, writes, required, fmt.Sprintf("phase %s of %s", of, grant.Issue), word); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	// A report that passed reportRefusal is of a phase whose record this role writes.
	recordBacked := req.Report != ""
	treeGeneration, pass := position.treeGeneration, position.pass
	// One phase's completion is identified by the phase it is of (of: the phase of the run its claim
	// runs or last ran, else the phase its task stands in), the issue's generation and the pass
	// through that phase, with the role, the entry its claim serves and what it reported: the
	// commit and the verdict. A retried call for the same phase is the same fact, also once the
	// completion moved the issue on and its answer was lost: the retry is of the same phase, so it
	// is answered as already received, and its record is written again under the same key, which
	// Dispatch replays rather than writing a second; the next phase's
	// completion at the same commit (the implementer's retro, standing on its implementing pass's
	// last push) is a different one, since the phase and the role are in the key; and so is a
	// second report of the same phase naming another verdict — the tester's corrected pass or fail —
	// or another commit, since a refusal the workflow commits is recorded as processed, and a
	// corrected report must not be answered as that refusal's duplicate. The summary and the report
	// are left out on purpose: a call that only rewords the summary is the same completion, and the
	// first one is what the workflow took; a call that sends another report under the same key is
	// that completion sent again changed, which Dispatch refuses under the record's key
	// (HANDOFF_RETRY_CHANGED). The position is read before the fact's own transaction: should the
	// issue move in between, the engine re-reads it there and refuses a completion whose role no
	// longer owns the phase, or whose run is no longer the issue's (workflow's
	// HANDOFF_STALE_GENERATION guard).
	//
	// The run the completion is attributed to is part of the key for that guard's sake: a completion
	// the route let through and the engine then refused as stale is recorded under it, and without
	// the run it would take the key of the new run's completion of the same phase with the same
	// report, which would be answered ALREADY_RECORDED and never reach the workflow. With it, that
	// recorded refusal blocks no later call: its key carries the issue generation this route read,
	// the one the issue has since left, so a retry is refused here (recording nothing) and the new
	// run's completion carries the new issue generation and serving run, another key. The tree's
	// generation is part of it for the same reason: re-admission starts a new generation of the tree
	// by bumping only the root's, and restarts a child's worker in the phase it stood in, so a
	// child's completion refused before (while the tree lingered, or while the old gate was closed)
	// would otherwise take the new generation's key. The entry is part of it so that a phase entered
	// again at the same commit takes a key of its own.
	//
	// For an issue with plan rows the pass is the completing task's (completionPosition), and the
	// task is in the key before it, so a new task at pass 0 takes no key an earlier task of the
	// issue used, and two tasks' completions of one role and one pass take two keys.
	//
	// The step a fail names its task's return to (returnTo) ends the key when the completion
	// names one, for the reason the verdict is in it: the workflow commits its refusal of a step it
	// may not name (RETURN_REFUSED) as processed, so the same fail naming another step must be a
	// fact of its own. A completion naming none keeps the key it had before returnTo existed.
	//
	// Who completed is in the key by its role, and by its claim's agent where that is not the role
	// (completionWho): two claims of one issue can hold one role (a second agent of the role runs its
	// step on its own numbered claim, record.PlaceAgents), and the same
	// report from each is a fact of its own, so the workflow's refusal of the one recorded under the
	// key (HANDOFF_NOT_THE_STEPS_WORKER) never answers the other's completion as its duplicate. A
	// role's own claim keeps the key it had.
	received := "at commit " + req.Commit
	if recordBacked {
		received = fmt.Sprintf("with its %s report", word)
		if req.Commit != "" {
			received += " at commit " + req.Commit
		}
	}
	counted := fmt.Sprint(pass)
	if position.task != "" {
		counted = position.task + ":" + counted
	}
	eventID := fmt.Sprintf("handoff:%s:%d:%d:%d:%s:%s:%s:%d:%s:%s", grant.Issue, treeGeneration, issue.Generation, serving, completionWho(grant), of, counted,
		entry, req.Commit, req.Verdict)
	returnTo := 0
	if req.ReturnTo != nil {
		returnTo = *req.ReturnTo
		eventID += fmt.Sprintf(":%d", returnTo)
	}
	if len(req.FailedTasks) > 0 {
		eventID += failedTasksKey(req.FailedTasks)
	}
	applied, err := intake.Applied(r.Context(), s.pool, "api", []string{eventID})
	if err != nil {
		s.logRequestFailure(r, err, "api: read whether a completion is already applied", "issue", issue.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this completion was already received")
		return
	}
	// A completion already applied that carries a report is written to Dispatch again under its
	// key: Dispatch replays the record of the same report, which writes no second record, and
	// refuses another report (HANDOFF_RETRY_CHANGED), so a changed retry is told so rather than
	// answered as received. Any other answer of that write leaves the answer as received: the
	// completion stands whatever Dispatch says now.
	if applied[eventID] {
		if recordBacked {
			if _, refusal := s.writeHandoffRecord(r, issue.Key, word, c.Session, req.Report, eventID); refusal != nil && refusal.Code == retryChangedCode {
				s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
				return
			}
		}
		s.completionAlreadyRecorded(w, r, role, position.task, of, pass, received)
		return
	}
	// The fact carries the inputs the completion named: the workflow names a step's one input
	// itself, and only where the completion attests (completionAttestations).
	if _, refusal := intake.AttestationReport(position.plan, position.task, position.attestationPlace().Position, req.FailedTasks,
		req.Verdict == "fail" || role == claim.RoleReviewer && (len(req.FailedTasks) > 0 || reportRow.Decision != nil && reportRow.Decision.State == "changes_requested")); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if role == claim.RoleReviewer && len(req.FailedTasks) > 0 && reportRow.Decision != nil && reportRow.Decision.State == "approved" {
		s.writeFailure(w, r, http.StatusConflict, "FAILED_TASKS_NEED_REJECTION", "the review approved this round but its completion names failed inputs; request changes before reporting failures; nothing was recorded")
		return
	}
	proof, goesOn := s.readAttestation(w, r, position, req.Commit, entry, role)
	if !goesOn {
		return
	}
	// A completion the route could not read GitHub for says so on its fact
	// (intake.HandoffComplete.GitHubUnread), which the workflow holds to the record.
	githubUnread := false
	if role == claim.RoleImplementer && stands == phase.Implementing && !position.lingers {
		var goesOn bool
		if goesOn, githubUnread = s.implementationPullRequest(w, r, position, req.Commit, eventID); !goesOn {
			return
		}
	}
	// The record is written last of every fence this route runs, so a completion any of them
	// refuses writes nothing to Dispatch, and before the fact, which names the record written.
	if recordBacked && !recovered {
		written, refusal := s.writeHandoffRecord(r, issue.Key, word, c.Session, req.Report, eventID)
		if refusal != nil {
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
			return
		}
		wrote = written
	}
	// A retry whose run and entry the route took from the record's evidence that the workflow
	// accepted this completion in verifying (recovered, recordedMergerCompletion) is that
	// completion sent again: the evidence is of this issue, this claim, this commit and the
	// issue's current generation, so the retry, past the fences above, is answered as already
	// received and applies no fact, whether or not its event key is spent. A key the route builds
	// now need not be the accepted send's, and a changed key alone does not show another
	// completion; nor does a spent key show an acceptance: a refusal the workflow commits,
	// HANDOFF_NOT_CURRENT_PHASE among them, keeps its key spent (intake.ApplyFact marks the key
	// before the handlers run and takes the mark back only for a refusal the handler leaves
	// unspent).
	var result intake.Result
	if recovered {
		result.Duplicate = true
	} else {
		// The rating rides the fact as the completion named it, beside whether the claim must
		// rate, and the workflow judges both (PlanRatingContract). It is left out of the key as the
		// summary is: the first completion the workflow took is what stands, so a retry that rates
		// again is answered already received and the first rating stands, and a completion the
		// workflow refused for its rating leaves the key unspent, so the same completion,
		// corrected, applies.
		result, err = s.apply(r.Context(), "api", eventID, intake.HandoffComplete{Generation: serving, Issue: grant.Issue, Role: role, Claim: grant.Claim, Task: position.task,
			Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit, GitHubUnread: githubUnread,
			HandoffRecord: wrote.ID, HandoffVersion: wrote.Version, Report: req.Report, Session: recordedSession(wrote, c.Session),
			PlanRating: rating, MustRate: c.PluginContract >= PlanRatingContract,
			ReturnTo: returnTo, Entry: entry, FailedTasks: req.FailedTasks, AttestationRead: proof})
		if err != nil {
			s.logRequestFailure(r, err, "api: apply a completion", "issue", grant.Issue, "event", eventID)
			s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply handoff fact")
			return
		}
	}
	if result.Duplicate {
		s.completionAlreadyRecorded(w, r, role, position.task, of, pass, received)
		return
	}
	if result.Refusal != nil {
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
		return
	}
	started = result.Started
	// The completion is recorded and its transaction committed, so the daemon's read of the pull
	// request of the task whose step completed judges what this phase left; the hook only queues
	// that read, which runs on the daemon's own goroutine, so this answer waits for no GitHub call.
	if s.handoffCompleted != nil {
		s.handoffCompleted(grant.Issue, position.task)
	}
	s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
	return
}

// retryChangedCode is the code of a completion sent again under its key with another report than
// the one Dispatch holds the record of (writeHandoffRecord).
const retryChangedCode = "HANDOFF_RETRY_CHANGED"

// recordedSession is the session the fact names the record under: the claim's session where the
// daemon wrote a record, and "" where it wrote none.
func recordedSession(recorded dispatch.Handoff, session string) string {
	if recorded.ID == "" {
		return ""
	}
	return session
}

// reportRefusal holds a completion's report to its rule, and is nil where the completion may carry
// the report it carries. writes is whether the completion is of a phase whose handoff record its
// role writes (phase.Handoff's writer), required whether it must carry one (the phase is the one
// its task stands in), what names the phase in a refusal and word is the phase's handoff word.
// Every refusal is a 400 written before anything is read or recorded, so the same completion,
// corrected, is taken:
//
//   - HANDOFF_REPORT_REQUIRED: a completion that must carry a report carries none.
//   - HANDOFF_REPORT_UNEXPECTED: a completion of a phase whose record its role does not write
//     carries one.
//   - HANDOFF_REPORT_INVALID: the report is not one JSON object, or holds more than
//     dispatch.DispatchHandoffBodyMax bytes once each CR LF and lone CR is a line feed, as
//     Dispatch stores and caps a handoff body.
func reportRefusal(report string, writes, required bool, what, word string) *intake.Refusal {
	switch {
	case report == "" && required:
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "HANDOFF_REPORT_REQUIRED", Message: fmt.Sprintf(
			"%s ends with its %s handoff, and this completion carries no report: complete again with report, the handoff as one JSON object, and the daemon writes the record; nothing was recorded",
			what, word)}
	case report == "":
		return nil
	case !writes:
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "HANDOFF_REPORT_UNEXPECTED", Message: fmt.Sprintf(
			"%s ends with no handoff this role writes, and this completion carries a report: complete again without report; nothing was recorded", what)}
	}
	stored := strings.ReplaceAll(strings.ReplaceAll(report, "\r\n", "\n"), "\r", "\n")
	if length := len(stored); length > dispatch.DispatchHandoffBodyMax {
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "HANDOFF_REPORT_INVALID", Message: fmt.Sprintf(
			"the report is %d bytes, over the %d-byte limit of a handoff: shorten it and complete again; nothing was recorded", length, dispatch.DispatchHandoffBodyMax)}
	}
	if !json.Valid([]byte(stored)) || !strings.HasPrefix(strings.TrimLeft(stored, " \t\n"), "{") {
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "HANDOFF_REPORT_INVALID", Message: "the report is not one JSON object: send the handoff as one JSON object written as text and complete again; nothing was recorded"}
	}
	return nil
}

// handoffRecordKey is the Idempotency-Key of the handoff record a completion writes:
// legion-handoff- and the lower-case hex SHA-256 of the completion's event key, so every retry of
// one completion writes under one key, within IdempotencyKeyMax.
func handoffRecordKey(eventID string) string {
	sum := sha256.Sum256([]byte(eventID))
	return "legion-handoff-" + hex.EncodeToString(sum[:])
}

// writeHandoffRecord writes report as issue's handoff record of word, under session, the session
// the completing claim registered, keyed by the completion's event key (handoffRecordKey), and
// answers the record Dispatch holds, as the store would keep it (storetext.Strings). Dispatch
// replays the record for a retry of the same report and refuses the same key with another report
// (KEY_REUSED): HANDOFF_RETRY_CHANGED, 409. Any other failure is DISPATCH_WRITE_FAILED, 502, after
// which the same completion sent again writes under the same key. A write whose answer was lost
// (KEY_COMMITTED) answers the phase's newest record where session wrote it
// (dispatch.HTTPClient.WriteHandoff).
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

// sendStaleEntry queues the task of the entry the phase of fact is on to fact's claim, a
// completion the entry fence refused as of an earlier entry, in a transaction of its own that
// holds the fact lock (Options.StaleEntry), and answers whether the route goes on to write that
// refusal. A server with no workflow queues nothing. A failed send is RECORD_UNAVAILABLE, 500, with
// nothing recorded, so the refusal's word that the task is queued stays true.
func (s *server) sendStaleEntry(w http.ResponseWriter, r *http.Request, fact intake.HandoffComplete) bool {
	if s.staleEntry == nil {
		return true
	}
	err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		return s.staleEntry.SendStaleEntry(ctx, tx, fact)
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: queue the task of the entry a stale completion's phase is on", "issue", fact.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			"could not queue the task of the entry the phase is on; nothing was recorded, and the same completion sent again is judged again")
		return false
	}
	return true
}

// completionAlreadyRecorded answers a completion whose key was already applied, naming the phase
// the completion is of, which its key names, and not the phase its task stands in now: a retry
// after a lost answer finds its task moved on.
func (s *server) completionAlreadyRecorded(w http.ResponseWriter, r *http.Request, role claim.Role, task string, of phase.Phase, pass int, received string) {
	phaseOf := string(of)
	if task != "" {
		phaseOf += " of task " + task
	}
	s.writeFailure(w, r, http.StatusConflict, "HANDOFF_ALREADY_RECORDED", fmt.Sprintf(
		"the %s completion of phase %s (pass %d through it) %s was already received; this call changed nothing",
		role, phaseOf, pass, received))
}

// completionWho is who completed, as a completion's key names it (answerCompletion): the grant's
// role, and `@<agent>` after it where the grant's claim is an agent of another name than the role,
// a numbered agent on that role's step (record.PlaceAgents).
func completionWho(grant credential.Grant) string {
	who := string(grant.Role)
	if _, agent, ok := grant.Claim.Cut(); ok && string(agent) != string(grant.Role) {
		who += "@" + string(agent)
	}
	return who
}

// runsJoinedAt says whether the claim completing (completionPosition.run, its open run) runs a step
// of role among the issue's running steps at the phase its task stands in (record.Issue.RunningAt):
// a step a join runs beside the step its task stands at, whose own place's phase is another, as
// the reviewer of tester+reviewer runs while its task stands in testing (answerCompletion's
// recordBacked). A claim reaches its step through the run it runs (record.Store.RunOfClaim), at
// the step's own place (record.RunOfStep), not through an agent's name; a claim whose run has ended
// runs no step.
func runsJoinedAt(position completionPosition, role claim.Role) bool {
	if !position.ran || position.run.Mark != record.RunOpen || position.run.Role != role {
		return false
	}
	runs := []record.Run{position.run}
	for _, step := range position.issue.RunningAt(position.phase) {
		if _, own := record.RunOfStep(runs, position.issue.Key, step); own && step.Role == role {
			return true
		}
	}
	return false
}

// returnToRefusal holds a completion's returnTo to its rule, and is nil when the completion
// names none or names one it may. failsAStep is whether the completion fails a step (the verdict
// fail of a tester or of a role of the deployment or of the issue's plan, the roles
// VERDICT_ROLE_FORBIDDEN leaves a verdict to), and what names the completion in a refusal. Every
// refusal is a 400 its caller
// writes before anything is recorded, so the same completion sent again, corrected, is taken:
//
//   - INVALID_RETURN_TO: returnTo below 1, which names no step of a task.
//   - RETURN_TO_NEEDS_FAIL: a completion that fails no step names returnTo: a pass, another role's
//     completion, or a production check's report, which is no step. Dropping it unread would let
//     an agent believe it had sent the task back.
func returnToRefusal(req HandoffCompleteRequest, failsAStep bool, what string) *intake.Refusal {
	switch {
	case req.ReturnTo == nil:
		return nil
	case *req.ReturnTo < 1:
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "INVALID_RETURN_TO", Message: fmt.Sprintf(
			"returnTo is %d, and it names a step of the task by its place, 1 for its first; nothing was recorded", *req.ReturnTo)}
	case !failsAStep:
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "RETURN_TO_NEEDS_FAIL", Message: fmt.Sprintf(
			"%s names returnTo, and only the completion of a step that failed, with the verdict fail, names the step its task returns to: send it again without returnTo; nothing was recorded", what)}
	}
	return nil
}

// claimServes is the run and phase entry a completion from c is of at p's selected task, for the
// immutable role of the run the claim works (stepRole). A completion attributed to no run is
// refused HANDOFF_NO_RUN; a merger first checks its recorded receipt (recordedMergerCompletion).
// The owed route reads the same answer, so it cannot owe work the completion route refuses for
// its run or entry.
//
// The merger's merge can move its task to verifying before the merger completes it. Such a
// completion is the merge's: the workflow records it while the issue owes it
// (record.Issue.MergerCompletionOwed, workflow's leftItsPhase), and clears that mark (workflow's
// mergerCompleted). So a merger claim that has retired no run and holds its merging task
// undelivered and unconfirmed (ServingAt's fallback, read at merging) takes the run and the entry
// from that task in verifying, where the task is of the current generation and its entry and the
// merger's run's do not differ (record.EntriesDiffer). The exception reads the held task and its
// entry, never the owed mark: after a completion clears the mark, that task backs a retry while
// the claim still holds it. The retry reaches the completion's idempotency key and is answered
// HANDOFF_ALREADY_RECORDED. Once the claim's next send has dropped that task (supervise's
// dropPhaseLeft), this function answers run 0, and the route reads whether the record shows the
// workflow accepted that completion (recordedMergerCompletion), which this function does not read.
//
// The fallback to a held step task must also belong to the role at that task's current place:
// every custom role runs as step, so a matching phase alone cannot identify its work.
// Other tasks' running steps and the issue's summary phase cannot establish that ownership.
//
// What the narrowness does not buy is a claim with no earlier run to confuse a completion with.
// Nothing on the completion route confirms a delivery or retires a run, so a claim whose held
// task stays unconfirmed still answers from that same task after a completion the fallback
// admitted, and a later entry of the same generation and the same phase takes it again. What
// keeps such an entry's completion from being the entry before it is the held task's own entry:
// each entry hands the role a task of its own number, and the entry fence compares the task's
// against the row's, and the entry is in the completion's key. That fence is not the fallback's
// doing; it is one every completion passes.
//
// Every other fence of the route reads what it read before. The adopted run is the issue's own
// generation, so the stale-generation refusal and its two tails never fire for it, and the phase
// the engine holds the completion to, the session the handoff record is written under, the
// implementer's pull-request check and the idempotency key, whose run is the issue's generation,
// are untouched.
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
			// With the first ServingAt answering 0, a nonzero answer here can only be its
			// fallback: a claim that has retired no run, holding an undelivered and
			// unconfirmed merging task of the issue's current generation.
			if run, held := c.ServingAt(issue.Generation, phase.Merging, role); run != 0 && !record.EntriesDiffer(held, runEntry) {
				return run, held, ""
			}
		}
		notCurrent = heldTaskNotCurrent(issue.Key, issue.Generation, at, role, runEntry, c.Pending)
	}
	return serving, entry, notCurrent
}

// heldTaskNotCurrent says why the task a claim is holding is not the issue's current task — it is
// of another run, of another phase, or there is no task at all — and answers "" when it is that
// task: one of the issue's own generation and its own phase (supervise.HoldsTaskOf, the test the
// run a claim serves reads, supervise.Claim.ServingAt). The HANDOFF_NO_RUN refusal is written from
// the answer itself (noRunCompletion), so a change to which held task may back a completion cannot
// leave the 409 describing a rule the route no longer applies.
//
// Its entry case is the refusal that pairs with the entry rule of claimServes's exception for a
// merger's unread merging task in verifying.
//
// Every case after the first reads a task: the first asks supervise.HoldsTask. A claim holds
// none when it holds nothing and when it holds only the daemon's own delivery of a relaunch's
// record (supervise.Delivery.Relaunch), which carries the sentence of what the relaunch ended and
// no work; the reason says which, so that delivery is said as what it is rather than read as a
// task of no run, which is an operator's own.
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

// noRunCompletion is the refusal of a completion the route can attribute to no run: the claim has
// retired none, and held is heldTaskNotCurrent's answer for the task it is holding — the very
// reason the fallback that would have taken the run and the entry from that task does not
// apply. It says what the claim holds, that nothing was recorded, and what the worker does next:
// push nothing further, end the turn without completing, tell the architect, and call the same
// completion in the turn the issue's own task arrives in rather than redoing the work.
func noRunCompletion(issue string, current uint64, p phase.Phase, held string) string {
	return fmt.Sprintf("this completion belongs to no run of %s: %s; nothing was recorded. Push nothing further, end this turn without completing and tell the architect; if the daemon queues this claim a generation-%d %s task (none may: this run's phase can be another claim's) and its work and handoff are already done, call the same handoff_complete in that task's turn, and never redo the work or write a second handoff",
		issue, held, current, p)
}

// recordedMergerCompletion is the generation and the entry of the merger's completion of issue
// that claim token sent at commit, for a merger's completion claimServes attributes to no run
// (answerCompletion), read only from what the workflow writes where it accepts that completion in
// verifying; generation 0 is none. A spent key is no such write: a refusal the workflow commits,
// HANDOFF_NOT_CURRENT_PHASE among them, keeps its key spent, since intake.ApplyFact marks the key
// before the handlers run and takes the mark back only for a refusal the handler leaves unspent.
//
// The receipt answers first (record.ReadMergerCompletion, read in a read-only transaction of its
// own): the workflow keeps one with each completion it accepts in verifying while the record owes
// it (workflow's handoff), and it outlasts the drop of the claim's task and the next change's
// clear of the merger's row. A receipt of the issue's generation is the answer.
//
// A completion accepted before receipts existed has only row, the merger's row where the task
// stands. While the task stands in verifying (at), a row that records a completion
// (record.PhaseRow.Completed) by token at commit, compared as the store keeps it
// (storetext.Text), is the current generation's accepted completion only where the row's
// completion time (record.PhaseRow.CompletedAt) is after the issue's newest entry into verifying
// (record.StoredWait.Entered, decoded from the issue record in hand): the workflow sets that time
// only where it accepts a completion (workflow's handoff), a refusal leaving it as it stood, and
// each merge's entry into verifying stores the moment of the entry (workflow's enterWait). Its
// entry is the entry of the merger's run there (runEntry), the run the workflow raises a worker's
// entry on. A completion accepted in merging before the merge, by any release, keeps no receipt
// and a time before the entry, so it keeps the refusal of no run. This evidence answers before an
// older receipt of the same claim and commit.
//
// Otherwise the receipt answers as read: one of an earlier generation is refused naming both
// generations (recordedEarlier), and none is 0. A completion accepted before receipts existed
// whose row has since been cleared reads as none: the route rebuilds no history from the other
// records that outlast the clear.
func (s *server) recordedMergerCompletion(ctx context.Context, issue record.Issue, at phase.Phase, token claim.Token, commit string, row record.PhaseRow,
	runEntry int64,
) (uint64, int64, error) {
	var generation uint64
	var entry int64
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		generation, entry, err = record.ReadMergerCompletion(ctx, tx, issue.Key, token, commit)
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	if generation == issue.Generation {
		return generation, entry, nil
	}
	if at == phase.Verifying && row.Completed() && row.Claim == token && row.HandoffCommit == storetext.Text(commit) {
		var wait record.StoredWait
		if len(issue.CloseWait) > 0 {
			if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
				return 0, 0, fmt.Errorf("read the stored wait of %s: %w", issue.Key, err)
			}
		}
		if !wait.Entered.IsZero() && row.CompletedAt.After(wait.Entered) {
			return issue.Generation, runEntry, nil
		}
	}
	return generation, entry, nil
}

// recordedEarlier is the refusal of a merger's completion of issue that the record holds as the
// completion of generation recorded, earlier than current, the issue's generation
// (recordedMergerCompletion): the issue advanced after that completion was taken. The call belongs
// to no run and nothing was recorded, and the completion it repeats stands, so the refusal tells
// the merger to send it no more rather than to wait for a task to send it in.
func recordedEarlier(issue string, recorded, current uint64) string {
	return fmt.Sprintf("this completion belongs to no run of %s: the daemon already recorded it as the merger's completion of generation %d, and %s is now on generation %d; nothing was recorded. That completion stands: end this turn without completing, and do not send it again",
		issue, recorded, issue, current)
}

// staleCompletion is the refusal of a completion attributed to a run the issue has left. It names
// the current run's task when the claim holds one, which the worker's turn began before: that task
// is sent as the worker's next prompt, and the same completion in its turn is applied.
func staleCompletion(issue string, current, serving uint64, pending *supervise.Delivery) string {
	stale := fmt.Sprintf("%s is on generation %d and this completion is generation %d's; nothing was recorded", issue, current, serving)
	if pending != nil && pending.Generation == current {
		return fmt.Sprintf("%s: your turn began before the daemon's generation-%d task (%s) reached this session. End this turn without completing; that task arrives as your next prompt, and the same handoff_complete in its turn is applied",
			stale, current, pending.ID)
	}
	return fmt.Sprintf("%s: the daemon has queued no task of generation %d for this claim, and may queue none (the new run's phase may be another claim's). End this turn without completing and tell the architect; if that task arrives, call the same handoff_complete in its turn", stale, current)
}

// implementationPullRequest is the implementer's completion's read of GitHub: in implementing, a
// completion moves its issue to its task's next step (testing, in the default steps) only on a
// pull request recorded open or merged for it (workflow's TriggerImplementationReady), and only
// the opened webhook, or the daemon's per-issue read standing in for one that webhook lost
// (readIssuePullRequest), records one open. So before the completion is applied, the open pull
// requests on the completing task's branch (position.branch: the issue's own for an issue with no
// plan rows or a task that holds that branch) are read as the implement App, minted for the owner
// of the issue's repository in GitHub's spelling (record.Issue.GitHubRepo, which the webhook's
// facts name it by). A branch can hold several, each onto a base of its own
// (dispatch://INFRA-5910 D1), so the completion is taken on the task's own pull request among them
// (taskPullRequest, on the task's base: position.base where it has one, else the issue's default
// branch), whether or not the issue links it, and that one says whether the completion goes on.
// commit is the head the completion's report names, which the next step's task names.
//
// Where the completion goes on at an open pull request at commit, each other open pull request on
// the branch that the record holds no row of is recorded after the task's own
// (recordOtherPullRequests): the per-issue read lists the branch only while the task's own is not
// recorded open, so nothing else records one whose opened webhook was lost. It moves nothing, since
// the workflow moves a task on its own pull request alone, and a refusal records none of them.
//
//   - one open against another base than the task's: HANDOFF_PULL_REQUEST_BASE, 409, naming the
//     task's base and the command that sets it, and nothing is applied. The work of a task that
//     needs others joins into the task that needs it through its base; against another base the
//     review would see work that is not the task's. Only tasks whose base is a need's branch or
//     their join branch have a base to check (position.base).
//   - one open at another head: HANDOFF_NO_PULL_REQUEST, 409, naming both heads, and nothing is
//     applied, not even the pull request's opened: the move would hand the next step a commit
//     the pull request does not hold. If the pull request's head holds the completion's commit,
//     stand on that head and complete again with a report whose head is that head. If the
//     completion's commit is newer, carry it with an empty commit, push it and complete there.
//     Its jj commands name the completing
//     task's working copy (Options.WorkingCopyArg).
//   - one open at commit and against the task's base, where it has one: when the record does not
//     already hold it open, apply the intake.PullRequestOpened its webhook would have carried,
//     using the read's stable id (intake.OpenedRead). A failure to apply it is FACT_APPLY_FAILED,
//     with the completion not applied.
//   - none, with the record holding the pull request merged: the completion is applied and moves
//     the issue to its task's next step. The work landed, its merge told the architect
//     (pr-merged), and the workflow runs on.
//   - none otherwise: HANDOFF_NO_PULL_REQUEST, 409, and nothing is applied, so the completion at
//     the same commit is applied once the pull request is open at it. When the record holds the
//     pull request closed without merging, the refusal names it: the close told the architect,
//     which decides the phase.
//   - unreadable (a repository the record cannot name, a failed token mint or a failed read,
//     GitHub's rate limit among them): logged WARN, and the completion is applied as it was before
//     this read, so GitHub's trouble never blocks it; the per-issue read records the pull request
//     when it finds one. The fact says GitHub went unread (intake.HandoffComplete.GitHubUnread),
//     so the workflow moves the issue on it only on a pull request the record holds open at its
//     commit, or merged, and holds it otherwise until a pull request event records one open at
//     its commit (workflow's heldImplementationReady).
//
// A completion the workflow refuses whatever GitHub shows reads nothing: the route calls this only
// for one that is not already applied (eventID, its key, read with intake.Applied) and whose tree
// does not linger. It answers whether the completion goes on, false when it wrote the
// answer, and whether it goes on with GitHub unread. Its mint and its read count as
// handoffPullRequestCaller's (githubrate.WithCaller).
func (s *server) implementationPullRequest(w http.ResponseWriter, r *http.Request, position completionPosition, commit, eventID string) (goesOn, unread bool) {
	issue, branch, recorded := position.issue, position.branch, position.pullRequest
	ctx := githubrate.WithCaller(r.Context(), handoffPullRequestCaller)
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
	// This read is GitHub's own, so it is minted for and addressed at the repository GitHub holds
	// the recorded one under now (ghrepo.Renames.Serving, whose doc says why both halves are
	// taken): the token is the half the old owner cannot supply, since after a transfer the
	// installation covering the repository is the owner it moved to's. The log line above and the
	// fact applied below go on naming issue.GitHubRepo, the name the record is held under.
	repository := s.serving(recordedRepo)
	lease, err := s.tokens.Token(ctx, appauth.Implement, repository.Owner())
	if err != nil {
		return goesOnUnread(fmt.Errorf("mint the implement App token for %s: %w", repository, err))
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repository)}
	// The owner this asks under is the resolved repository's, and it has to be: the read is the
	// `head=<owner>:<branch>` query, and GitHub translates no part of it across a transfer, so a
	// query naming the owner a record was written under answers an empty list on the repository
	// that moved rather than the pull request on it. That empty list is the production refusal
	// this rule was changed for: every implementer handoff of a tree opened before the transfer
	// was refused HANDOFF_NO_PULL_REQUEST below. A listed pull request whose head is not in its own
	// base repository, a fork under the same owner, is not the branch's
	// (githubrest.OpenPullRequestsOn). Of the open pull requests on the branch it takes the task's
	// own (taskPullRequest), by the record's rule and not by the order GitHub lists them in.
	// The stream's position just before the list is the point at which each opened this read
	// applies records its pull request (intake.PullRequestOpened.StreamAt), so the facts intake kept
	// for it apply in stream order; a position that cannot be read is a failed read, as a failed list
	// is. A server with no reader of it (Options.StreamPoint nil: a test's) records at no known point.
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
		// This read is GitHub's own answer on an open pull request, so of the states that let the
		// implementation move on (record.LetsImplementationMove) only merged still does here: a
		// record holding the pull request open is one GitHub closed or merged since the daemon last
		// heard, and the completion waits for whichever of the two the daemon records next.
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
				"In that comment, ask your architect to have a checker that did not make the change, the issue's tester unless it made it, run each carried failed check on that record version and record each with `dispatch result` (the record version, surface, command, observation and negative control), with no `test` handoff and no completion, and then to confirm a standing pass for each in `dispatch results`. "+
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
	base := issue.DefaultBranch
	if position.base != "" {
		base = position.base
	}
	pull := taskPullRequest(pulls, base)
	if position.base != "" && pull.Base.Ref != position.base {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_PULL_REQUEST_BASE", fmt.Sprintf(
			"pull request #%d on %s is against %s, and the base of task %s is %s; nothing was recorded. Set it with gh pr edit %d --base %s, then complete again.",
			pull.Number, branch, pull.Base.Ref, position.task, position.base, pull.Number, position.base))
		return false, false
	}
	if pull.Head.SHA != commit {
		// The jj commands run in the working copy of the completing task: the issue's
		// ($LEGION_WORKSPACE) on its own branch, and the task's own, as its task text names it, on a
		// branch of its own (Options.WorkingCopyArg).
		working := s.workingCopyArg(*issue, branch)
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_PULL_REQUEST", fmt.Sprintf(
			"the open pull request #%d on %s %s is at head %s, not at this completion's commit %s; nothing was recorded. "+
				"If %s holds %s, stand on it (`jj -R %s git fetch`, then `jj -R %s new %s@origin`), and complete again with a report whose `head` is %s. "+
				"If %s is newer, GitHub did not move the pull request onto your push: carry it with an empty commit of your own (`jj -R %s new --no-edit --insert-after @- -m '%s: carry the pull request to the pushed commit'`), push it, and complete there with a report whose `head` is that new `@-`.",
			pull.Number, issue.GitHubRepo, branch, pull.Head.SHA, commit, pull.Head.SHA, commit, working, working, branch, pull.Head.SHA, commit, working, issue.Key))
		return false, false
	}
	if recorded != nil && recorded.State == record.PullRequestOpen && recorded.Number == pull.Number {
		return s.recordOtherPullRequests(ctx, w, r, issue, branch, pulls, pull.Number, at), false
	}
	// The completion that follows in this request decides the issue, so the opened its read
	// stands for tells nothing of a completion held at another head: OpenedRead marks it for the
	// completion (intake.PullRequestOpened.ForCompletion).
	fact, read := intake.OpenedRead(issue.Project, issue.GitHubRepo, branch, pull, issue.Generation, recorded)
	fact.StreamAt = at
	if _, err := s.apply(ctx, "github", read, fact); err != nil {
		s.logRequestFailure(r, err, "api: apply the open pull request a completing implementer's branch shows", "issue", issue.Key, "pullRequest", pull.Number)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", openedApplyFailure(err, "could not apply the open pull request read from GitHub", "this completion changed nothing"))
		return false, false
	}
	return s.recordOtherPullRequests(ctx, w, r, issue, branch, pulls, pull.Number, at), false
}

// taskPullRequest is the task's own pull request among pulls, the open pull requests GitHub lists
// on the task's branch, which holds at least one: of them the first opened, the lowest number,
// whose base is base, the task's base (completionPosition.base where it has one, else the issue's
// default branch, record.Issue.DefaultBranch), as the record's own rule reads a task's pull request
// among its rows; where none is against it, or base is "", the first opened of them on any base.
// The numbers of one repository order its pull requests as GitHub opened them, and GitHub lists
// them newest first, so the first it lists is no part of the rule: a pull request opened later from
// the branch onto another base, such as a draft onto a scratch base, never takes the task's own's
// place.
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

// recordOtherPullRequests records each of pulls, the open pull requests GitHub lists on branch of
// issue's repository, other than the task's own (own, its number), that the record holds no row of,
// in any state and for any issue, under either name of the repository's configured pair
// (ghrepo.Under, the order the workflow finds a pull request's row by). Each is applied as the
// opened the per-issue read applies for a pull request it finds (intake.OpenedOn), which no
// completion decides, under the stable id of the completion's own read (intake.OpenedRead, against
// no record), so a retried completion applies it once. It reads nothing where pulls holds the
// task's own alone, and answers whether the completion goes on, false where it wrote a failure:
// RECORD_UNAVAILABLE where the record could not be read, FACT_APPLY_FAILED where an apply failed,
// each with the completion not applied. at is the stream's position the read began at, each
// opened's recording point (intake.PullRequestOpened.StreamAt).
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

// openedApplyFailure is the sentence of a FACT_APPLY_FAILED for an opened read the route could not
// apply: failed, then outcome. A recording that a review kept for the pull request held back
// (intake.KeptReviewHold) names the kept review and its read's error, so the implementer can tell
// it from a fault of the database; the review stays kept and a later completion records it.
func openedApplyFailure(err error, failed, outcome string) string {
	var held *intake.KeptReviewHold
	if errors.As(err, &held) {
		return fmt.Sprintf("%s: %v. The review stays kept; %s. Complete again once GitHub answers the review's read.", failed, held, outcome)
	}
	return failed + "; " + outcome
}

// handoffPullRequestCaller is the caller kind of implementationPullRequest's GitHub calls, which
// the daemon's rate reading counts its calls on each installation by.
const handoffPullRequestCaller = "handoff_pull_request"

// checkReport records a report on the current look of the check explicitly named by
// CheckOpenedAt, the look the report's look id names. Before any fact, in this order, it refuses:
//
//   - CHECK_NOT_OPEN: no check at that opening, or one closed since, with the current look of
//     another open check of the issue where one is open (intake.AnotherCheckOpen).
//   - CHECK_ROLE_MISMATCH: another role's check.
//   - CHECK_LOOK_ID_REQUIRED (400): a report that gives no lookId.
//   - CHECK_LOOK_NOT_OPEN (409): a lookId that is not the current look's id
//     (record.ProductionCheck.CurrentLookID): a made-up id, the id of a look a later look
//     replaced, the id of a look of another check of the issue, the id a look held before the boot
//     gave it a new id and a new task, or any id while the current look has none yet, which is a
//     look an older daemon started, until the boot gives it one.
//
// The id is compared in constant time (namesCurrentLook), so the time an answer takes says nothing
// of how much of an id matched. The open check's other answer and the id's two answers name the
// current look's number and the rule (intake.LookIDRule), and no answer holds a look id, neither
// the one the report gave nor the current one (R3 of dispatch://INFRA-3518). Nothing of the claim
// is read: the task it holds, whether a turn confirmed that task and what the claim was left
// serving decide nothing, since a turn names no prompt (Oh My Pi's agent_start carries no delivery
// id) and the turn match is a guess. So a report that gives the current look's id is recorded
// whatever the turn, a turn of a phase task of a run the issue runs again included, and a report
// that does not is recorded from no turn. A look that ended with no report (its bound, a hold its
// start met, a failed claim) is the current look until the next one starts, so its report is
// recorded (workflow's checkReported).
//
// The remaining refusals validate the report's fields, not which kind of call the request is.
//   - CHECK_VERDICT_REQUIRED: the verdict is not one of pass, pending or fail.
//   - CHECK_WAKE_REQUIRED: a pending on a look that is not the check's last (Last) names no
//     wakeAt. The checking agent names its own next look, and nothing else would start one.
//   - CHECK_WAKE_UNEXPECTED: a wakeAt where no look follows it — on a pass or a fail, each of
//     which closes the check, or on a pending on the check's last look, after which the check
//     closes as not run.
//   - CHECK_PHASE_FIELDS_UNEXPECTED: a commit or a report, which only a phase completion
//     carries.
//   - PLAN_RATING_UNEXPECTED: a planRating or a planReason, whatever its form, which only the
//     completion that ends the retro carries (intake.PlanRatingUnexpected).
//
// A commit or a report is refused: the look pushed nothing and completed no phase. No phase run is
// read. The fact carries the check opening and the look number, so a change before the fact's
// transaction cannot redirect the report. The event key is the issue, the check ID
// (record.ProductionCheck.ID, which identifies the opening), the look number and the verdict.
// Each merge's check counts looks from one. A retry of the same report keeps its key, and a
// refusal leaves the key unspent. A report on the next look is a new event even for the same verdict.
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
	if req.PlanRating != nil || req.PlanReason != nil {
		refusal := intake.PlanRatingUnexpected(what)
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	// A look is no step of a task, so its report fails none and names no step to return to.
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

// reportPrefix reads the report prefix of a closing report on issue's production check: the
// sequence issue's own Dispatch event log has reached (dispatch.Issue.LastSeq), read from Dispatch
// itself. Dispatch appends a result's event to that log and commits it before it answers the
// write, so every result the checking agent recorded before it reported, its own or a sibling
// check's, is at or below it; a result another writer commits after the read is above it. It is a
// causal prefix of the report, not the moment of the daemon's close. No Dispatch, a read that fails
// and an answer with no position (0) each refuse the report and answer false: a new closing report
// never stands at the unknown floor an older fact carries.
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

// namesCurrentLook says whether lookID is the id of check's current look
// (record.ProductionCheck.CurrentLookID), compared in constant time (crypto/subtle), so the time
// of the answer says nothing of how much of the id matched. A current look with no id yet, which
// an older daemon started, is named by no id.
func namesCurrentLook(check record.ProductionCheck, lookID string) bool {
	current := check.CurrentLookID()
	return current != "" && subtle.ConstantTimeCompare([]byte(lookID), []byte(current)) == 1
}

// servedRetroRun is the run of the retro of no phase, after an issue's close or beside its merge,
// that claim c, whose token is caller, serves, and 0 for none. It is the retro whose task the
// claim's worker took (supervise.Claim.ServingRetro), or the retro's own turn that was running at
// the close: that turn took the task of the retro phase before the close, which names no retro
// after a close, and the record of the retro the close kept names its phase entry
// (record.RunRetro.Entry), so a completion of the claim of the retro's agent serving that run and
// that entry is that retro's report. Without it, the close of an issue in its retro would refuse
// the very report the close kept the turn for.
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

// retroReportRecorded says whether retro, the newest record of an issue that holds a retro of no
// phase (completionPosition.retro), is run's and ended by its own report (record.RetroEndReport).
// A completion that carries no rating from a claim serving that retro is then no report of it
// (answerCompletion): the report is in, and only the same report sent again, rated, is still read
// as that retro's, to be answered as already recorded. The claim keeps the retro's marker until a
// turn confirms a phase's or a look's task (supervise.Claim.ServingRetro), so the unrated
// completion is the worker's other work: a phase completion whose task still waits behind the
// retro's turn, which the phase path answers (HANDOFF_STALE_GENERATION, naming that task, where
// the issue moved on to a later run), or a completion of a done issue (doneNotServed). A retro
// that ended any other way holds no report, so a late report of it, rated or not, still reaches
// retroReport and is refused RETRO_NOT_OPEN.
func retroReportRecorded(retro *record.RunRetro, run uint64) bool {
	return retro != nil && retro.Generation == run && retro.EndedAt != nil && retro.EndedBy == record.RetroEndReport
}

// retroReport records the report of the retro of no phase the caller's own live assignment is
// (servedRetroRun), as intake.RetroReport: the rating of the plan the run ran, and nothing else.
// That retro is the one Legion runs after the close of the issue's run, or the retro beside the
// merge, which the pass of its task's last step gives the implementer while issue, the record as
// the route read it, stands in merging, which goes on while a failed merger's claim holds the issue
// from merging and after the merge takes the issue to verifying, where it waits for its close on
// its checks, which comes later and does not wait for the retro. Each refusal names it as
// record.RetroName does, by
// where issue stood at the run the report names. Every refusal below is written before the fact is
// applied — the apply marks the event processed before any handler runs (intake.ApplyFact) — so a
// refused report changes nothing, leaves the retro open, and the report sent again, corrected, is
// recorded:
//
//   - RETRO_NOT_OPEN: the issue holds no retro of no phase of that run — none was opened, or a
//     later run's replaced it — or that retro ended at its 24-hour bound
//     (workflow.RetroAfterCloseBound), at a todo that took the issue into a new run, when the
//     merger sent the work back, or when a next change of the issue started, each named. A retro
//     its own report ended is left to the apply, so
//     the same report sent again is answered as already received, as a phase completion's is.
//   - RETRO_AGENT_MISMATCH: the grant is not the claim of the retro's agent (record.RunRetro.Agent).
//   - RETRO_VERDICT_UNEXPECTED: a verdict, which no retro gives: its report rates the plan.
//   - CHECK_WAKE_UNEXPECTED: a wakeAt, which belongs to a production check's pending report.
//   - INVALID_RETURN_TO, RETURN_TO_NEEDS_FAIL: a returnTo (returnToRefusal), since the retro after a
//     close moves the issue nowhere.
//   - PLAN_RATING_INPUT: a rating or a reason of the wrong form (planRatingOf), and
//     PLAN_RATING_REQUIRED: no rating at all. The report of a retro is what rates the plan, so it is
//     required whatever contract the caller's plugin declared: a plugin from before the rating
//     sends no report of a retro after a close, and that retro ends at its bound.
//   - RETRO_COMMIT_UNEXPECTED: a commit on the report of a retro whose issue is out of the
//     workflow, the retro after a close, which pushes nothing.
//   - HANDOFF_REPORT_UNEXPECTED: a report, which no retro ends with: its report rates the plan,
//     as the phase path refuses one for a phase that ends with no handoff its role writes.
//
// The report of a retro whose issue is still in the workflow, the retro beside the merge, is taken
// with a commit or without one, and it is recorded nowhere: a plugin before the completion-phase
// entry (completionPhaseContract) reads the implementer in merging, and after the merge in
// verifying, as in its retro and attaches the `@-` its workspace stands on. A plugin from that
// entry posts a rated completion with no verdict and no commit where the claimed record's
// completionRetroReport is true, and otherwise attaches the commit of the phase the record's
// completionPhase names; this route recomputes the selection from its own snapshot, so a retro
// that began to be served between the record and the completion still reaches this report with
// that phase's commit. The daemon and the plugins do not deploy together, so a refusal would end
// that retro at its bound with no rating.
//
// The rating is read before the commit and the report because a plugin attaches a commit to a
// call that leaves out the rating (legion-phase-ops.ts completeHandoff takes its step path), and
// the agent can add the rating but cannot take the commit
// away. The wake and the returnTo stay before the rating, as the verdict does: each is a field the
// agent gave itself and no plugin attaches to a call with no rating (the plugin refuses wake_at on
// its step path before it posts, and sends returnTo only when the agent named return_to), so a
// refusal that names either asks for a change the agent can make.
//
// No GitHub read is made and no status is written: the retro pushes nothing and moves the issue
// nowhere. The event is the issue and the run, so the report sent again is answered
// HANDOFF_ALREADY_RECORDED, and one the workflow refuses under the fact's lock (the retro ended in
// between, or its agent is another claim) leaves the event unspent.
func (s *server) retroReport(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue record.Issue, retro *record.RunRetro, run uint64, req HandoffCompleteRequest) {
	if len(req.FailedTasks) > 0 {
		s.writeFailure(w, r, http.StatusBadRequest, "FAILED_TASKS_UNEXPECTED", "a retro reports no failed implementation inputs; nothing was recorded")
		return
	}
	name := record.RetroName(issue, run)
	if retro == nil || retro.Generation != run || (retro.EndedAt != nil && retro.EndedBy != record.RetroEndReport) {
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
	if refusal == nil && rating == nil {
		refusal = intake.PlanRatingRequired(what)
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	afterClose := !record.InWorkflow(issue)
	if afterClose && req.Commit != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "RETRO_COMMIT_UNEXPECTED", fmt.Sprintf(
			"%s names commit %s, and the retro after a close pushes nothing; send it again without the commit, and nothing was recorded", what, req.Commit))
		return
	}
	if req.Report != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "HANDOFF_REPORT_UNEXPECTED", fmt.Sprintf(
			"%s carries a report, and a retro ends with no handoff: its report rates the plan; send it again without report, and nothing was recorded", what))
		return
	}
	result, err := s.apply(r.Context(), "api", fmt.Sprintf("retro-after-close:%s:%d", grant.Issue, run), intake.RetroReport{Issue: grant.Issue,
		Claim: grant.Claim, Generation: run, PlanRating: *rating})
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

// retroNotOpen is why a report of the retro of no phase of key's run, called name
// (record.RetroName), is refused, retro being the newest record of key that holds such a retro (nil
// for none): the issue holds none, the one it holds is another run's, or it ended, by what and how.
func retroNotOpen(key string, run uint64, retro *record.RunRetro, name string) string {
	switch {
	case retro == nil:
		return fmt.Sprintf("%s holds no %s, and this report is of run %d's; nothing was recorded", key, name, run)
	case retro.Generation != run:
		return fmt.Sprintf("the %s of %s is run %d's, and this report is of run %d's; nothing was recorded", name, key, retro.Generation, run)
	}
	return fmt.Sprintf("the %s of %s run %d ended %s %s, and takes no report now; nothing was recorded", name, key, run, retro.Outcome, retro.EndedHow())
}

// doneNotServed is the refusal of a completion of key, a done issue, that names no check with
// checkOpenedAt and comes from a session that works no retro Legion runs after its close
// (CHECK_LOOK_NOT_SERVED), or, where reported is set, that carries no rating and comes from the
// session whose retro after the close already holds its report (retroReportRecorded), which the
// refusal says rather than that the session works no retro. It says nothing was recorded and
// whose report the issue takes, so a report of either from any other session says who has one to
// make: the check's role, which reports on a look with a verdict and the check_opened_at and
// look_id its look's task gives (intake.LookIDRule), and the retro's agent, which reports the
// retro with a rating of the plan. It holds no look id. A retro that ended at its bound is named
// as ended, so its agent's late report reads as late rather than as one nobody asked for. An
// issue with neither has nothing for any role to report.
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

// finishedTaskCompletion is the 409 HANDOFF_NOT_CURRENT_PHASE refusal of role's completion of
// task of issue, a task of a plan of several tasks whose state is done or left while its issue runs
// its other tasks: the code of a completion of no phase that runs (intake.NotCurrentPhase), in
// words that name the task and why no phase of it is open, as a finished task's refusal of an act
// names them (intake.FinishedTask).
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

// agentRole is the name of the agent agent's claim token ends in (claim.Token.Cut), as a refusal
// names whose report a retro is — the role an agent is named for, a key's agent's first step's —
// or the token itself where it names no agent of an issue.
func agentRole(agent claim.Token) string {
	if _, name, ok := agent.Cut(); ok {
		return string(name)
	}
	return string(agent)
}
