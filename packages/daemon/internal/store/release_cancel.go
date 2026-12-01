package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// This file is the cancel of an idle release that did not finish (CancelIssueRelease), the cancel a
// workspace check makes when it declines the release (DeclineIssueRelease), and the helpers only the
// cancel uses. The release's mark, its rows, its decline's record and its teardown's decisions are
// in idle.go and issue_release.go.

// DroppedWake is what a cancel tells the builder of one claim's resume (ReleaseWokenRow) of the
// claim's wake. Kind, Detail and Task are the wake kind, the detail and the task of the start the
// cancel deleted (dropWakesUnderRelease; record.SuperviseRequest.WakeKind, WakeDetail and Task),
// each "" where the cancel found no start of the wake. Kind is the kind that the start's task was
// rendered with (workflow.WakeTask), and the builder needs that kind to render the task again.
// The claim's newest resume can be the resume of another wake of the claim, of another kind. A
// start that an earlier daemon queued carries no detail, so its task cannot be rendered again
// (retellStarts says why), and the cancel tells its builder no kind, detail or task for that claim.
//
// RetroRun and RetroWake are the marks of a retro Legion runs after a close that the resume
// carries (record.SuperviseRequest.RetroRun and RetroWake). The outbox fences a start that carries
// one on the retro's record rather than on the issue's standing, and finishes every other start of
// an issue that has left the workflow, or whose tree lingers, without acting. So the cancel sets
// them only where the pod is live only because such a retro holds it (retroHoldsPod,
// issueStanding.retroMarks). An issue the ordinary rule reads as live runs again, and the todo
// that took it back ended its retro: a mark there would have the outbox finish the resume as a
// start of a retro that has nothing left to start (the daemon's retroHolds, retroWakeHolds), where
// a resume with none brings the claim back. RetroRun is the run of the issue's open retro after its
// close, which the cancel reads in its own transaction, on the resume of the claim of that retro's
// agent, whether or not the cancel dropped a wake of it, and 0 on every other resume. RetroWake is
// the mark of the wake of the tree root's architect for a finding of such a retro, where the start
// the cancel deleted carried it, beside that start's kind, detail and task; false otherwise.
type DroppedWake struct {
	Kind, Detail, Task string
	RetroRun           uint64
	RetroWake          bool
}

// ReleaseWokenRow builds the outbox row that brings one claim a cancelled release suspended back,
// by its token and with its stored role, at the generation the cancel read of the issue, told
// what the cancel dropped of the claim's wake and the marks of a retro after a close the resume
// carries (DroppedWake). A resume that carries a retro's run names the retro's role in place of
// the stored role, which is the workflow's to choose from that run's plan rows (the daemon's
// releaseResume), so the builder gets the cancel's transaction, ctx and tx, to read them in. It is
// the caller's because the payload is record's to encode, as every row of a release is
// (IdleReleaseRow), and because what of the dropped wake the resume's own task carries is the
// workflow's rule (workflow.CancelledWakeTask).
type ReleaseWokenRow func(ctx context.Context, tx pgx.Tx, token claim.Token, role claim.Role, generation uint64, wake DroppedWake) (IdleReleaseRow, error)

