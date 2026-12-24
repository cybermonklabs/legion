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

// HandoffCompleteRequest completes a phase, reports a production check's look when
// CheckOpenedAt names that check, or reports a retro Legion runs as a task of no phase, after an
// issue's close or beside its merge, when the caller's claim serves that retro (answerCompletion).
// No state makes a call a check report: only CheckOpenedAt does. A phase with a handoff
// (planning, implementing, testing, reviewing; phase.Handoff) ends with a handoff record on the
// Dispatch issue, and its completion by the role that writes it carries that handoff as Report,
// one JSON object as text of at most dispatch.DispatchHandoffBodyMax bytes: the daemon writes the
// record itself under the session the claim registered, keyed by the completion, once the workflow
// core has judged that it takes the completion and before it applies the fact that names the
// record (writeHandoffRecord), so one call finishes the step. Commit is the commit the
// completion is of: for the planner, the implementer's implementing round, the tester and the
// reviewer the head their report names, the commit their work was done against, which the `legion`
// tool reads out of the report and, for the implementer, holds to be its pushed @- on its task's
// branch at origin (legion/<issue>@origin for the task that holds the issue's own branch); the
// commit the implementer stands on for retro; and the head GitHub merged for a merger's report.
// The workflow core's entry rule reads the completion's commit against the head the record holds. The
// implementer's completion of implementing is also held to an open pull request on its branch at
// its commit, or a merged one recorded (implementationPullRequest: HANDOFF_NO_PULL_REQUEST). If
// the task's base is a need's branch or its join branch, the open pull request must be against
// that base (HANDOFF_PULL_REQUEST_BASE). A check report carries no commit and no report (nothing
// was pushed or written) and a Verdict of pass, pending or fail; a tester's completion a Verdict
// of pass or fail, which the workflow core judges as sent. Where Dispatch's answer to the write
// of the tester's test record carries a check states serial, the check states decide the testing
// move rather than that verdict, and the answer says the verdict was not taken (verdictNotTaken).
// WakeAt is the check report's alone: on a pending it is when the checking agent asks to be woken
// for its next look, which no other verdict and no phase completion carries (checkReport). It is a
// pointer so that a report naming no time is told from one naming a time at all: with the field
// left out it decodes to nil, and a pending of it is refused (CHECK_WAKE_REQUIRED). A time on the
// wire is a named time whatever it reads — `"0001-01-01T00:00:00Z"` decodes to a non-nil pointer
// and passes that refusal — and the workflow moves a time already past out to the wake floor, a
// minute from now (workflow.CheckWakeFloor), so such a report starts the next look a minute on.
// PlanRating and PlanReason are the rating of the plan the issue ran, which the agent that does
// the retro gives: the completion that ends the retro records it, and no completion is refused for
// lacking one or for carrying one elsewhere, which is taken and dropped
// (retroRatingOptionalContract). Both are pointers for the reason WakeAt is: a completion naming no
// rating is told from one naming 0, which is refused as outside 1 to 5, and a completion naming no
// reason from one naming "", which with a rating is refused as blank, so a completion that names
// either member with a value is held to the rule of the rating (planRatingOf, PLAN_RATING_INPUT).
// A member written null reads as left out, since encoding/json decodes null into a pointer as nil;
// the contract's LegionHandoffCompleteRequest, which the plugins' daemon client
// (packages/pi-shared/src/daemon-client.ts) parses each completion with, refuses null, so no
// plugin sends one. ReturnTo is the step of the issue's running task that a failed
// step names as the one its task returns to, by its place in the task, 1 for its first: only
// the completion of a tester or of a role of the issue's plan with the
// verdict fail names one (returnToRefusal), and it is a pointer for
// the reason PlanRating is, so a completion naming 0 is refused rather than read as naming none.
// Which step it may name is the workflow's to judge against the task's steps (RETURN_REFUSED).
type HandoffCompleteRequest struct {
	GrantID string `json:"grantId"`
	Summary string `json:"summary"`
	Verdict string `json:"verdict"`
	Commit  string `json:"commit,omitempty"`
	// Report is the step's handoff report, which the daemon writes as the record of the phase's
	// handoff (answerCompletion): the workflow core requires it on the completion of a phase with a
	// handoff by the role that writes it, and refuses it on every other completion; the route
	// refuses it on a check report and on a retro's report.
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
	// MergedPullRequest carries the GitHub merge the merger reports after it happened.
	MergedPullRequest *MergedPullRequestReport `json:"mergedPullRequest,omitempty"`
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

// HandoffCompleteResponse confirms the completion or the verified merge observation. It carries
// nothing but Notice, which a taken completion carries where the daemon did not act on part of
// it, and is absent everywhere else: the request names the work the daemon records. A caller
// below testingCheckStatesContract is served the answer without it (shapeAnswer).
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

// handoffComplete is the completion route: it answers the call (answerCompletion) and writes one
// line in the daemon's log for that answer, `api: handoff completion answered`, naming the issue,
// the role and the claim of the grant the call redeemed (empty for a call refused before it
// redeemed one), as `handoffId` and `handoffVersion` the handoff record the daemon wrote for it
// (empty and 0 where it wrote none), the key the line has always named the completion's record by,
// so a reader of the log reads lines of every release alike, and the commit the call named, the
// status and the refusal code it was answered with, took from arrival to answer, each next-step
// worker it queued (started), joined by `+` (startedWord), and where the route read the issue's
// position, the task the completion was read against, the place it stands at and the run the
// claim reported (completedAt), so a count of one code, HANDOFF_NOT_CURRENT_STEP among them, names
// each refused run.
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
	grant, req, started, recorded, at := s.answerCompletion(answer, r)
	s.log.Info("api: handoff completion answered", "issue", grant.Issue, "role", grant.Role, "claim", grant.Claim,
		"task", at.task, "place", at.place, "run", at.run, "entry", at.entry,
		"handoffId", recorded.ID, "handoffVersion", recorded.Version, "commit", req.Commit,
		"status", answer.answered(), "code", answer.code, "took", time.Since(began), "started", startedWord(started))
}

