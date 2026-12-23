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

// IssueReleased is one idle release of an issue's pod as its issue_release outbox row names it:
// the run it released (the issue's generation and its tree root's) and the row, written after the
// release's per-role stops. It is the release's counterpart to IssueClose, and differs in what it
// authorizes: a close acts on an issue the workflow has taken out, a release on an issue that is
// still in it and comes back at the next wake for one of its roles.
type IssueReleased struct {
	Issue, Tree                     string
	IssueGeneration, TreeGeneration uint64
	Row                             int64
}

// ReleaseAct is what one row of an idle release may do, which the store decides and the row's
// executor carries out.
type ReleaseAct int

const (
	// ReleaseOver: the row's own release is over. Either no mark stands — it finished, or a row
	// of it cancelled it and undid what it had done — or the mark that stands names another
	// release's rows and not this one. Such a row does nothing and undoes nothing: the pod it
	// would act on is not the pod it was queued for.
	ReleaseOver ReleaseAct = iota
	// ReleaseCancel: the release is cancelled. The caller carries the cancel out
	// (CancelIssueRelease): the claims this release suspended are resumed and the mark goes, in
	// one transaction, so the pod is left as a wake would have left it. The mark stands until
	// that call, so a cancel that does not finish is read again by the row's retry rather than
	// lost.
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
// and not the row's, because one cause reaches the daemon through two rows — a role stop and the
// teardown both read releaseOvertaken — and the records a deployment groups by reason
// (workflow.IdleHold) must name what happened rather than which row happened to read it.
type ReleaseCause int

const (
	// ReleaseCauseNone: the decision is not a cancel.
	ReleaseCauseNone ReleaseCause = iota
	// ReleaseCauseOvertaken: the pod was given work after its release was marked — a claim of it
	// started, resumed or holds a process, at the boundary a task, notice, message or start reached
	// a role of the pod, or, for the release of a pod no role can use, an update round opened over
	// the pod while a pause's hold stands on it (the controller's request, postRequestedPodUpdate
	// and openPodUpdateUnderLimits in internal/daemon).
	ReleaseCauseOvertaken
	// ReleaseCauseUnauthorized: the issue started verifying, left the workflow, its run moved
	// on, its tree lingers, or its cleanup is reserved.
	ReleaseCauseUnauthorized
	// ReleaseCausePaused: the project is paused at the release's workspace check. The pause deletes
	// no pod, so the release is cancelled before any role stops (IssueReleaseCheck).
	ReleaseCausePaused
	// ReleaseCausePauseStopped: a stop of a project's pause covers the pod the release's teardown
	// takes, and the release's workspace check did not read every head of that pod's disk clean.
	// Only the commit decides it, reading the stops in its own transaction and the stops the
	// claims' machines owe the store (CommitIssueRelease's PauseStopFence), so a stop whose record
	// committed before the commit, or whose record a machine still owes, cancels the release.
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

// ReleaseDecision is what the store decided about one row of a release: the act the row may
// carry out, the cause of a cancel, the release's own id, the roles whose claims it has
// suspended so far and the rule that decided the release. Release is the id the mark carries,
// and Suspended is the set a cancel resumes and a finished release records.
//
// SuspendsNoRole is the mark's kind read back (issue_releases.kind, IdleReleaseMark): the
// release of a pod no role can use suspends none, and its check, where it has one, is read by the
// pod's launcher, so its rows must be able to tell what release they belong to. A decision that
// holds no mark — a row of a release that is over — carries the zero of it, as it carries the zero
// of every other field.
//
// PodTaken is whether the release has taken its pod: its teardown recorded the release, and that
// record names the release's mark (pod_releases.issue_release_id, RecordPodRelease). The teardown
// records it once the runtime has answered the teardown without an error, and before the
// teardown's own later steps: the end of the pause's hold on the pod, the backstop and the clear
// of the mark. Only the teardown answers it (IssueRelease), always with ReleaseActs: the teardown
// that runs again then finishes the steps that are left and does not ask the runtime again. A step
// of the runtime that fails after the pod is gone leaves no record; the commit below is what keeps
// such a release from being cancelled.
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
//
// MarkedAt is when the release's mark was written (issue_releases.marked_at). The teardown reads
// it to bound how long a failed record write is retried before it gives up on the record.
type ReleaseDecision struct {
	Act            ReleaseAct
	Cause          ReleaseCause
	Release        int64
	Suspended      []ReleasedClaim
	SuspendsNoRole bool
	PodTaken       bool
	Committed      bool
	Teardown       ReleaseTeardown
	MarkedAt       time.Time
}

// ReleasedClaim names each claim a release suspends. Its role describes work, not identity.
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
// this release took it. The idle release reads no note: it records its release whatever the
// runtime answered, since its stops suspended the roles a wake pairs with its record.
//
// The protocol: this release's mark starts at TeardownNotReached (ReleaseIdleIssue writes it), and
// the teardown writes TeardownReached from the runtime's callback, under the pod lock, just before
// the runtime's first write to the issue's Sandbox, so an attempt that took the pod and then
// failed, or whose daemon died, before its record leaves its retry the note, and the
// retry, which finds no Sandbox, still records the release. An attempt that fails before that
// first write, or finds no Sandbox at all, leaves the note unset, and its retry decides afresh. A
// teardown that records its release whatever the runtime answers, the idle release's or one whose
// mark already says TeardownReached, gives the runtime no callback, since it has nothing to note.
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

type releaseMark struct {
	id                             int64
	first, boundary, last, started int64
	wake                           int64
	turn                           *time.Time
	suspended                      []ReleasedClaim
	kind                           string
	released                       int64
	committed                      bool
	teardown                       ReleaseTeardown
	markedAt                       time.Time
}

func (m releaseMark) holds(row int64) bool { return row >= m.first && row <= m.last }

func (m releaseMark) decision() ReleaseDecision {
	return ReleaseDecision{Release: m.id, Suspended: m.suspended, SuspendsNoRole: m.suspendsNoRole(), Teardown: m.teardown, MarkedAt: m.markedAt}
}

func readReleaseMark(ctx context.Context, tx pgx.Tx, project, issue string, row int64) (mark releaseMark, held bool, err error) {
	var tokens, roles []string
	err = tx.QueryRow(ctx, `select m.id, m.first_row, m.boundary_row, m.last_row, m.started_row, m.wake_row, m.suspended,
		array(select coalesce(c.role, '') from unnest(m.suspended) with ordinality t(token, n)
			left join claims c on c.token = t.token order by t.n),
		m.kind, m.committed, m.turn_start, m.teardown, m.marked_at,
		coalesce((select p.id from pod_releases p where p.issue_release_id = m.id), 0)
		from issue_releases m where m.project = $1 and m.issue = $2`, project, issue).Scan(&mark.id, &mark.first,
		&mark.boundary, &mark.last, &mark.started, &mark.wake, &tokens, &roles, &mark.kind, &mark.committed,
		&mark.turn, &mark.teardown, &mark.markedAt, &mark.released)
	if errors.Is(err, pgx.ErrNoRows) {
		return releaseMark{}, false, nil
	}
	if err != nil {
		return releaseMark{}, false, err
	}
	for i, token := range tokens {
		c := ReleasedClaim{Token: claim.Token(token)}
		if i < len(roles) {
			c.Role = claim.Role(roles[i])
		}
		mark.suspended = append(mark.suspended, c)
	}
	if !mark.holds(row) {
		return releaseMark{}, false, nil
	}
	return mark, true, nil
}

func (m releaseMark) suspendedTokens() []string {
	tokens := make([]string, len(m.suspended))
	for i, c := range m.suspended {
		tokens[i] = string(c.Token)
	}
	return tokens
}

func (m releaseMark) suspendsNoRole() bool { return m.kind == releaseKindUnowned }

func releaseOvertaken(ctx context.Context, tx pgx.Tx, project, issue string, mark releaseMark) (bool, error) {
	var overtaken bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from pod_resumes where project = $1 and issue = $2 and id > $3
		and not (claim = any(coalesce($4::text[], '{}'))))`,
		project, issue, mark.wake, mark.suspendedTokens()).Scan(&overtaken); err != nil || overtaken {
		return overtaken, err
	}
	err := tx.QueryRow(ctx, string(overtakenClaimsQuery), project, issue, mark.started, mark.suspendedTokens(), mark.turn).Scan(&overtaken)
	return overtaken, err
}

var overtakenClaimsQuery = builtSQL(`select exists (
	select 1 from claims where project = $1 and issue = $2
	and (last_start_row > $3 or ` + claimWorkedSince(`coalesce($5::timestamptz, '-infinity')`) + `
		or (token = any($4) and not (state = 'suspended' and suspended_by = 'released'))))`)

func claimWorkedSince(since string) string {
	return `(last_turn_start > ` + since + ` or ` + claimInTurn + `)`
}

const claimInTurn = `state not in ('ready', 'idle', 'suspended', 'failed', 'retired')`

// IssueReleaseStop decides what one role stop of a release may do, and is the one place the
// release's boundary is read. The boundary is the row that stops the first role process of the
// pod — the release's first `release` supervise row, recorded as issue_releases.boundary_row
// when the release was marked.
//
// Two things cancel the release here, and both leave the pod exactly as it stands with its roles
// going on in it:
//
//   - the pod went on working after the mark (releaseOvertaken), read at every role stop of the
//     release and not at the boundary alone. The release's rows run on the issue's lifecycle
//     lane, which runs them by next_at and then by id, so a start of one role can run ahead of
//     another role's stop; a stop that suspended its claim after such a start would strand that
//     role's task and the teardown would take its pod;
//
//   - at the boundary, where no role process of the pod has been stopped yet, a task, notice,
//     message or start of the issue addressed to a role of the pod that the release did not
//     queue itself, a start that waits for its pod excepted (pods.StartWaitsForPodSQL), since
//     the next pod is the one that serves it.
//     One below the release's own rows was queued by a transaction already in
//     flight when the mark was written; one above them was queued once the mark stood, while
//     every role still ran. Either way the pod is the one that must answer it, so the release
//     goes rather than the pod. A start queued for news alone, and a worker start that waits for
//     an admission slot its issue does not hold, are not such rows (idleWaitingRow), as they hold
//     no pod: each wakes the claim the release suspends when it runs, and the role comes back
//     with its news or its task.
//
// The mark stands through a cancel decided here: the caller carries the cancel out whole
// (CancelIssueRelease), and a cancel that did not finish — a resume refused, the daemon stopped
// mid-row — is read again by the row's retry, where a mark deleted ahead of the resumes would
// have left the roles this release suspended `released` in a pod that still stands.
//
// A row no mark holds — a release already cancelled or finished, or a row of an earlier release
// still on the lane while a newer one runs — is ReleaseOver: it does nothing and cancels
// nothing, so a stale row can neither suspend a claim of the live release nor undo it.
func (s *Store) IssueReleaseStop(ctx context.Context, project, issue string, row int64) (ReleaseDecision, error) {
	if project == "" || issue == "" || row <= 0 {
		return ReleaseDecision{}, errors.New("a release's role stop requires its project, its issue and its outbox row")
	}
	var decision ReleaseDecision
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		decision = ReleaseDecision{}
		mark, held, err := readReleaseMark(ctx, tx, project, issue, row)
		if err != nil || !held {
			return err
		}
		decision = mark.decision()
		overtaken, err := releaseOvertaken(ctx, tx, project, issue, mark)
		if err != nil {
			return err
		}
		if !overtaken && row == mark.boundary {
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from outbox where issue = $1 and `+string(idleWaitingRow)+` and (id < $3 or id > $4))`,
				issue, idleWaitingKinds, mark.first, mark.last).Scan(&overtaken); err != nil {
				return err
			}
		}
		if overtaken {
			decision.Act, decision.Cause = ReleaseCancel, ReleaseCauseOvertaken
			return nil
		}
		decision.Act = ReleaseActs
		return nil
	})
	if err != nil {
		return ReleaseDecision{}, fmt.Errorf("authorize the role stop of %s's release: %w", issue, err)
	}
	return decision, nil
}