// CancelIssueRelease ends a release that did not finish, in one transaction: the resume of each
// claim this release suspended and still holds is queued, and the mark goes with it. The two are
// one act because either alone is a wrong state of the pod: a mark deleted before the resumes are
// durable leaves those roles `released` in a pod that still stands, with no backstop — a release
// arms one only once its pod is gone — and nothing left to read that says they are owed a
// process, since the next row of the release reads the release as over and the next idle tick
// sees a pod whose claims are suspended. Queueing the resumes rather than relaunching here is what
// makes them durable: the row is the daemon's own record of what the pod is owed, and its lane
// retries it until the role has it back.
//
// woken builds the row that resumes each claim (ReleaseWokenRow). It is told the kind, the detail
// and the task of the wake the cancel dropped for that claim, none for a claim whose wake it did
// not drop, and the marks of a retro after a close where that retro alone holds the pod
// (DroppedWake).
//
// It queues one resume for each claim this release suspended that is still suspended as
// `released`, naming the claim by its token, less a claim whose stop the mark does not record that
// a queued start already brings back (below), and answers the role of each
// (ReleaseCancelled.Resumed): the claims of the mark's set in token order, then the claims whose
// stop the mark does not record that it resumes. A claim another path took over — a close, a
// linger, an operator — is left to that path, which is what the source on the suspension says; one
// an earlier release left `released` is no business of this release, which is why the mark's own
// set and this release's own stops are read, each claim by its token, and never every released
// claim of the issue: two claims can hold one role, and another claim of the role is not this
// release's.
//
// A wake of a claim this release recorded as `released` can come before the release ends, and the
// release goes on then (releaseOvertaken). A cancel can still follow that wake, for another cause:
// a role stop that met a live start or a turn of another role, or an issue that left the workflow.
// Then the pod never goes away, and the wake brings nothing back. So, for each claim of the mark's
// set that is still suspended as `released` and has a wake recorded above the mark's wake_row,
// this transaction deletes those resumes and the starts the wake queued (wakeStartRow, above the
// release's last row), and then queues the claim's resume as above. Those starts have not run: a
// start waits while the release's teardown row is in the outbox (record's outboxInOrder), and
// that row is still there whichever row runs the cancel. So the claim starts once, in the pod it
// was in, with no task that says its pod was released, and no resume is left for a release that
// did not happen. A root architect's entry start and a production check's look of that claim name
// no phase either, but they are work the pod was given, not a wake's start, and they stay. The
// cause of the wake still reaches the claim: a message that Envoy stored or kept arrives in the
// claim's session, and the text of a CI settlement or of the backstop, which reach the claim only
// through the wake's task (workflow's tellChecks tells the claim it woke no message of its own),
// goes to the claim in the cancel's resume.
// The builder is told the kind, the detail and the task of the wake dropped for each claim
// (DroppedWake), and its text says that the release did not finish rather than that the pod came
// back. A cancel made while the project is paused drops no wake of a released role; the paragraph
// on the pause below says why.
//
// Two kinds of role that this release stopped keep the start of their wake. Each such start says
// that the release took the pod, and the release took none, so the cancel tells it in the words of
// a release that did not finish (ReleaseCancelPause.TakenOverWakeTask, retellWakesOf), paused or
// not. The first is a role of the mark's set whose claim a close, a linger or an operator took
// over after its wake: its start is that path's (dropTakenOverWakes), and no cancel resumes it.
// The second is a role whose stop suspended its claim as `released` and did not record it on the
// mark (unrecordedStops): the stop records the role in a transaction of its own after the
// suspension (ReleaseSuspendedClaim), and that record can fail, or the daemon can stop before it.
// A wake of such a role reads as a wake of a role outside the set, which cancels the release
// (releaseOvertaken), and its start is the role's one start, in the pod that stayed: the cancel
// queues no resume of a role whose start is queued for the issue's generation (startQueued, as a
// wake reads it before it takes anything). A role of this kind with no start queued, as where no
// wake of it was taken, is resumed as a role of the set is, or recorded stopped by the pause while
// the project is paused (below): nothing else brings it back, since its stop's row, run again,
// reads the release over, and a pod that stayed arms no backstop. While the claim is still
// `released`, the cancel keeps that wake's resume and makes it pair with release 0, since no
// release took the pod (pairUnrecordedWakesWithNoRelease). Where a close, a linger or an operator
// took that claim over too, its start is that path's, as for a role of the set, and the cancel
// deletes the wake's resume by the same rule (dropTakenOverWakes). A role this release did not
// stop is not told again: one an earlier release left `released` and a wake brought back while
// this release stood. That earlier release did take its pod, so the start's words that its pod was
// released are true.
//
// Beside them it answers whether the release it ended was one that suspends no role
// (ReleaseCancelled.SuspendsNoRole, IdleReleaseMark.SuspendsNoRole, issue_releases.kind): the
// mark's kind, read in the same transaction that reads its id and its suspended set, since the
// cancel reads the mark itself and its caller holds none. The caller needs it to say what it
// cancelled — a release that suspended no role resumes none, so an empty answer there is the
// whole story rather than a release whose claims another path took over.
//
// A cancel made while the project is paused queues no resume (decision 12 of
// dispatch://INFRA-3759): the pause holds every role of the project, and a resume would be a
// start the pause holds anyway. It records each role it would have resumed as stopped by that
// pause instead (stopReleasedForPause), with the pod held and the backstop the stop transaction
// arms, and answers the pause and those roles (ReleaseCancelled.Pause, Stopped). paused is what
// that needs of the workflow and the clock; a paused that carries a backstop without both of its
// rules is refused before the cancel reads anything (ReleaseCancelPause). The pause is project's,
// read by its token (LockOpenPauseByTokenTx; readOpenPauseByToken says why). No production row
// reaches a cancel for another project's issue: a cancel runs from a row of the release, which is
// keyed by its issue, and the daemon's outbox runs only the rows of its own project's keys
// (record's DueRows). It is read after the issue's lock (LockIssueForPause), which this
// transaction takes after the serializer, the one order every writer of a pod hold keeps (decision
// 13). A wake that a role of the mark's set took since the mark stays open in this case: it is the
// launch the pause owes the role, which stopReleasedForPause records as owed (openPodResume), and
// its start runs at the pause's resume. Dropped here, as a cancel drops it while the project runs,
// it would leave the role no launch at all, since this cancel queues no resume. The task of that
// start was written for a session a release stopped, and says that the release took the pod; the
// release took none, and the cancel records the role as stopped by the pause. So this transaction
// rewrites that task as the task of a wake of a role the pause stopped
// (ReleaseCancelPause.WakeTask, retellWakesOf). A wake kept so that was taken while the project ran
// is no wake of the pause yet: no pause holds its resume, and its resume names the newest release
// recorded before the wake, which is not the release it waited for. The cancel makes it a held
// wake of the pause (holdWakesUnderPause): its resume names the pause and release 0, as the resume
// of a wake taken while the project is paused does (decision 15).
//
// An issue the record no longer holds, one that has left the workflow, and one whose tree
// lingers are given no resume at all, and the mark goes all the same: those claims are a close's
// to end. The gate is the one every path that acts on a released pod reads
// (pods.InWorkflowNotLingering), read here inside the cancel's own transaction, because the
// cancel of a release whose issue left the workflow runs beside that issue's close — the close's
// rows are queued above the release's and the teardown answers Unauthorized for the same leave —
// and a resume queued above them supersedes the close: the close's own suspension then finishes
// without acting, its Sandbox is never deleted, and the roles of a done issue run on in it with
// their launcher tokens and `gh` credentials. outOfWorkflow is the workflow's rule for a status
// that takes an issue out of it (record.OutOfWorkflow), which the store does not restate.
//
// The transaction takes the shared serializer before that read, as every other writer of the
// issue's lifecycle does (ReleaseIdleIssue, IssueRelease, IssueSuspension), and the lock rather
// than the read is what holds the gate. A park or a close is one fact transaction that moves the
// issue's status and queues the close's rows together, so without the lock a cancel can read the
// status from before that transaction and still take its resume's id from the sequence after it:
// a resume standing above a close that committed, which is the one order the gate exists to
// refuse. Under the lock the two commit in a line, and neither order leaves that state — a cancel
// that runs first queues its resume below the close's rows, which supersede it, and one that runs
// after reads the issue as left and queues nothing.
//
// The cancel reads the mark `for update`, after the serializer and before it deletes the wakes
// taken under the mark (dropWakesUnderRelease). A take (PodRecords.TakePodWake) locks the same
// mark `for share` before it records its resume. The workflow's takes also hold the serializer,
// but the outbox's delivery take does not, so the mark is the one lock every take shares with the
// cancel. When a take locks the mark first, this read waits until the take commits, and the
// delete then reads the take's resume and drops it. When this read comes first, the take waits
// until this transaction commits, and then finds the mark gone. Without the lock, a take still
// open when the delete runs leaves its resume behind, under a release that did not happen. The
// cancel takes the issue's pause lock and the pause's row after the mark, and before it writes or
// deletes a start or a resume, as a take orders them. It takes them whenever it writes for a role:
// when the mark records a role, and when a stop of the release that the mark does not record is
// still in the outbox (unrecordedStops). So a project's resume, which writes the starts the pause
// holds and the open resumes under the pause's row, never waits for a start or a resume this
// cancel wrote while this cancel waits for that row. PodRecords.TakePodWake gives the whole lock
// order.
func (s *Store) CancelIssueRelease(ctx context.Context, project, issue string, woken ReleaseWokenRow,
	outOfWorkflow func(status string) bool, paused ReleaseCancelPause) (ReleaseCancelled, error) {
	return s.cancelIssueRelease(ctx, project, issue, woken, outOfWorkflow, paused, nil)
}