// completedAt is where a completion stood as the completion line names it: task, the plan task it
// was read against ("" of an issue with no plan rows), place, the place that task stands at, as
// `step/3`, `retro/0` or `merge/0`, run, the run selected for the completion (of the claim's served
// entry where it is of another task or step, else its open or latest run), as its task, place and
// entry, `a step/1#1`, or "" if the claim runs none. Entry is the entry the claim serves. All are
// empty for a call answered before the route read the issue's position.
type completedAt struct {
	task, place, run string
	entry            int64
}

// completedAtOf is position's completedAt.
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
// supplies the run and entry, never the meaning of the call. The workflow core decides what the
// phase completion advances, its entry, report and run among it (workflowcore.Completion). A
// completion that names no check from a claim that serves a look of an issue in verifying is the
// look's report without its check: CHECK_LOOK_NOT_SERVED, before any fact, whatever commit it
// carries, since only the checking role's claim serves a look and a merger's owed completion
// serves none. A completion of a done issue, which runs no phase, that names no check and is no
// retro's report is none of the three: CHECK_LOOK_NOT_SERVED, naming whose report the issue
// takes (doneNotServed).
func (s *server) answerCompletion(w http.ResponseWriter, r *http.Request) (grant credential.Grant, req HandoffCompleteRequest, started []claim.Role, wrote dispatch.Handoff, at completedAt) {
	// The completion's source time is the moment the route received it (intake.HandoffComplete.Received).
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
	// c is the stored claim of grant.Claim, which handoffPosition reads through its transaction
	// only where no check is named. The check route returns below before any read of c.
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
	// completionStanding: the task of the run whose start raised the entry the claim serves, else of
	// the claim's open run at the issue's generation, else of its latest run there,
	// record.Store.RunOfEntry and RunOfClaim, else the task that merges), and it stands where that task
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
	// (record.StandingOfTask) while its issue runs its other tasks, and a task that passed its own
	// steps waits for attestation: no phase of it is open, so a completion of it, a late report of
	// its last step among them, completes nothing, and it is refused naming the task before anything
	// is read or recorded (finishedTaskCompletion). The refusal comes after the completion's key is
	// read, so the same completion sent again once it finished its task is answered as received,
	// as every retry of a completion taken is. An issue of one task stands where it stands itself,
	// which the refusal above has read.
	finished := stands == phase.Done
	// The stored run's role chooses the report rules, since a keyed claim can run another role's
	// step. A role of the issue's plan reports a commit and pass or fail and no report; only at a
	// step of the type testing does the daemon write a record of it (completionRecordOf). Its type
	// gives a built-in role's rules to no claim.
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
	// The step a failed step's task returns to is named by a fail alone, the tester's or a role of
	// the issue's plan's (returnToRefusal), refused here on every other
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
	// came, so the function reads the entry of the completing role's run (roleEntry). The owed
	// route reads the same function (owedBy), so it never tells a claim it owes a completion of a
	// run this route reads otherwise.
	//
	// A completion the function attributes to no run goes to the workflow core with serving 0 and
	// what the claim holds (notCurrent): the core refuses it HANDOFF_NO_RUN, or answers a merger's
	// completion sent again once the claim's next send dropped its merging task (supervise's
	// dropPhaseLeft) as already recorded, where the merger's receipt says the core took it in this
	// generation. Such a completion, and one from a claim other than the one that works its step
	// (stepClaim), which the core refuses HANDOFF_NOT_THE_STEPS_WORKER, moves no run: it reads
	// nothing of GitHub and writes no handoff record (works).
	completing := position.roleEntry(role)
	serving, entry, notCurrent := position.claimServes(c, role, completing.Entry.Entry)
	at.entry = entry
	works := serving != 0 && intake.StepWorkerFence(grant.Issue, role, grant.Claim, position.stepClaim) == nil
	// A completion of a run that is over is refused here, before the fact is applied, so nothing is
	// recorded under its key: the workflow core spends the key of its own refusal of a stale run,
	// and the worker's retry at the same commit would be answered HANDOFF_ALREADY_RECORDED,
	// "received", while the phase waits. The worker's turn began before the current run's task
	// reached it; that task arrives as its next prompt, which only this route reads (c.Pending), and
	// the same completion in its turn is applied.
	if serving != 0 && serving != issue.Generation {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_STALE_GENERATION", staleCompletion(grant.Issue, issue.Generation, serving, c.Pending))
		return
	}
	// The rating of the plan is held here to its form alone (planRatingOf), which no state of the
	// issue changes; the workflow core records it where the completion ends the retro and drops it
	// on any other (retroRatingOptionalContract). It is read before the report is written to
	// Dispatch and the pull request read, so a rating of the wrong form costs no write and no read.
	rating, refusal := planRatingOf(req)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	// of, the phase this completion is of, is the phase of the stored run its claim runs, or last
	// ran, at the issue's generation (selectCompletion, record.Run.Phase, read with the position).
	// An architect claim that runs no run there, the architect's at admitted among them, completes
	// the phase its task stands in. selectCompletion names no phase for any other claim that runs no
	// run with a known phase, and the claimed record serves it none, so the `legion` tool refuses
	// that completion unsent; a plugin before the completion-phase entry can still send one, which
	// this route reads as of the phase its task stands in.
	//
	// The daemon writes the handoff record of a completion of a run its claim works
	// (completionRecordOf): the report it carries of a phase whose record its role writes, or the
	// test record of a step of the type testing of a role the issue's plan defines, once the
	// workflow core has judged that it takes the completion. Whether a completion must carry a
	// report, or may, is the workflow core's to judge (HANDOFF_REPORT_REQUIRED,
	// HANDOFF_REPORT_UNEXPECTED); a body the daemon writes is held here to the form Dispatch stores
	// (reportInvalid), before anything is written.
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
		// The merger's claim drops its merging task once its issue left merging (supervise's
		// dropPhaseLeft), so its report sent again after the answer was lost serves no run. In
		// verifying, such a report that names the merge the record holds goes on without GitHub
		// (repeatsRecordedMerge), and the workflow core answers it from the merger's receipt.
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
	// One phase's completion is identified by the phase it is of (of: the phase of the run its claim
	// runs or last ran, else the phase its task stands in), the issue's generation and the pass
	// through that phase, with the role, the entry its claim serves and what it reported: the
	// commit and the verdict. A retried call for the same phase is the same fact, also once the
	// completion moved the issue on and its answer was lost: the retry is of the same phase, so it
	// is answered as already received, and the record of a completion the core took is written
	// again under the same key, which Dispatch replays rather than writing a second; the next phase's
	// completion at the same commit (the implementer's retro, standing on its implementing pass's
	// last push) is a different one, since the phase and the role are in the key; and so is a
	// second report of the same phase naming another verdict — the tester's corrected pass or fail —
	// or another commit, since a refusal the workflow core spends is recorded as processed, and a
	// corrected report must not be answered as that refusal's duplicate. The summary and the report
	// are left out on purpose: the first completion is what the workflow core took, and a call that
	// sends another record body under the same key (completionRecord.body) is that completion sent
	// again changed, which Dispatch refuses under the record's key (HANDOFF_RETRY_CHANGED) where the
	// core took the completion, and which is answered as received under a key the core spent on its
	// refusal, since no record holds that key (answerKeyApplied). The completion's summary is in no
	// record body the daemon writes: the tester's record holds its report, and the test record of a
	// step of the type testing of a role the issue's plan defines its head and verdict
	// (planTestingBody). So a call that only rewords the summary is the same completion for every
	// role.
	// The position is read before the fact's own transaction: should the issue move in between, the
	// workflow core judges the completion on the issue as its apply reads it.
	//
	// The run the completion is attributed to is part of the key so that a completion the core
	// refused as of a run that is over, whose key it spends, takes no key of the new run's
	// completion of the same phase with the same report, which would be answered ALREADY_RECORDED
	// and never reach the core: the new run's completion carries the new issue generation and
	// serving run, another key. The tree's generation is part of it for the same reason:
	// re-admission starts a new generation of the tree by bumping only the root's, and restarts a
	// child's worker in the phase it stood in, so a child's completion refused before (while the
	// tree lingered, or while the old gate was closed) would otherwise take the new generation's
	// key. The entry is part of it so that a phase entered again at the same commit takes a key of
	// its own.
	//
	// For an issue with plan rows the pass is the completing task's (completionPosition), and the
	// task is in the key before it, so a new task at pass 0 takes no key an earlier task of the
	// issue used, and two tasks' completions of one role and one pass take two keys.
	//
	// The step a fail names its task's return to (returnTo) ends the key when the completion
	// names one, for the reason the verdict is in it: the core spends its refusal of a step it may
	// not name (RETURN_REFUSED), so the same fail naming another step must be a fact of its own. A
	// completion naming none keeps the key it had before returnTo existed.
	//
	// Who completed is in the key by its role, and by its claim's agent where that is not the role
	// (completionWho): two claims of one issue can hold one role (a second agent of the role runs its
	// step on its own numbered claim, record.PlaceAgents), and the same
	// report from each is a fact of its own, so the core's refusal of the one recorded under the
	// key (HANDOFF_NOT_THE_STEPS_WORKER) never answers the other's completion as its duplicate. A
	// role's own claim keeps the key it had.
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
	var proof *intake.AttestationRead
	githubUnread := false
	if works {
		var goesOn bool
		if proof, goesOn = s.readAttestation(w, r, position, req, role); !goesOn {
			return
		}
		// A completion the route could not read GitHub for says so on its fact
		// (intake.HandoffComplete.GitHubUnread), which the workflow core holds to the record. The
		// implementer's completion of implementing that carries no report is one the core refuses
		// whatever GitHub shows (HANDOFF_REPORT_REQUIRED), so it reads nothing.
		if role == claim.RoleImplementer && stands == phase.Implementing && !position.lingers && req.Report != "" {
			if goesOn, githubUnread = s.implementationPullRequest(w, r, position, req.Commit, eventID); !goesOn {
				return
			}
		}
	}
	// The rating rides the fact as the completion named it, and the workflow core records it where
	// the completion ends the retro and drops it on any other. It is left out of the key as the
	// summary is: the first completion the core took is what stands, so a retry that rates again is
	// answered already received and the first rating stands.
	fact := intake.HandoffComplete{Generation: issue.Generation, Serving: serving, ClaimHolds: notCurrent,
		OwnClaim: ownClaim(*issue, role, grant.Claim), Issue: grant.Issue, Role: role, Claim: grant.Claim, Task: position.task, Place: position.runStep(),
		Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit, GitHubUnread: githubUnread, Report: req.Report,
		PlanRating: rating, ReturnTo: returnTo, Entry: entry, FailedTasks: req.FailedTasks, AttestationRead: proof, Received: receivedAt}
	// A completion that ends with a handoff record is judged by the workflow core before the record
	// is written (workflowcore.Judge), after every read this route makes, so a completion any of
	// them or the core refuses for what the issue holds writes nothing to Dispatch. A refusal is
	// applied and answered as it would be with the record; a completion the core takes is applied
	// nothing yet, and only then is its record written and the fact, which names it, applied under
	// the same key. The requester's stream is waited for and the agents' totals are read once, for
	// both applies (readOnce), so a read that waits out its bound waits once. A server with no
	// workflow core (s.completions nil) judges nothing and writes the record first; every daemon
	// that runs the workflow has one (daemon_api.go).
	//
	// A later input that rule 14c reads and the judgment cannot see, such as a test record's states
	// serial, may change only what a taken report does, never whether it is taken or refused:
	// otherwise the judgment refuses and writes nothing while the apply takes it.
	judged := rec.writes && s.completions != nil
	ctx := r.Context()
	if judged {
		ctx = s.readOnce(ctx, fact)
		judgment, err := s.applyThrough(ctx, "api", eventID, fact, workflowcore.Judge(s.completions, eventID))
		// A copy of this completion that applied after the key was read above makes the judgment a
		// duplicate, or the runner's repeat of its spent key, which is answered as the key read
		// answers it (answerKeyApplied): a changed report is told so.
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

// appliedCompletion is what answerApplied names a completion by: its role, task, phase and pass
// through it and what it reported (received), as completionAlreadyRecorded names them, its
// issue and the word of its handoff record, and notice, which its answer carries where the core
// takes it (verdictNotTaken), nil on every other completion.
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

// answerApplied answers a completion from result, its fact's apply, or err, that apply's failure,
// and answers the roles whose next tasks it started. wrote is the handoff record the route wrote
// before the apply, empty where it wrote none. A core refusal of a completion whose record was
// written came after the core's judgment took it (workflowcore.Judge): another fact changed the
// issue while Dispatch took the record. That refusal names the record and says the workflow did not
// take it, and one line is logged for it, naming the issue and the record, so how often a record is
// left that no step names is counted. A FACT_APPLY_FAILED is not counted so: the same completion
// sent again writes under its key, which Dispatch replays, and the core may take it then, or refuse
// it at its judgment, which then names no record and logs no line, so that record stays named by
// no step.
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
	// The completion is recorded and its transaction committed, so the daemon's read of the pull
	// request of the task whose step completed judges what this phase left; the hook only queues
	// that read, which runs on the daemon's own goroutine, so this answer waits for no GitHub call.
	if s.handoffCompleted != nil && !c.reportedMerge {
		s.handoffCompleted(c.issue, c.task)
	}
	s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{Notice: c.notice})
	return result.Started
}

