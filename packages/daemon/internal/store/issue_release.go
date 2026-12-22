package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// IssueReleased is one release of an issue's pod no claim owns, as its issue_release outbox row
// names it: the run it released (the issue's generation and its tree root's) and the row. It is the
// release's counterpart to IssueClose, and differs in what it authorizes: a close acts on an issue
// the workflow has taken out, a release on an issue that is still in it.
type IssueReleased struct {
	Issue, Tree                     string
	IssueGeneration, TreeGeneration uint64
	Row                             int64
}

// ReleaseAct is what one row of a release may do, which the store decides and the row's executor
// carries out.
type ReleaseAct int

const (
	// ReleaseOver: the row's own release is over. Either no mark stands — it finished, or a row
	// of it cancelled it — or the mark that stands names another release's rows and not this one.
	// Such a row does nothing: the pod it would act on is not the pod it was queued for.
	ReleaseOver ReleaseAct = iota
	// ReleaseCancel: the release is cancelled. The caller carries the cancel out
	// (CancelIssueRelease): the mark goes, and the pod stays. The mark stands until that call, so a
	// cancel that does not finish is read again by the row's retry rather than lost.
	ReleaseCancel
	// ReleaseActs: the row acts.
	ReleaseActs
)

// String is the act's name in a log line.
func (a ReleaseAct) String() string {
	switch a {
	case ReleaseOver:
		return "over"
	case ReleaseCancel:
		return "cancel"
	case ReleaseActs:
		return "acts"
	}
	return "unknown"
}

// ReleaseCause is why a release was cancelled, as the store read it. It is the store's answer
// and not the row's, because one cause reaches the daemon through two rows — the workspace check
// and the teardown both read releaseOvertaken — and the records a deployment groups by reason
// (workflow.IdleHold) must name what happened rather than which row happened to read it.
type ReleaseCause int

const (
	// ReleaseCauseNone: the decision is not a cancel.
	ReleaseCauseNone ReleaseCause = iota
	// ReleaseCauseOvertaken: the pod was given work after its release was marked — a claim of it
	// started, resumed or holds a process, or a task, notice, message or start reached a role of it.
	ReleaseCauseOvertaken
	// ReleaseCauseUnauthorized: the issue started verifying, left the workflow, its run moved
	// on, its tree lingers, or its cleanup is reserved.
	ReleaseCauseUnauthorized
	// ReleaseCausePaused: the project is paused at the release's workspace check. The pause deletes
	// no pod, so the release is cancelled before its teardown (IssueReleaseCheck).
	ReleaseCausePaused
	// ReleaseCausePauseStopped: a stop of a project's pause covers the pod the release's teardown
	// takes, and the release's workspace check did not read every head of that pod's disk clean.
	// Only the commit decides it, reading the stops in its own transaction (CommitIssueRelease's
	// PauseStopFence), so a stop ended `stopped` before the commit, or one still open, whose end
	// has not landed, cancels the release.
	ReleaseCausePauseStopped
)

// String is the cause's name in a log line or a test's message. The hold the daemon records for
// a cause is the daemon's own mapping (releaseHold), not this name.
func (c ReleaseCause) String() string {
	switch c {
	case ReleaseCauseOvertaken:
		return "overtaken"
	case ReleaseCauseUnauthorized:
		return "unauthorized"
	case ReleaseCausePaused:
		return "paused"
	case ReleaseCausePauseStopped:
		return "pause_stopped"
	}
	return "none"
}

// ReleaseDecision is what the store decided about one row of a release: its act, the cause of a
// cancel and the release's own id.
// PodTaken is whether the release has taken its pod: its teardown recorded the release, and that
// record names the release's mark (pod_releases.issue_release_id, RecordPodRelease). The teardown
// records it once the runtime has answered the teardown without an error, and before its own
// later step, the clear of the mark. Only the teardown answers it (IssueRelease), always with
// ReleaseActs: the teardown that runs again then finishes the step that is left and does not ask
// the runtime again. A step of the runtime that fails after the pod is gone leaves no record; the
// commit below is what keeps such a release from being cancelled.
//
// Committed is whether the release's teardown was authorized to take the pod and has not recorded
// it yet (issue_releases.committed, CommitIssueRelease): the runtime's own read answered
// ReleaseActs under the pod's launch turn, and the runtime may have taken the pod before a later
// step of it failed. Only the teardown answers it, always with ReleaseActs: the teardown that runs
// again asks the runtime again, whose steps are each done at most once, and then records the
// release.
//
// Teardown is what the mark notes of the release's teardown (issue_releases.teardown,
// ReleaseTeardown). Every decision that holds a mark carries all of the mark's half of it
// (releaseMark.decision), so no reader gets the zero note, which is a real state, by accident.
type ReleaseDecision struct {
	Act       ReleaseAct
	Cause     ReleaseCause
	Release   int64
	PodTaken  bool
	Committed bool
	Teardown  ReleaseTeardown
}