// DeclineIssueRelease cancels a release whose check declined it, as CancelIssueRelease does, and in
// the same transaction records the decline (recordDecline). The decline is written only where the
// cancel found the release's mark: a check of a release that is over records nothing and tells
// nobody, so a check its lane runs again after the decline committed writes no second row and no
// second message. ReleaseCancelled.Declined says whether it was written, and Told whether its
// message was queued.
func (s *Store) DeclineIssueRelease(ctx context.Context, project, issue string, decline IdleReleaseDecline, woken ReleaseWokenRow,
	outOfWorkflow func(status string) bool, paused ReleaseCancelPause) (ReleaseCancelled, error) {
	if err := decline.check(issue); err != nil {
		return ReleaseCancelled{}, err
	}
	var told bool
	cancelled, err := s.cancelIssueRelease(ctx, project, issue, woken, outOfWorkflow, paused, func(tx pgx.Tx) (err error) {
		told, err = recordDecline(ctx, tx, project, issue, decline)
		return err
	})
	cancelled.Told = told && cancelled.Declined
	return cancelled, err
}

// cancelIssueRelease is CancelIssueRelease, and DeclineIssueRelease where declined is not nil:
// declined runs in the cancel's transaction once the mark is read, before the mark is deleted, and
// only where a mark stood that the cancel may end. Both refuse a paused whose moment is zero, or
// that carries a backstop without both of its rules (checkBackstopRules), before the transaction
// opens, so a refused cancel or decline writes nothing.
func (s *Store) cancelIssueRelease(ctx context.Context, project, issue string, woken ReleaseWokenRow,
	outOfWorkflow func(status string) bool, paused ReleaseCancelPause, declined func(pgx.Tx) error) (ReleaseCancelled, error) {
	if project == "" || issue == "" || woken == nil || outOfWorkflow == nil {
		return ReleaseCancelled{}, errors.New("cancelling a release needs its project, its issue, the row that resumes a claim and the workflow's own rule for a status")
	}
	if paused.At.IsZero() {
		return ReleaseCancelled{}, errors.New("cancelling a release needs the moment a pause's stops would carry (ReleaseCancelPause.At), from the caller's clock")
	}
	if err := paused.checkBackstopRules(); err != nil {
		return ReleaseCancelled{}, err
	}
	var cancelled ReleaseCancelled
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.Serialize(ctx, tx); err != nil {
			return err
		}
		cancelled = ReleaseCancelled{}
		var first, wake, last, recorded int64
		var suspended []string
		var kind string
		var committed bool
		err := tx.QueryRow(ctx, `select suspended, kind, first_row, wake_row, last_row, committed,
			coalesce((select p.id from pod_releases p where p.issue_release_id = issue_releases.id), 0) from issue_releases
			where project = $1 and issue = $2 for update`, project, issue).Scan(&suspended, &kind, &first, &wake, &last, &committed, &recorded)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// A release whose teardown recorded it has taken its pod (ReleaseDecision.PodTaken), and
		// one whose teardown the runtime was authorized to carry out may have taken it
		// (ReleaseDecision.Committed). Nothing undoes that: its teardown finishes it, and no cancel
		// may resume its roles in a pod that is gone.
		if recorded != 0 {
			return fmt.Errorf("the release of %s took its pod and was recorded as release %d, so it cannot be cancelled: its teardown finishes it", issue, recorded)
		}
		if committed {
			return fmt.Errorf("the release of %s was authorized to take its pod, so it cannot be cancelled: its teardown finishes it", issue)
		}
		cancelled.SuspendsNoRole = kind == releaseKindUnowned
		if declined != nil {
			if err := declined(tx); err != nil {
				return err
			}
			cancelled.Declined = true
		}
		claims, err := stillReleasedClaims(ctx, tx, project, issue, suspended)
		if err != nil {
			return err
		}
		stillReleased := releasedTokens(claims)
		// The claims this release stopped whose wake's start, where a wake of them was taken, is the
		// claim's one start: the claims whose stop the mark does not record, and the claims of the
		// set that another path took over. paired are the claims whose stop the mark does not record
		// and that are still `released`; the cancel resumes one of them only where no start of it is
		// queued (below). takenOver are the claims of either set that are not suspended as
		// `released`: another path took it over, or the claim's stop has not run yet. The reads
		// write nothing, so they come before the locks below.
		unrecorded, err := unrecordedStops(ctx, tx, project, issue, first, last, suspended)
		if err != nil {
			return err
		}
		unrecordedReleased, err := stillReleasedClaims(ctx, tx, project, issue, unrecorded)
		if err != nil {
			return err
		}
		paired := releasedTokens(unrecordedReleased)
		var takenOver []string
		for _, token := range slices.Concat(suspended, unrecorded) {
			if !slices.Contains(stillReleased, token) && !slices.Contains(paired, token) {
				takenOver = append(takenOver, token)
			}
		}
		var standing issueStanding
		if len(claims) > 0 || len(unrecordedReleased) > 0 {
			if standing, err = resumeStanding(ctx, tx, issue, outOfWorkflow); err != nil {
				return err
			}
		}
		var held Pause
		var open bool
		if len(suspended) > 0 || len(unrecorded) > 0 {
			// The issue's pause lock and the pause's row come after the mark and before any start
			// or resume is written or deleted, as a take orders them (PodRecords.TakePodWake).
			if err := LockIssueForPause(ctx, tx, issue); err != nil {
				return err
			}
			if held, open, err = LockOpenPauseByTokenTx(ctx, tx, project); err != nil {
				return err
			}
		}
		// A paired claim with a start queued for the issue's generation, its wake's, keeps that
		// start as its one start. One with none, as where no wake of it was taken, joins claims: the
		// cancel resumes it, or records it stopped by the pause while the project is paused, as it
		// does a claim of the set.
		for _, r := range unrecordedReleased {
			queued, err := startQueued(ctx, tx, issue, r.token, r.role, standing.generation)
			if err != nil {
				return err
			}
			if !queued {
				claims = append(claims, r)
			}
		}
		// Each of those claims is told in the words of a release that did not finish. The retell
		// comes before dropTakenOverWakes deletes the resume that the retell reads as the wake
		// taken under the mark. The resume of a paired claim stays, and it pairs with release 0
		// from here on, whether the project runs or is paused (pairUnrecordedWakesWithNoRelease).
		if err := retellWakesOf(ctx, tx, project, issue, slices.Concat(takenOver, paired), wake, last, paused.TakenOverWakeTask); err != nil {
			return err
		}
		if err := pairUnrecordedWakesWithNoRelease(ctx, tx, project, issue, paired, wake); err != nil {
			return err
		}
		if err := dropTakenOverWakes(ctx, tx, project, issue, takenOver, wake); err != nil {
			return err
		}
		if len(claims) > 0 && open && standing.live {
			if err := stopReleasedForPause(ctx, tx, project, issue, held, claims, standing, paused); err != nil {
				return err
			}
			if err := holdWakesUnderPause(ctx, tx, project, issue, stillReleased, wake, held.ID); err != nil {
				return err
			}
			if err := retellWakesOf(ctx, tx, project, issue, stillReleased, wake, last, paused.WakeTask); err != nil {
				return err
			}
			cancelled.Pause = held.ID
			for _, r := range claims {
				cancelled.Stopped = append(cancelled.Stopped, r.role)
			}
			return deleteIssueRelease(ctx, tx, project, issue)
		}
		dropped, err := dropWakesUnderRelease(ctx, tx, project, issue, stillReleased, wake, last)
		if err != nil {
			return err
		}
		if !standing.live {
			claims = nil
		}
		for _, r := range claims {
			row, err := woken(ctx, tx, r.token, r.role, standing.generation, standing.retroMarks(r, dropped[r.token]))
			if err != nil {
				return err
			}
			if _, err := insertOutboxRow(ctx, tx, project, issue, row); err != nil {
				return err
			}
			cancelled.Resumed = append(cancelled.Resumed, r.role)
		}
		return deleteIssueRelease(ctx, tx, project, issue)
	})
	if err != nil {
		return ReleaseCancelled{}, fmt.Errorf("cancel the release of %s: %w", issue, err)
	}
	return cancelled, nil
}