// answerKeyApplied answers a completion c whose key, eventID, an earlier apply spent: one the key
// read finds applied, and one whose judgment found it applied by a copy that applied after that
// read. A completion whose record the daemon writes (completionRecord.writes) is written to
// Dispatch again under its key where the workflow core took it, with the body the first write
// carried: Dispatch replays the record of the same body, which writes no second record, and
// refuses another body (HANDOFF_RETRY_CHANGED), so a changed copy is told so rather than answered
// as received. Any other answer of that write leaves the answer as received: the completion stands
// whatever Dispatch says now. A key the core spent on its refusal is written nothing, since the
// core judged that completion before any record was written, and a write now would be the first
// record of a completion it refused; so a copy with another body is answered as received there too
// (contract entry 20261220094954).
// A verified merge report is answered with success instead of a handoff retry refusal.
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

// spentOnRefusal reads whether the workflow core spent key, the event key of a completion of issue
// already applied, on its refusal of that completion (workflowcore.SpentOnRefusal).
func (s *server) spentOnRefusal(ctx context.Context, issue, key string) (bool, error) {
	var refused bool
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refused, err = workflowcore.SpentOnRefusal(ctx, tx, issue, key)
		return err
	})
	return refused, err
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

// reportInvalid is the 400 HANDOFF_REPORT_INVALID refusal of report, a report the daemon writes as
// a handoff record, that is not one JSON object, or holds more than dispatch.DispatchHandoffBodyMax
// bytes as Dispatch stores and caps a handoff body (dispatch.StoredHandoffBody); nil where
// Dispatch takes it. It is written before anything is read or recorded, so the same completion,
// corrected, is taken.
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