// ReleasedClaim names a live claim a left pod's close stops (workflow.LeftPodClose). Its role
// describes work, not identity.
type ReleasedClaim struct {
	Token claim.Token
	Role  claim.Role
}

// ReleaseTeardown is whether the teardown of the release of a pod no role can use may have taken
// the pod, as its mark notes it (issue_releases.teardown, NoteReleaseTeardown).
//
// The rule: that release records a pod release when the runtime took a Sandbox (its own answer,
// runtime.IssueReleaser's true) or the mark says TeardownReached, and otherwise records none — the
// Sandbox was deleted by another hand, or by an earlier teardown of this daemon's, and nothing of
// this release took it.
//
// The protocol: this release's mark starts at TeardownNotReached (ReleaseIdleIssue writes it), and
// the teardown writes TeardownReached from the runtime's callback, under the pod lock, just before
// the runtime's first write to the issue's Sandbox, so an attempt that took the pod and then
// failed, or whose daemon died, before its record leaves its retry the note, and the
// retry, which finds no Sandbox, still records the release. An attempt that fails before that
// first write, or finds no Sandbox at all, leaves the note unset, and its retry decides afresh. A
// teardown whose mark already says TeardownReached gives the runtime no callback, since it has
// nothing to note.
// The outbox's count of a row's attempts cannot stand in for the note: a run the daemon died in is
// counted as no attempt (record.QueuedSupervise.Attempts), and a retry of a release that took
// nothing and then failed is counted as one. A mark this release did not write — one standing when
// the column was added, or one an earlier release writes, which names no teardown — reads the
// column's default, TeardownReached: the daemon that wrote it records a release whatever its
// teardown found, and so does this release's teardown of it.
//
// The window it leaves: a note written just before a first write that then failed or never ran,
// its daemon dead or its write refused, over a Sandbox another hand deleted before the retry —
// that retry finds no Sandbox, reads the note and records a release that no attempt made.
type ReleaseTeardown string

const (
	// TeardownNotReached: no attempt of the teardown has come to the runtime's first write.
	TeardownNotReached ReleaseTeardown = ""
	// TeardownReached: an attempt came to the runtime's first write; the pod may have been taken.
	TeardownReached ReleaseTeardown = "reached"
)

// releaseMark is the mark one release in flight left, as every row of that release reads it.
type releaseMark struct {
	id                             int64
	first, boundary, last, started int64
	// turn is the newest turn of the pod's claims when the mark was written
	// (issue_releases.turn_start, the greatest claims.last_turn_start), nil where none had one,
	// so a claim whose last turn started after it ran a turn since (releaseOvertaken).
	turn *time.Time
	// released is the pod_releases row that names this mark (pod_releases.issue_release_id): the
	// record the teardown wrote for this release once the runtime took the pod (RecordPodRelease),
	// 0 while the pod stands.
	released int64
	// committed is whether the runtime's own read authorized the teardown to take the pod
	// (CommitIssueRelease).
	committed bool
	// teardown is the mark's note of whether an attempt of the release's teardown came to the
	// runtime's first write (ReleaseTeardown).
	teardown ReleaseTeardown
}

// holds is whether row is one of the rows this mark's release queued. Every row of a release was
// written in the mark's own transaction, so its id lies between the release's first row and its
// last; a row outside that range belongs to a release this mark is not.
func (m releaseMark) holds(row int64) bool { return row >= m.first && row <= m.last }

// decision is the mark's release id and teardown note, which every row reads alike.
func (m releaseMark) decision() ReleaseDecision {
	return ReleaseDecision{Release: m.id, Teardown: m.teardown}
}