// ReleaseSuspendedClaim records on the mark that one claim stop of the release has suspended its
// claim, token, as `released`. The stop calls it after the suspension is made, so the set the mark
// carries is what the release has actually done and not what it set out to do: a stop that could
// not suspend its claim records nothing, and its row's retry suspends and records together.
//
// A row no mark holds records nothing, as it acts on nothing. A claim already in the set is left
// as it is, so a row that ran twice counts once.
func (s *Store) ReleaseSuspendedClaim(ctx context.Context, project, issue string, token claim.Token, row int64) error {
	if project == "" || issue == "" || token == "" || row <= 0 {
		return errors.New("recording a claim a release suspended requires its project, its issue, the claim's token and its outbox row")
	}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, held, err := readReleaseMark(ctx, tx, project, issue, row)
		if err != nil || !held {
			return err
		}
		_, err = tx.Exec(ctx, `update issue_releases set suspended = suspended || $3::text
			where project = $1 and issue = $2 and not ($3 = any(suspended))`, project, issue, string(token))
		return err
	})
	if err != nil {
		return fmt.Errorf("record the claim %s of %s the release suspended: %w", token, issue, err)
	}
	return nil
}

// IssueReleaseCheck decides what the release's check of the workspace may do: it acts for a row
// the release's mark holds, and is ReleaseOver for every other, which is a check of a release that
// is over. The check reads no boundary, since it stops nothing, but a check of a finished release
// must not decline, record a decline or tell a role anything about a release that is not the live
// one. It cancels the release for two causes only: the project's pause (ReleaseCausePaused) and
// the pod given work since the mark (ReleaseCauseOvertaken), each named below.
//
// A check that finds the project paused cancels the release (ReleaseCausePaused): the pause
// deletes no pod, so a release whose check had not run when the pause began is cancelled and keeps
// its pod, whatever reached its roles first.
// The pause is project's, read by its token (readOpenPauseByToken, which
// says why). No production row reaches a check for another project's issue: the check runs from
// the release's row, which is keyed by its issue, and the daemon's outbox runs only the rows of its
// own project's keys (record's DueRows). A release whose check ran before the pause finishes as it
// does while the project runs: its role stops and its teardown read no pause. The open pause is the
// one fact this reads of it, in this transaction. Where the project runs, a check that finds the pod
// given work since the mark cancels the release (ReleaseCauseOvertaken, releaseOvertaken).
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
// caller is in the check's transaction and supplies the pod and owed stops in fence, with
// AllHeadsClean false. The project barrier and the mark's update lock precede the fence's issue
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