// ownClaim says token is role's own claim of issue (claim.NewToken), not a numbered agent's: the
// workflow core reads a completion that names no task of such a claim as of the plan's merging
// task.
func ownClaim(issue record.Issue, role claim.Role, token claim.Token) bool {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false
	}
	own, err := claim.NewToken(project, issue.Key, role)
	return err == nil && own == token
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

// returnToRefusal holds a completion's returnTo to its rule, and is nil when the completion
// names none or names one it may. failsAStep is whether the completion fails a step (the verdict
// fail of a tester or of a role of the issue's plan, the roles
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
		return intake.InvalidReturnTo(int64(*req.ReturnTo))
	case !failsAStep:
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "RETURN_TO_NEEDS_FAIL", Message: fmt.Sprintf(
			"%s names returnTo, and only the completion of a step that failed, with the verdict fail, names the step its task returns to: send it again without returnTo; nothing was recorded", what)}
	}
	return nil
}

// claimServes is the run and phase entry a completion from c is of at p's selected task, for the
// immutable role of the run the claim works (stepRole), and, for a completion it attributes to no
// run (serving 0), what the claim holds instead (notCurrent), which the workflow core's refusal of
// that completion names (HANDOFF_NO_RUN). The owed route reads the same answer, so it cannot owe
// work the completion route reads otherwise for its run or entry.
//
// The merger's merge can move its task to verifying before the merger completes it. Such a
// completion is the merge's: the workflow core records it while the issue owes it
// (record.Issue.MergerCompletionOwed, the core's rule 17), keeps its receipt and clears that mark.
// So a merger claim that has retired no run and holds its merging task
// undelivered and unconfirmed (ServingAt's fallback, read at merging) takes the run and the entry
// from that task in verifying, where the task is of the current generation and its entry and the
// merger's run's do not differ (record.EntriesDiffer). The exception reads the held task and its
// entry, never the owed mark: after a completion clears the mark, that task backs a retry while
// the claim still holds it. The retry reaches the completion's idempotency key and is answered
// HANDOFF_ALREADY_RECORDED. Once the claim's next send has dropped that task (supervise's
// dropPhaseLeft), this function answers run 0, and the workflow core answers the retry from the
// merger's receipt of that completion, which this function does not read.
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
// each entry hands the role a task of its own number, and the workflow core's entry rule compares
// the task's against the run's, and the entry is in the completion's key. That rule is not the
// fallback's doing; it is one every completion passes.
//
// The adopted run is the issue's own generation, so the stale-generation refusal never fires for
// it, and the session the handoff record is written under, the implementer's pull-request check
// and the idempotency key, whose run is the issue's generation, are untouched.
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
// run a claim serves reads, supervise.Claim.ServingAt). The workflow core's HANDOFF_NO_RUN refusal
// names the answer itself (intake.HandoffComplete.ClaimHolds), so a change to which held task may
// back a completion cannot leave the 409 describing a rule the route no longer applies.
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
// facts name it by). A branch can hold several, each onto a base of its own, so the completion is
// taken on the task's own pull request among them (taskPullRequest, on the task's base:
// position.base where it has one, else the issue's default branch), whether or not the issue links
// it, and that one says whether the completion goes on.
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
//     its commit (the workflow core's pull_request event).
//
// A completion the workflow refuses whatever GitHub shows reads nothing: the route calls this only
// for one that is not already applied (eventID, its key, read with intake.Applied) and whose tree
// does not linger. It answers whether the completion goes on, false when it wrote the
// answer, and whether it goes on with GitHub unread. Its read counts as HandoffPullRequestCaller's
// (githubrate.WithCaller); its token's request counts as token_mint.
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
				"If %s holds %s, stand on it (`jj -R %s git fetch`, then, if it succeeds, `jj -R %s new %s`), and complete again with a report whose `head` is %s. "+
				"If %s is newer, GitHub did not move the pull request onto your push: carry it with an empty commit of your own (`jj -R %s new --no-edit --insert-after @- -m '%s: carry the pull request to the pushed commit'`), push it, and complete there with a report whose `head` is that new `@-`.",
			pull.Number, issue.GitHubRepo, branch, pull.Head.SHA, commit, pull.Head.SHA, commit, working, working, jjrevset.OneOriginShell(branch), pull.Head.SHA, commit, working, issue.Key))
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