// ReleaseCancelPause is what a cancel made while the project is paused needs beside the store
// (decision 12 of dispatch://INFRA-3759): the moment the stops it records, the pod's hold and a
// backstop's due time are stamped with (At, the caller's clock), the backstop the stop transaction
// arms (the idle release's backstop_minutes; zero arms none, as where the deployment releases no
// pod), which claim it arms it for, read in the cancel's transaction (BackstopTarget, the
// workflow's workflow.BackstopTargetAt), and whether a worker's claim gets a backstop
// (GetsBackstop), neither of which the store restates. BackstopTarget is given the issue's key and
// answers a role, "" for none, and the token of the claim: the owner's, the architect's, at a step
// or a retro of its own, its acceptance among them, armed whatever run it serves;
// elsewhere the claim the record gives the step of the open phase's role, which can be a keyed
// agent's beside the role's own claim. At is required of every cancel, since whether the project
// is paused is read inside the cancel's own transaction; a cancel made while the project runs reads
// nothing else of it. For the same reason a cancel whose Backstop is above zero needs both rules,
// BackstopTarget and GetsBackstop, and one that lacks either is refused, naming the rule it lacks,
// before it reads or writes anything (checkBackstopRules): the release stays marked and no stop,
// hold or backstop is recorded. Such a cancel would otherwise arm no backstop for a claim that gets
// one, in silence.
//
// GetsBackstop answers, through tx, whether c, a released claim of the worker of the phase at that
// its issue stands at, with stepRole the role of its running step, gets a backstop: the rule a
// release's backstop reads (internal/daemon's getsBackstop, record.PhaseOwed), which reads the
// workflow's record of the claim's role and which this package cannot import (IdleRecords says
// why). That rule reads the run and the entry c serves from the whole claim, as the owed answer
// reads them (supervise.Claim.ServingAt), so the cancel reads no run of its own and asks it
// whatever run the claim was left serving: a fresh claim whose first task of the issue's run is
// not yet delivered serves that task's run and owes its phase. A worker that owes its phase
// nothing gets no backstop (dispatch://INFRA-2746 R1), since a backstop would wake it to do
// nothing, but for the two kinds of claim that rule keeps, each holding a task of the issue's run
// and phase that no turn has confirmed, which waits for the claim to come back: internal/daemon's
// getsBackstop is their one statement. The owner's claim is no phase's worker, and it is not asked.
//
// WakeTask is the workflow's rule for the task of a wake the cancel keeps (workflow.PausedWakeTask):
// it answers, from the wake kind and the detail the wake's start carries
// (record.SuperviseRequest.WakeKind and WakeDetail) and the task it carries now, the task that
// start carries from now on. The store does not restate the wake's words. nil rewrites no task.
//
// TakenOverWakeTask is the workflow's rule for the task of a wake's start that every cancel keeps,
// paused or not, for a role this release stopped and no cancel resumes: a role whose claim a
// close, a linger or an operator took over after the wake, and a role whose stop the mark does not
// record (workflow.TakenOverWakeTask, CancelIssueRelease). It answers, from the wake kind, the
// detail and the task the start carries, the task that start carries from now on. nil rewrites
// no task.
type ReleaseCancelPause struct {
	At                time.Time
	Backstop          time.Duration
	BackstopTarget    func(ctx context.Context, tx pgx.Tx, issue string) (claim.Role, claim.Token, error)
	GetsBackstop      func(ctx context.Context, tx pgx.Tx, at phase.Phase, stepRole claim.Role, generation uint64, c supervise.Claim) (bool, error)
	WakeTask          func(kind, detail, task string) string
	TakenOverWakeTask func(kind, detail, task string) string
}