// readReleaseMark reads the mark of issue's release and places row in it: held is false for a
// row no mark holds, which is a row of a release that is over, and otherwise the mark is the one
// the row belongs to.
func readReleaseMark(ctx context.Context, tx pgx.Tx, project, issue string, row int64) (mark releaseMark, held bool, err error) {
	err = tx.QueryRow(ctx, `select m.id, m.first_row, m.boundary_row, m.last_row, m.started_row,
		m.committed, m.turn_start, m.teardown,
		coalesce((select p.id from pod_releases p where p.issue_release_id = m.id), 0)
		from issue_releases m where m.project = $1 and m.issue = $2`, project, issue).Scan(&mark.id, &mark.first,
		&mark.boundary, &mark.last, &mark.started, &mark.committed, &mark.turn, &mark.teardown, &mark.released)
	if errors.Is(err, pgx.ErrNoRows) {
		return releaseMark{}, false, nil
	}
	if err != nil {
		return releaseMark{}, false, err
	}
	if !mark.holds(row) {
		return releaseMark{}, false, nil
	}
	return mark, true, nil
}

// releaseOvertaken is whether the pod went on working after its release was marked, which is what
// cancels the release: a claim of the issue started since the newest start the mark was taken at,
// or went on working since the newest turn the mark was taken at (releaseMark.turn,
// claimWorkedSince): it started a turn since, or it is live in a turn, starting, or of a launch not
// yet known.
func releaseOvertaken(ctx context.Context, tx pgx.Tx, project, issue string, mark releaseMark) (bool, error) {
	var overtaken bool
	err := tx.QueryRow(ctx, string(overtakenClaimsQuery), project, issue, mark.started, mark.turn).Scan(&overtaken)
	return overtaken, err
}

// overtakenClaimsQuery is releaseOvertaken's read of the issue's claims, built once: $3 is the
// mark's newest start row and $4 its newest turn start, null where no claim had had a turn.
var overtakenClaimsQuery = builtSQL(`select exists (
	select 1 from claims where project = $1 and issue = $2
	and (last_start_row > $3 or ` + claimWorkedSince(`coalesce($4::timestamptz, '-infinity')`) + `))`)

// claimWorkedSince is the one SQL condition, over a claims row, that its claim went on working
// after the moment the SQL expression since names: it started a turn after that moment
// (claims.last_turn_start), or it is in a turn now (claimInTurn). A release's mark is overtaken on
// it (releaseOvertaken), and a left pod's close records no decline from a read a claim went on
// working beside (Store.LeftPodTurned).
func claimWorkedSince(since string) string {
	return `(last_turn_start > ` + since + ` or ` + claimInTurn + `)`
}

// claimInTurn is the one SQL condition, over a claims row, that its claim is live in a turn now or
// launching. It reads the claim's state alone, so a queued or failed claim whose last turn never
// recorded its end is in no turn. A person's confirmation of a pod's release is refused while a
// claim of its issue that records a process is in one (Store.ConfirmPodRelease).
const claimInTurn = `state not in ('queued', 'ready', 'idle', 'failed')`

// IssueReleaseCheck decides what the release's check of the workspace may do: it acts for a row
// the release's mark holds, and is ReleaseOver for every other, which is a check of a release that
// is over. A check of a finished release must not decline, record a decline or tell a role anything
// about a release that is not the live one. It cancels the release for two causes only: the
// project's pause (ReleaseCausePaused) and the pod given work since the mark
// (ReleaseCauseOvertaken).
//
// A check that finds the project paused cancels the release (ReleaseCausePaused): the pause
// deletes no pod, so a release whose check had not run when the pause began is cancelled and keeps
// its pod. The pause is project's, read by its token (readOpenPauseByToken, which says why). No
// production row reaches a check for another project's issue: the check runs from the release's
// row, which is keyed by its issue, and the daemon's outbox runs only the rows of its own project's
// keys (record's DueRows). A release whose check ran before the pause finishes as it does while the
// project runs: its teardown reads no pause.
func (s *Store) IssueReleaseCheck(ctx context.Context, project, issue string, row int64) (ReleaseDecision, error) {
	if project == "" || issue == "" || row <= 0 {
		return ReleaseDecision{}, errors.New("a release's workspace check requires its project, its issue and its outbox row")
	}
	var decision ReleaseDecision
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		decision = ReleaseDecision{}
		mark, held, err := readReleaseMark(ctx, tx, project, issue, row)
		if err != nil || !held {
			return err
		}
		decision = mark.decision()
		decision.Act = ReleaseActs
		_, paused, err := readOpenPauseByToken(ctx, tx, project, "")
		if err != nil {
			return err
		}
		if paused {
			decision.Act, decision.Cause = ReleaseCancel, ReleaseCausePaused
			return nil
		}
		// The pod given work since the mark — a start, a claim in a turn or a turn that started
		// after the mark's newest — cancels the release here, before any read, as it does at the
		// teardown: a read made beside a turn could miss what that turn makes, and a decline taken
		// then would hold the pod for work the turn may have pushed.
		overtaken, err := releaseOvertaken(ctx, tx, project, issue, mark)
		if err != nil {
			return err
		}
		if overtaken {
			decision.Act, decision.Cause = ReleaseCancel, ReleaseCauseOvertaken
		}
		return nil
	})
	if err != nil {
		return ReleaseDecision{}, fmt.Errorf("authorize the workspace check of %s's release: %w", issue, err)
	}
	return decision, nil
}