// IssueRelease decides whether an idle release may now stop its issue's Sandbox, in one short
// transaction under the project barrier. It is ReleaseOver for a row the release's mark does
// not hold, which is a teardown of a release that is over: one a role stop cancelled, having
// already resumed what it suspended, and one that finished, whose pod is gone.
//
// Before teardown commits, it cancels the release and resumes the claims it suspended when
// the issue starts verifying, the run has moved on, the issue has left the workflow or its tree
// lingers and no production check or retro uses its pod, or the tree's cleanup is reserved.
// It also cancels when the pod went on working after the mark: a claim started, resumed or
// holding a process now. Waking a role that this release recorded as `released` is not such
// work. Its start waits for the teardown to finish (releaseOvertaken). The release waits for
// its own workspace check or role stops to finish, or while a stored claim may still hold a
// process. outOfWorkflow is the workflow's rule for a status that takes an
// issue out of it (record.OutOfWorkflow), which the store does not restate; the gate itself is the
// one every other path that acts on a released pod reads (pods.InWorkflowNotLingering), down to
// the issue's own linger, which this read missed, and to a pod an open production check or a retro
// after a close holds (checkHoldsPod, retroHoldsPod), whose release the gate takes as it takes an
// issue's in the workflow.
//
// The decision carries the cause of a cancel, because a pod taken up again reads the same here
// as it does at a role stop and a deployment's records must say so once, and the roles whose
// claims the release suspended, which are the roles a finished release records and the claims a
// cancel resumes.
//
// A release whose teardown recorded it has taken its pod (ReleaseDecision.PodTaken), and the
// teardown's later steps failed: this row is that teardown run again. Nothing undoes a pod that is
// gone, so the answer is ReleaseActs whatever the claims and the queue say now, and the teardown
// finishes the steps that are left. A cancel then would resume the roles in a pod that is gone and
// drop the wakes the record already counted. A release whose teardown the runtime was authorized
// to carry out (ReleaseDecision.Committed, CommitIssueRelease) is answered ReleaseActs for the same
// reason: the runtime may have taken the pod before a later step of it failed.
//
// This is IssueSuspension's shape with its authorization inverted: a close acts only once its
// issue has left the workflow or its tree lingers, and a release acts only while the issue is
// in the workflow, not verifying, and its tree is live, or while an open production check or a
// retro after a close uses the pod of an issue that left the workflow. The two order against
// each other because each waits on the other's role stops: both read the same `suspend`,
// `issue_close` and `release` ops.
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
// (fence, PauseStopFence: the pod the teardown takes, whether the release's workspace check read
// every head of that pod's disk clean, and the stops the claims' machines owe the store), and a
// stop that covers the pod, a stopped row or an owed stop alike, cancels the release with
// ReleaseCausePauseStopped and commits nothing, where every other read would let it act. The
// transaction locks the mark `for update` right after the project barrier, before it reads it,
// and takes the issue's pause lock only after that, just before the read of the stops: a pause's
// stop takes the mark `for share` and then that lock (internal/daemon's projectPause.stopTx), so
// the two never wait on each other in a cycle. A stop whose transaction committed before this
// read cancels the release; a stop that holds the mark first is waited for and then read; and a
// stop that comes after the mark was locked waits for the commit and finds the release committed,
// which it cannot undo. A mark already committed or recorded acts whatever the stops say, since
// the runtime may have taken the pod.
func (s *Store) CommitIssueRelease(ctx context.Context, project string, release IssueReleased, fence PauseStopFence, outOfWorkflow func(status string) bool) (ReleaseDecision, error) {
	return s.issueRelease(ctx, project, release, outOfWorkflow, &fence)
}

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
		overtaken, err := releaseOvertaken(ctx, tx, project, release.Issue, mark)
		if err != nil {
			return err
		}
		if !overtaken {
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from outbox where issue = $1 and `+string(idleWaitingRow)+` and (id < $4 or id > $3)
					and kind = 'supervise' and payload->>'op' = 'start'
					and not (`+wakeStartRow+` and `+startNamesClaimIn("coalesce($5::text[], '{}')")+`
						and exists (select 1 from pod_resumes woken where woken.project = $6 and woken.issue = $1
							and woken.id > $7 and `+startNamesClaim("woken.claim")+`)))`,
				release.Issue, idleWaitingKinds, mark.last, mark.first, mark.suspendedTokens(), project, mark.wake).Scan(&overtaken); err != nil {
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
		if decision.SuspendsNoRole {
			var updating bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from claims c
				join project_pause_pod_holds h on lower(h.project) = c.project and h.issue = c.issue and h.ended_at is null
				where c.project = $1 and c.issue = $2 and c.update_round <> '')`, project, release.Issue).Scan(&updating); err != nil {
				return err
			}
			if updating {
				decision.Cause = ReleaseCauseOvertaken
				return nil
			}
		}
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