// checkBackstopRules refuses a cancel that carries a backstop with no rule of who arms it: a
// Backstop above zero with BackstopTarget or GetsBackstop nil. The error names each rule that is
// missing. A cancel with no backstop reads neither rule, and needs neither.
func (p ReleaseCancelPause) checkBackstopRules() error {
	if p.Backstop <= 0 {
		return nil
	}
	var missing []string
	if p.BackstopTarget == nil {
		missing = append(missing, "ReleaseCancelPause.BackstopTarget, the workflow's rule of which claim a backstop of an issue's pod is armed for")
	}
	if p.GetsBackstop == nil {
		missing = append(missing, "ReleaseCancelPause.GetsBackstop, the rule of whether that worker gets a backstop")
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("cancelling a release with a backstop of %s needs %s", p.Backstop, strings.Join(missing, ", and "))
}

// ReleaseCancelled is what one cancel of a release did (CancelIssueRelease). Resumed are the roles
// it queued a resume for, and SuspendsNoRole whether the release was one that suspends no role.
// Stopped are the roles it recorded stopped by the project's open pause in place of resuming
// them, and Pause that pause; Pause is 0 where the cancel recorded no role stopped: while the
// project runs, and while it is paused where the cancel found no role to resume. A cancel that
// met a pause resumes none. Declined is whether a decline found the release's mark and recorded
// the decline (DeclineIssueRelease), and Told whether it queued the decline's message, which a
// decline that found the work on record does not; a cancel answers false for both.
type ReleaseCancelled struct {
	Resumed        []claim.Role
	SuspendsNoRole bool
	Pause          int64
	Stopped        []claim.Role
	Declined       bool
	Told           bool
}

// stopReleasedForPause records, for a cancel made while held is open, each role the release had
// stopped as stopped by that pause, through RecordPauseStopTx, the writer the stop transaction
// records a role the pause stops by (internal/daemon's projectPause.stopTx, decision 6 of
// dispatch://INFRA-3759): its stop, owing a launch where a wake taken since the release already
// owes it one (openPodResume); on the first record of its stop, the pod's hold, whatever the
// pod's other roles do, as the stop transaction holds it while its pause stands: an update round
// past its bound or an idle rule would otherwise take a pod that holds the stopped roles'
// unpushed work; and, for the claim BackstopTarget names, read once for the cancel, its backstop,
// which the record arms only where the stop owes no launch. That claim is the owner's at a step or
// a retro of its own, its acceptance among them, armed whatever run it served last; elsewhere the
// claim of the open phase's worker, at step the claim record.WorkerClaim gives the step, so two
// claims of one issue can hold one role and the one that works no step gets none, and that
// worker's claim gets one only where ReleaseCancelPause.GetsBackstop says so (told the issue's
// phase and the role of its running step, issueStanding.stepRole, of its whole claim, ClaimTx,
// since the run and the entry it serves, supervise.Claim.ServingAt's, and the task it holds are
// read from what releasedRole does not carry). A paused cancel with a backstop always carries both
// rules, BackstopTarget and GetsBackstop: the cancel refused one that lacks either before its
// transaction (checkBackstopRules). A wake taken since is left open: it is the launch the claim is
// owed, and its start row runs at the resume. The caller holds the issue's lock and held's row for
// share.
func stopReleasedForPause(ctx context.Context, tx pgx.Tx, project, issue string, held Pause, claims []releasedRole,
	standing issueStanding, paused ReleaseCancelPause) error {
	at := paused.At.UTC()
	var target claim.Role
	var worker claim.Token
	if paused.Backstop > 0 {
		var err error
		if target, worker, err = paused.BackstopTarget(ctx, tx, issue); err != nil {
			return fmt.Errorf("read the claim a backstop of %s's pod is armed for: %w", issue, err)
		}
	}
	for _, r := range claims {
		_, _, owed, err := openPodResume(ctx, tx, project, issue, r.token)
		if err != nil {
			return err
		}
		rec := PauseStopRecord{Pause: held, Stop: PauseStopClaim{Claim: r.token, Tree: r.tree, Issue: issue,
			Role: r.role, Generation: r.generation}, At: at, LaunchOwed: owed, HoldPod: true}
		if !owed && target != "" && worker != "" && r.token == worker {
			gets := target == claim.RoleArchitect
			if !gets {
				c, err := ClaimTx(ctx, tx, r.token)
				if err != nil {
					return err
				}
				if gets, err = paused.GetsBackstop(ctx, tx, standing.phase, standing.stepRole, standing.generation, c); err != nil {
					return err
				}
			}
			if gets {
				rec.Backstop = &PodWakeBackstop{Project: project, Issue: issue, Claim: r.token, Role: r.role, ArmedAt: at, DueAt: at.Add(paused.Backstop)}
			}
		}
		if _, err := RecordPauseStopTx(ctx, tx, rec); err != nil {
			return err
		}
	}
	return nil
}

// holdWakesUnderPause makes each wake that a paused cancel keeps a held wake of pause
// (CancelIssueRelease): each resume of one of claims above wake, the mark's wake_row, that no
// pause holds. Such a wake was taken while the project ran. Its resume names the newest release
// recorded before the wake (LatestPodRelease), and that release is not the release the wake
// waited for, so the records would count a pod's return for a release that did not take that
// pod. The cancel keeps the wake as the launch that the pause owes the claim, so its resume now
// names the pause and release 0, as every held wake's resume does
// (pod_resumes_held_wake_pairs_with_no_release, decision 15 of dispatch://INFRA-3759). Its kind,
// its times and its seen release stay. These are the resumes that dropWakesUnderRelease deletes
// while the project runs. claims are the tokens of the claims of the mark's set that are still
// suspended as `released` (stillReleasedClaims). The cancel reads those tokens once and gives the
// same tokens to each of its acts on them.
func holdWakesUnderPause(ctx context.Context, tx pgx.Tx, project, issue string, claims []string, wake, pause int64) error {
	if len(claims) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update pod_resumes set pause_id = $5, release_id = 0
		where project = $1 and issue = $2 and id > $3 and claim = any($4) and pause_id is null`,
		project, issue, wake, claims, pause); err != nil {
		return fmt.Errorf("make the wakes taken while the release of %s stood held wakes of pause %d: %w", issue, pause, err)
	}
	return nil
}

// unrecordedStops are the tokens of the claims of the stops of the release whose rows run from
// first to last (issue_releases.first_row and last_row) that are still in the outbox, less the
// claims the mark records (suspended): the claims this release stopped, or is still to stop, that
// its mark does not name. A stop's row names its claim (record.SuperviseRequest.Claim); a row an
// earlier daemon queued names none, and stands for each claim of the issue that holds its role, the
// set such a row stopped then. A stop's row leaves the outbox only once its stop has recorded its
// claim on the mark (ReleaseSuspendedClaim), since that record is the row's last act and its error
// fails the row. So a claim whose stop suspended it as `released` and whose record failed, or did
// not run before the daemon stopped, is here, and so is a claim whose stop has not run yet, which
// is live and has no wake to tell again. A claim an earlier release left `released` is not: this
// release queued no stop for a claim that was not live.
func unrecordedStops(ctx context.Context, tx pgx.Tx, project, issue string, first, last int64, suspended []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct t.token from outbox o
		cross join lateral (select o.payload->>'claim' as token where coalesce(o.payload->>'claim', '') <> ''
			union all select c.token from claims c where coalesce(o.payload->>'claim', '') = ''
				and c.project = $5 and c.issue = o.issue and c.role = o.payload->>'role') t
		where o.issue = $1 and o.id between $2 and $3 and o.kind = 'supervise' and o.payload->>'op' = 'release'
			and not (t.token = any(coalesce($4::text[], '{}')))
		order by 1`, issue, first, last, suspended, project)
	if err != nil {
		return nil, fmt.Errorf("read the stops of the release of %s that its mark does not record: %w", issue, err)
	}
	tokens, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the stops of the release of %s that its mark does not record: %w", issue, err)
	}
	return tokens, nil
}