// NoteConfirmedIssueReleaseTx records that explicit no-reader confirmation let the release's
// workspace check proceed, on the teardown row of the current mark that holds checkRow. The
// caller is in the check's transaction and supplies the pod in fence, with AllHeadsClean false. The project barrier and the mark's update lock precede the fence's issue
// pause lock, in the same order as CommitIssueRelease. A stale check, a release already committed
// or taken, a stop covering the pod or a missing teardown row returns false; the caller must not
// consume the confirmation or forget its decline unless this returns true.
func NoteConfirmedIssueReleaseTx(ctx context.Context, tx pgx.Tx, project, issue string, checkRow int64, fence PauseStopFence) (bool, error) {
	if err := treelock.Ensure(ctx, tx); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `select 1 from issue_releases where project = $1 and issue = $2 for update`,
		project, issue); err != nil {
		return false, fmt.Errorf("lock the release mark of %s: %w", issue, err)
	}
	mark, held, err := readReleaseMark(ctx, tx, project, issue, checkRow)
	if err != nil || !held {
		return false, err
	}
	if mark.committed || mark.released != 0 {
		return false, nil
	}
	stopped, err := fence.refusesTx(ctx, tx, project, issue)
	if err != nil || stopped {
		return false, err
	}
	result, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{readConfirmed}', 'true'::jsonb)
		where id = $1 and issue = $2 and kind = 'issue_release'`, mark.last, issue)
	if err != nil {
		return false, fmt.Errorf("note the confirmed workspace check of %s's release: %w", issue, err)
	}
	return result.RowsAffected() == 1, nil
}

// IssueRelease decides whether the release of a pod no claim owns may now stop its issue's
// Sandbox, in one short transaction under the project barrier. It is ReleaseOver for a row the
// release's mark does not hold, which is a teardown of a release that is over.
//
// It cancels the release — the pod stays — when the issue starts verifying, when the run it
// released has moved on, when the issue has left the workflow or its tree lingers and no open
// production check or retro after a close uses its pod (a close's business, not a release's), when
// the tree's cleanup is reserved, which deletes the Sandbox this release would, or when the pod
// went on working after the mark: a claim started, resumed or holding a process now, or a start of
// a role of the pod queued outside the release's own rows. It waits while the release's own
// workspace check is unfinished, or a stored claim of the issue may still hold a process.
// outOfWorkflow is the workflow's rule for a status that takes an issue out of it
// (record.OutOfWorkflow), which the store does not restate; the gate itself is the one every other
// path that acts on a pod reads (pods.InWorkflowNotLingering), down to the issue's own linger, and
// to a pod an open production check or a retro after a close holds (checkHoldsPod, retroHoldsPod),
// whose release the gate takes as it takes an issue's in the workflow.
//
// A release whose teardown recorded it has taken its pod (ReleaseDecision.PodTaken), and the
// teardown's later step failed: this row is that teardown run again. Nothing undoes a pod that is
// gone, so the answer is ReleaseActs whatever the claims and the queue say now. A release whose
// teardown the runtime was authorized to carry out (ReleaseDecision.Committed,
// CommitIssueRelease) is answered ReleaseActs for the same reason: the runtime may have taken the
// pod before a later step of it failed.
//
// This is IssueSuspension's shape with its authorization inverted: a close acts only once its
// issue has left the workflow or its tree lingers, and a release acts only while the issue is
// in the workflow, not verifying, and its tree is live, or while an open production check or a
// retro after a close uses the pod of an issue that left the workflow.
func (s *Store) IssueRelease(ctx context.Context, project string, release IssueReleased, outOfWorkflow func(status string) bool) (ReleaseDecision, error) {
	return s.issueRelease(ctx, project, release, outOfWorkflow, nil)
}

// CommitIssueRelease is IssueRelease as the runtime reads it under the pod's launch turn, just
// before it takes the pod (the teardown's authorize, runtime.IssueReleaser). The runtime reads the
// issue's Sandbox under that turn first, and it reads this only for a Sandbox of the issue and
// tree, or for one already gone: it refuses a Sandbox labelled for another project, issue or tree
// before this read, so that refusal commits nothing. Where it answers ReleaseActs, the same
// transaction marks the release committed (issue_releases.committed). That read is the
// teardown's point of no return: the runtime acts on it, and each of the runtime's steps after it
// can fail once the pod is already gone. So from that read on, the release is never cancelled:
// IssueRelease answers ReleaseActs (ReleaseDecision.Committed), and CancelIssueRelease refuses
// the mark. The teardown that runs again asks the runtime again, and then records the release
// (RecordPodRelease), after which the runtime is not asked again (ReleaseDecision.PodTaken).
//
// Before it commits, it reads the stops of the project's pauses itself, in the same transaction
// (fence, PauseStopFence: the pod the teardown takes and whether the release's workspace check
// read every head of that pod's disk clean), and a stop that covers the pod, a row ended `stopped`
// or still open alike, cancels the release with ReleaseCausePauseStopped and commits nothing, where
// every other read would let it act. The transaction locks the mark `for update` right after the
// project barrier, before it reads it, and takes the issue's pause lock only after that, just
// before the read of the stops: a stop's end takes that lock alone (EndPauseStop), so the two
// never wait on each other in a cycle. A stop whose end committed before this read cancels the
// release; an end that holds the lock first is waited for and then read; and an end that comes
// after the commit took the lock waits for the commit and finds the release committed, which it
// cannot undo. A mark already committed or recorded acts whatever the stops say, since
// the runtime may have taken the pod.
func (s *Store) CommitIssueRelease(ctx context.Context, project string, release IssueReleased, fence PauseStopFence, outOfWorkflow func(status string) bool) (ReleaseDecision, error) {
	return s.issueRelease(ctx, project, release, outOfWorkflow, &fence)
}

// issueRelease is IssueRelease, and CommitIssueRelease where commit, its fence, is not nil.
func (s *Store) issueRelease(ctx context.Context, project string, release IssueReleased, outOfWorkflow func(status string) bool, commit *PauseStopFence) (ReleaseDecision, error) {
	if release.Issue == "" || release.Tree == "" || release.IssueGeneration == 0 || release.TreeGeneration == 0 || release.Row <= 0 {
		return ReleaseDecision{}, errors.New("issue release requires issue, tree, both generations and its outbox row")
	}
	var decision ReleaseDecision
	err := TransactScoped(ctx, s.pool, "issue release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		decision = ReleaseDecision{}
		if commit != nil {
			if _, err := tx.Exec(ctx, `select 1 from issue_releases where project = $1 and issue = $2 for update`,
				project, release.Issue); err != nil {
				return fmt.Errorf("lock the release mark of %s: %w", release.Issue, err)
			}
		}
		mark, held, err := readReleaseMark(ctx, tx, project, release.Issue, release.Row)
		if err != nil || !held {
			return err
		}
		decision = mark.decision()
		if mark.released != 0 {
			decision.Act, decision.PodTaken = ReleaseActs, true
			return nil
		}
		if mark.committed {
			decision.Act, decision.Committed = ReleaseActs, true
			return nil
		}
		decision.Act, decision.Cause = ReleaseCancel, ReleaseCauseUnauthorized
		var issueGeneration, rootGeneration int64
		var issuePhase, status, rootPhase, rootStatus string
		var lingering, rootLingering, retroHolds, checkOpen bool
		err = tx.QueryRow(ctx, `select i.generation, i.phase, i.status, i.linger_until is not null,
			root.tree_generation, root.phase, root.status, root.linger_until is not null, `+string(retroHoldsPod)+`, `+checkHoldsPod+`
			from issues i join issues root on root.key = i.tree where i.key = $1 and i.tree = $2`,
			release.Issue, release.Tree).Scan(&issueGeneration, &issuePhase, &status, &lingering,
			&rootGeneration, &rootPhase, &rootStatus, &rootLingering, &retroHolds, &checkOpen)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if phase.Phase(issuePhase) == phase.Verifying {
			return nil
		}
		live := pods.InWorkflowNotLingering(
			pods.Standing{Phase: phase.Phase(issuePhase), Status: status, Lingers: lingering, RetroHolds: retroHolds, CheckOpen: checkOpen},
			pods.Standing{Phase: phase.Phase(rootPhase), Status: rootStatus, Lingers: rootLingering},
			outOfWorkflow)
		if uint64(issueGeneration) != release.IssueGeneration || uint64(rootGeneration) != release.TreeGeneration || !live {
			return nil
		}
		// A role started or resumed since the mark, or a start of a role of the pod queued outside
		// the release's own rows, is the pod being used again: the teardown would take a pod with a
		// live role in it. A start above the rows was queued once the mark stood; one below them is
		// a start that has come due since an earlier read. The start rows read here are those that
		// wait for a role of the pod (idleWaitingRow), so neither a start queued for news alone nor
		// a worker start that still waits for an admission slot its issue does not hold cancels the
		// teardown, and nor does a start that waits for the pod, built before its role: it starts in
		// the pod that replaces this one.
		overtaken, err := releaseOvertaken(ctx, tx, project, release.Issue, mark)
		if err != nil {
			return err
		}
		if !overtaken {
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from outbox where issue = $1 and `+string(idleWaitingRow)+` and (id < $4 or id > $3)
					and kind = 'supervise' and payload->>'op' = 'start')`,
				release.Issue, idleWaitingKinds, mark.last, mark.first).Scan(&overtaken); err != nil {
				return err
			}
		}
		if overtaken {
			decision.Cause = ReleaseCauseOvertaken
			return nil
		}
		may, err := issueStopFences(ctx, tx, project, release.Issue, release.Tree, "release", release.Row, release.IssueGeneration)
		if err != nil {
			return err
		}
		if !may {
			return nil
		}
		// The release's own check is its workspace-check row inside the mark's range, the range
		// holds reads; a check below it is an earlier release's and holds no pod of this one. The
		// row's kind keeps the name of the save it replaced (record.OutboxKindIssueBundle
		// says why). The teardown never runs ahead of the check: a pod whose workspace nobody read
		// could hold work that no branch on origin has, and the teardown deletes its disk.
		var checking bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from outbox where issue = $1 and kind = 'issue_bundle' and id >= $2 and id <= $3)`,
			release.Issue, mark.first, mark.last).Scan(&checking); err != nil {
			return err
		}
		if checking {
			return wait.Errorf("issue %s release waits for its workspace check", release.Issue)
		}
		if commit == nil {
			decision.Act, decision.Cause = ReleaseActs, ReleaseCauseNone
			return nil
		}
		// The stops of the project's pauses, read here, in the commit's own transaction, after the
		// mark's lock and the issue's pause lock (PauseStopFence): a stop that covers the pod over
		// a check that did not read every head of its disk clean cancels the release, which then
		// commits nothing (CommitIssueRelease).
		stopped, err := commit.refusesTx(ctx, tx, project, release.Issue)
		if err != nil {
			return err
		}
		if stopped {
			decision.Cause = ReleaseCausePauseStopped
			return nil
		}
		decision.Act, decision.Cause = ReleaseActs, ReleaseCauseNone
		if _, err := tx.Exec(ctx, `update issue_releases set committed = true where project = $1 and issue = $2`,
			project, release.Issue); err != nil {
			return fmt.Errorf("mark the release of %s committed: %w", release.Issue, err)
		}
		decision.Committed = true
		return nil
	})
	if err != nil {
		return ReleaseDecision{}, fmt.Errorf("authorize issue release: %w", err)
	}
	return decision, nil
}