// HandoffPullRequestCaller is the caller kind of implementationPullRequest's GitHub calls, which
// the daemon's rate reading and its github_rate messages count its calls on each installation by.
const HandoffPullRequestCaller = "handoff_pull_request"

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
// the one the report gave nor the current one. Nothing of the claim is read: the task it holds,
// whether a turn confirmed that task and what the claim was left serving decide nothing, since a
// turn names no prompt (Oh My Pi's agent_start carries no delivery id) and the turn match is a
// guess. So a report that gives the current look's id is recorded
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
//   - PLAN_RATING_INPUT: a planRating or a planReason of the wrong form (planRatingOf). A rating
//     of the right form is taken and dropped, as on any completion that does not end a retro: the
//     look rates no plan, and the fact carries no rating (retroRatingOptionalContract).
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
	if _, refusal := planRatingOf(req); refusal != nil {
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
// (servedRetroRun), as intake.RetroReport: the rating of the plan the run ran where the report
// gives one, and nothing else.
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
//     merger sent the work back, when its task, stopped at its merge, started again, when a later
//     version of the plan moved the merge away from its task, or when a next change of the issue
//     started, each named (record.RunRetro.EndedHow). A retro its own report ended is left to the
//     apply, so
//     the same report sent again is answered as already received, as a phase completion's is.
//   - RETRO_AGENT_MISMATCH: the grant is not the claim of the retro's agent (record.RunRetro.Agent).
//   - RETRO_VERDICT_UNEXPECTED: a verdict, which no retro gives: its report rates the plan.
//   - CHECK_WAKE_UNEXPECTED: a wakeAt, which belongs to a production check's pending report.
//   - INVALID_RETURN_TO, RETURN_TO_NEEDS_FAIL: a returnTo (returnToRefusal), since the retro after a
//     close moves the issue nowhere.
//   - PLAN_RATING_INPUT: a rating or a reason of the wrong form (planRatingOf). A report with no
//     rating is taken: it ends the retro, passed, with no rating (retroRatingOptionalContract).
//   - HANDOFF_REPORT_UNEXPECTED: a report, which no retro ends with: its report rates the plan,
//     as the phase path refuses one for a phase that ends with no handoff its role writes.
//
// The report of a retro is taken with a commit or without one, and the commit is recorded nowhere:
// the retro pushes nothing. A plugin before the completion-phase entry (completionPhaseContract)
// reads the implementer in merging, and after the merge in verifying, as in its retro and attaches
// the `@-` its workspace stands on. A plugin from that entry posts a completion with no verdict
// and no commit where the claimed record's completionRetroReport is true and the completion is
// rated, and a plugin from the retro-rating-optional entry (retroRatingOptionalContract) also
// where that record names no completionPhase or a root architect sends it. Every other completion
// takes the plugin's step path, which attaches the commit of the phase the record's
// completionPhase names, or the commit its workspace stands on: so does an unrated completion
// whose record names a phase, and the agent cannot take that commit away. This route recomputes
// the selection from its own
// snapshot, so a retro that began to be served between the record and the completion still reaches
// this report with that phase's commit. The daemon and the plugins do not deploy together, so a
// refusal of the commit would end that retro at its bound with no report. The verdict, the wake
// and the returnTo are each a field the agent gave itself and no plugin attaches (the plugin
// refuses wake_at on its step path before it posts, and sends returnTo only when the agent named
// return_to), so a refusal that names one asks for a change the agent can make.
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

// logRetroNotOpen writes the one log line of a report of grant's retro of run that is refused
// RETRO_NOT_OPEN here, naming the issue, the task of the retro's newest run (record.RetroTaskOf,
// read in its own read-only transaction; "" where that read fails, which the line says) and the run,
// with what ended the retro, so the refused late reports after a release are counted from the log,
// as the workflow's own refusal of a report that reaches the apply is (workflow's retroReported).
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
// its other tasks: the code the workflow core gives a completion of no phase that runs, in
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