// retellWakesOf rewrites the task of each start of one of claims above last, the release's last
// row, that has a wake's own shape (wakeStartRow) and whose claim has a resume above wake, the
// mark's wake_row (startNamesClaim: by its role, for a start an earlier daemon queued naming no
// claim). It renders the task again from the wake kind and the detail the start carries
// (record.SuperviseRequest.WakeKind and WakeDetail), which are what its task was rendered with,
// and from the task the start carries now. The claim's resume shows only that a wake of the claim
// was taken under the mark: its newest resume can be another wake's, of another kind. A start of
// a claim with no such resume is no wake's, and keeps its task. A root architect's entry start and
// a production check's look are no wake's start, and keep their task too. It is the statement of
// both retells of a cancel (CancelIssueRelease): a paused cancel's, of the wakes it keeps for the
// claims of the set still released (ReleaseCancelPause.WakeTask), and every cancel's, of the
// claims this release stopped that no cancel resumes (ReleaseCancelPause.TakenOverWakeTask).
// retellStarts writes the new tasks, and a nil retell writes nothing.
func retellWakesOf(ctx context.Context, tx pgx.Tx, project, issue string, claims []string, wake, last int64,
	retell func(kind, detail, task string) string) error {
	if retell == nil || len(claims) == 0 {
		return nil
	}
	return retellStarts(ctx, tx, issue, retell, `join lateral (select 1 from pod_resumes r where r.project = $1 and r.issue = $2 and r.id > $3
			and `+startNamesClaim("r.claim", "r.role")+` limit 1) woken on true
		where outbox.issue = $2 and outbox.id > $5 and `+wakeStartRow+` and `+startNamesClaimIn("$4::text[]"),
		project, issue, wake, claims, last)
}

// issueStanding is what a cancel reads of its issue before it queues a resume (resumeStanding),
// and what a start that has just stored a claim of it reads (StandsInWorkflow): the generation the
// resume names, the phase and the role of its running step, whose worker a paused cancel may arm a
// backstop for (ReleaseCancelPause.GetsBackstop decides), whether the issue and its tree root are
// both still the workflow's to run (pods.InWorkflowNotLingering), and what of a retro after a
// close its resumes carry (retroMarks). retroOnly is whether the pod is live only because such a
// retro holds it (retroHoldsPod), the issue or its root having left the workflow or lingering.
// retroRun and retroAgent are the run of the issue's open retro after its close and the claim of
// that retro's agent, 0 and "" where none is open.
type issueStanding struct {
	generation uint64
	phase      phase.Phase
	stepRole   claim.Role
	live       bool
	retroOnly  bool
	retroRun   uint64
	retroAgent claim.Token
}

// resumeStanding is issue's standing as a cancel reads it. An issue or a root the record no
// longer holds is not live. A pod a retro after a close holds (retroHoldsPod) is live, as the pod
// gate reads it. The same statement reads the issue's open retro after its close, the record the
// resume of that retro's agent takes its run from (retroMarks): an issue holds one at most, and
// were there two, the newest run's is the one read, as record.Postgres.OpenRetroOfIssue reads it.
func resumeStanding(ctx context.Context, tx pgx.Tx, issue string, outOfWorkflow func(status string) bool) (issueStanding, error) {
	return readIssueStanding(ctx, tx, issue, outOfWorkflow, "")
}

// StandsInWorkflow is whether issue and its tree root are both still the workflow's to run
// (pods.InWorkflowNotLingering), read in tx with both rows locked for share. A start that has just
// stored a claim of issue asks it in a transaction of its own (the daemon's outbox): a leave or a
// linger reads the issue's claims after it writes the issue's or the root's row, in its own READ
// COMMITTED transaction, so this read waits for one that wrote its row and has not committed, and
// one that writes its row after this read reads the claims after the stored claim committed. An
// issue the record no longer holds does not stand. A pod a retro after a close holds
// (retroHoldsPod) stands, as the pod gate reads it.
func StandsInWorkflow(ctx context.Context, tx pgx.Tx, issue string, outOfWorkflow func(status string) bool) (bool, error) {
	standing, err := readIssueStanding(ctx, tx, issue, outOfWorkflow, " for share of i, root")
	if err != nil {
		return false, fmt.Errorf("read whether %s stands in the workflow: %w", issue, err)
	}
	return standing.live, nil
}

// readIssueStanding reads issue's standing (issueStanding), with lock appended to its select
// (empty, or a row lock clause on i and root). An issue or a root the record no longer holds is
// not live.
func readIssueStanding(ctx context.Context, tx pgx.Tx, issue string, outOfWorkflow func(status string) bool, lock string) (issueStanding, error) {
	var generation, retroRun int64
	var issuePhase, stepRole, status, rootPhase, rootStatus, retroAgent string
	var lingering, rootLingering, retroHolds bool
	err := tx.QueryRow(ctx, `select i.generation, i.phase, `+issueStepRoleColumn+`, i.status, i.linger_until is not null,
		root.phase, root.status, root.linger_until is not null, `+retroHoldsPod+`,
		coalesce(open_retro.generation, 0), coalesce(open_retro.agent, '')
		from issues i join issues root on root.key = i.tree
		left join lateral (select generation, agent from run_retros
			where issue = i.key and opened_at is not null and ended_at is null
			order by generation desc limit 1) open_retro on true
		where i.key = $1`+lock, issue).Scan(
		&generation, &issuePhase, &stepRole, &status, &lingering, &rootPhase, &rootStatus, &rootLingering, &retroHolds, &retroRun, &retroAgent)
	if errors.Is(err, pgx.ErrNoRows) {
		return issueStanding{}, nil
	}
	if err != nil {
		return issueStanding{}, fmt.Errorf("read %s and its tree root: %w", issue, err)
	}
	own := pods.Standing{Phase: phase.Phase(issuePhase), Status: status, Lingers: lingering}
	root := pods.Standing{Phase: phase.Phase(rootPhase), Status: rootStatus, Lingers: rootLingering}
	ordinary := pods.InWorkflowNotLingering(own, root, outOfWorkflow)
	own.RetroHolds = retroHolds
	live := pods.InWorkflowNotLingering(own, root, outOfWorkflow)
	return issueStanding{generation: uint64(generation), phase: phase.Phase(issuePhase), stepRole: claim.Role(stepRole), live: live,
		retroOnly: live && !ordinary, retroRun: uint64(retroRun), retroAgent: claim.Token(retroAgent)}, nil
}

// retroMarks is wake, what the cancel dropped of r's wake, with the marks of a retro after a close
// that r's resume carries (DroppedWake.RetroRun and RetroWake). Where the pod is live only because
// such a retro holds it, the resume of the claim of the agent of the issue's open retro carries
// that retro's run, read from the record whether or not the cancel dropped a wake of the agent, and
// the resume of the tree root's architect keeps the dropped start's mark of a retro's wake. Where
// the pod is live by the ordinary rule, as for an issue a todo took into its next run, which ended
// its retro, no resume carries a mark.
func (s issueStanding) retroMarks(r releasedRole, wake DroppedWake) DroppedWake {
	if !s.retroOnly {
		wake.RetroWake = false
		return wake
	}
	if r.token == s.retroAgent {
		wake.RetroRun = s.retroRun
	}
	return wake
}

// releasedRole is one claim a release suspended that is still suspended as `released`: the claim
// a cancel resumes by its token, or records stopped by the pause, with what that record names of
// the claim.
type releasedRole struct {
	token      claim.Token
	tree       string
	role       claim.Role
	generation uint64
}

// stillReleasedClaims are the claims among suspended, the tokens of the claims a release's own
// stops suspended (issue_releases.suspended), or of the claims its stops that the mark does not
// record stopped (unrecordedStops), that are still suspended as `released`, in token order. Two
// claims of one issue can hold one role (record.WorkerClaim), and only the ones the release
// suspended are its to resume: another claim of the role an earlier release left released is not.
func stillReleasedClaims(ctx context.Context, tx pgx.Tx, project, issue string, suspended []string) ([]releasedRole, error) {
	if len(suspended) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select token, tree, role, generation from claims where project = $1 and issue = $2
		and token = any($3) and state = 'suspended' and suspended_by = 'released' order by token`,
		project, issue, suspended)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []releasedRole
	for rows.Next() {
		var r releasedRole
		var token, role string
		var generation int64
		if err := rows.Scan(&token, &r.tree, &role, &generation); err != nil {
			return nil, err
		}
		r.token, r.role, r.generation = claim.Token(token), claim.Role(role), uint64(generation)
		claims = append(claims, r)
	}
	return claims, rows.Err()
}

// releasedTokens is the token of each of claims, as the claim and pod tables hold it.
func releasedTokens(claims []releasedRole) []string {
	tokens := make([]string, 0, len(claims))
	for _, r := range claims {
		tokens = append(tokens, string(r.token))
	}
	return tokens
}

// dropTakenOverWakes deletes the resumes of the wakes taken under the mark (above wake, the mark's
// wake_row) of each of takenOver: the claims this release stopped that are not suspended as
// `released` (CancelIssueRelease). One rule holds for the claims of the mark's suspended set and
// for the claims whose stop the mark does not record (unrecordedStops). A close, a linger or an
// operator took such a claim over after the wake. A claim whose stop has not run yet is among them
// too, but its claim is live, so no wake of it was taken and the delete finds nothing of it. The
// release did not finish, so no pod of it went away, and such a resume is no pod's return. Left
// behind, it would pair with the newest release recorded before the wake, and the records would
// count a pod return for a release that did not take that pod. With no first turn it would also be
// warned and recorded stuck, and it would refuse the claim's next wake until a later release closed
// it. The wake's own start stays: it is the start of the path that took the claim over. It
// finishes without acting under a close or a linger (decision 10 of dispatch://INFRA-3759), and it
// waits for an operator's resume under an operator's suspension. The cancel has already told that
// start in the words of a release that did not finish (retellWakesOf), which read this resume as
// the wake taken under the mark before this delete.
//
// A pause's owed launch is kept whole (kind pods.WakePause). The stop transaction of a project's
// pause takes it for a role whose launch the pause owes (internal/daemon's projectPause.stopTx),
// and the pause's resume runs its start. That resume is the record that the pause still owes the
// launch (openPodResume), which no cancel of a release settles. A cancel calls this with the
// issue's pause lock and the pause's row held (CancelIssueRelease).
func dropTakenOverWakes(ctx context.Context, tx pgx.Tx, project, issue string, takenOver []string, wake int64) error {
	if len(takenOver) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `delete from pod_resumes where project = $1 and issue = $2 and id > $3 and claim = any($4)
		and kind <> $5`, project, issue, wake, takenOver, pods.WakePause); err != nil {
		return fmt.Errorf("delete the wakes taken while the release of %s stood of claims another path took over: %w", issue, err)
	}
	return nil
}

// pairUnrecordedWakesWithNoRelease makes each resume of one of paired above wake, the mark's
// wake_row, that no pause holds pair with release 0. paired are the claims of this release's stops
// that its mark does not record (unrecordedStops) and that are still suspended as
// `released` (CancelIssueRelease). A wake of such a claim was taken while the release stood, so
// its resume names the newest release recorded before the wake (LatestPodRelease). This release
// took no pod, so the wake is no release's return. Left as it is, the records would count a pod
// return for a release that did not take that pod. Unlike dropTakenOverWakes, this keeps the
// resume. The cancel queues no resume of such a claim while the wake's start is queued
// (CancelIssueRelease), so that start is the claim's one start, and it resumes the claim in the pod
// that stayed. The stuck warning and the claim's first turn read the resume. Its kind, its times
// and its seen release stay. A resume of release 0 that no pause holds is the resume of no
// release, as the first wake of an issue that no release took is, and the stranded report leaves
// it out (UnfinishedPodResumesTx). A held wake already pairs with release 0, and this leaves it as
// it is. A cancel calls this whether the project runs or is paused (CancelIssueRelease).
//
// A claim whose stop the mark does not record and that a close, a linger or an operator
// took over is not one of paired. Its wake's start finishes without acting, or waits for an
// operator's resume, so the claim takes no first turn from it. A kept resume would then be warned
// and recorded stuck, and it would refuse the claim's next wake. The cancel deletes that resume
// instead (dropTakenOverWakes).
func pairUnrecordedWakesWithNoRelease(ctx context.Context, tx pgx.Tx, project, issue string, paired []string, wake int64) error {
	if len(paired) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update pod_resumes set release_id = 0
		where project = $1 and issue = $2 and id > $3 and claim = any($4) and pause_id is null`,
		project, issue, wake, paired); err != nil {
		return fmt.Errorf("pair the wakes taken while the release of %s stood of claims its mark does not record with no release: %w", issue, err)
	}
	return nil
}

// dropWakesUnderRelease deletes what a wake of each of claims left while the release stood: the
// claim's resumes above wake, the mark's wake_row, and the starts of that claim above last, the
// release's last row, that have a wake's own shape (wakeStartRow, startNamesClaim). A root
// architect's entry start and a production check's look are no wake's start: they stay, and their
// tasks are not the wake's. A claim with no such resume keeps every start it has, since no wake of
// it was taken under the mark. A cancel calls it before it queues its own resumes
// (CancelIssueRelease). claims are the tokens of the claims of the mark's set that are still
// suspended as `released`, as for holdWakesUnderPause.
//
// It answers, for each claim whose wake it dropped, the wake kind, the detail and the task of the
// start it deleted, the newest of each, with that start's mark of a retro's wake of the tree
// root's architect (record.SuperviseRequest.RetroWake), which the cancel hands its builder
// (DroppedWake) where that retro alone holds the pod (issueStanding.retroMarks). The kind is the
// start's own (record.SuperviseRequest.WakeKind), the kind its task was rendered with: the builder
// renders that task again (workflow.CancelledWakeTask), and the deleted resume can be another
// wake's, of another kind. A claim it dropped nothing of is not in the answer, and reads as the
// zero DroppedWake. So does a claim whose resume it deleted with no start, and a claim whose
// deleted start an earlier daemon queued, which carries a task and no detail (retellStarts says
// why): its resume then carries no task of the wake. The transaction logs why once it commits, and
// the line carries the deleted task, since the row is gone (logStartWithoutDetail).
func dropWakesUnderRelease(ctx context.Context, tx pgx.Tx, project, issue string, claims []string, wake, last int64) (map[claim.Token]DroppedWake, error) {
	if len(claims) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `with woken as (
			delete from pod_resumes where project = $1 and issue = $2 and id > $3 and claim = any($4) returning id, claim, role),
		started as (
			delete from outbox using woken w where outbox.issue = $2 and outbox.id > $5 and `+wakeStartRow+`
				and `+startNamesClaim("w.claim", "w.role")+`
			returning outbox.id, w.claim as claim, outbox.payload->>'wakeKind' as kind,
				coalesce(outbox.payload->>'task', '') as task, outbox.payload->>'wakeDetail' as detail,
				coalesce((outbox.payload->>'retroWake')::boolean, false) as retro_wake)
		select w.claim, w.role, coalesce(s.kind, ''), coalesce(s.id, 0), coalesce(s.task, ''), s.detail, coalesce(s.retro_wake, false)
		from woken w left join started s on s.claim = w.claim
		order by w.id desc, s.id desc`,
		project, issue, wake, claims, last)
	if err != nil {
		return nil, fmt.Errorf("delete the wakes taken while the release of %s stood: %w", issue, err)
	}
	defer rows.Close()
	dropped := map[claim.Token]DroppedWake{}
	for rows.Next() {
		var token, role string
		var start int64
		var detail *string
		var got DroppedWake
		if err := rows.Scan(&token, &role, &got.Kind, &start, &got.Task, &detail, &got.RetroWake); err != nil {
			return nil, fmt.Errorf("delete the wakes taken while the release of %s stood: %w", issue, err)
		}
		if _, seen := dropped[claim.Token(token)]; seen {
			continue
		}
		switch {
		case got.Task != "" && detail == nil:
			logStartWithoutDetail(ctx, issue, start, role, got.Kind, got.Task, "the cancel's resume carries no task of that wake")
			got = DroppedWake{}
		case detail != nil:
			got.Detail = *detail
		}
		dropped[claim.Token(token)] = got
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("delete the wakes taken while the release of %s stood: %w", issue, err)
	}
	return dropped, nil
}
