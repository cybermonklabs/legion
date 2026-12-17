package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// PodRelease is one release of an issue pod no claim owns: the run it released and when.
type PodRelease struct {
	// ID is the row's own id, which the store fills.
	ID int64
	// Project and Issue name the pod.
	Project string
	Issue   string
	// Generation is the issue's generation at the release.
	Generation uint64
	// At is when the release completed.
	At time.Time
	// Release is the id of the release's mark (issue_releases.id) the record stands for,
	// pod_releases.issue_release_id; zero for a record that names no mark. Where it is zero,
	// RecordPodRelease names the issue's mark it locks, if one stands. A release is recorded once
	// per mark.
	Release int64
}

// PodHold is one streak of the pod rule keeping a pod past the quiet period for one reason: when
// the rule first read that reason for that pod, when it last did, and how many passes it has made.
// A streak is one row because a pod can be held for days and the tick runs every minute, which
// would otherwise be 1,440 rows a day saying the same thing.
//
// A streak ends when the pod is released (RecordPodRelease), when the rule reads another reason
// for that pod, and when a pass of the rule holds it for no reason worth a row
// (EndPodHoldStreaks): the next pass of that reason then opens a streak of its own, with its own
// FirstAt and Passes.
type PodHold struct {
	ID      int64
	Project string
	Issue   string
	// Reason is the pod rule's own name for what held the pod (workflow.IdleHold's String).
	// Detail is what that one word leaves out, empty for a reason that has nothing to add. The
	// reason itself stays the rule's own word, so a reader can group holds by it.
	Reason string
	Detail string
	// FirstAt is the first pass of the streak and At the newest; Passes counts them.
	FirstAt time.Time
	At      time.Time
	Passes  int64
}

// RecordPodRelease writes one release and answers the row's id. It ends every hold streak of that
// pod: the pod is gone, so whatever was keeping it is over.
//
// The record is the mark's one-way step: the row it inserts names the release's mark
// (pod_releases.issue_release_id). The teardown records the release once the runtime has answered
// it without an error, before the teardown's own later steps (internal/daemon's releaseIssue), so
// a mark that a record names is a release whose pod is gone. A teardown that runs again after one
// of those steps failed reads it: IssueRelease answers ReleaseActs and the runtime is not asked
// again, and a cancel refuses the mark (CancelIssueRelease).
//
// A mark is recorded once (pod_releases_one_per_issue_release): a teardown that failed between the
// record and the clear of the mark runs again and records the release again, and that second record
// finds the first under the mark's lock and writes nothing: it answers the first record's id with
// wrote false. wrote is true where this call wrote the row, which a record that names no mark always
// does.
func (s *Store) RecordPodRelease(ctx context.Context, rel PodRelease) (id int64, wrote bool, err error) {
	if rel.Project == "" || rel.Issue == "" {
		return 0, false, errors.New("a pod release record needs its project and issue")
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		id, wrote = 0, false
		var mark int64
		err := tx.QueryRow(ctx, `select id from issue_releases where project = $1 and issue = $2 for update`,
			rel.Project, rel.Issue).Scan(&mark)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lock the release mark: %w", err)
		}
		named := rel.Release
		if named == 0 {
			named = mark
		}
		err = tx.QueryRow(ctx, `insert into pod_releases (project, issue, generation, at, issue_release_id)
			values ($1, $2, $3, $4, nullif($5::bigint, 0))
			on conflict (issue_release_id) where issue_release_id is not null do nothing returning id`,
			rel.Project, rel.Issue, int64(rel.Generation), rel.At, named).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return tx.QueryRow(ctx, `select id from pod_releases where issue_release_id = $1`, named).Scan(&id)
		}
		if err != nil {
			return err
		}
		wrote = true
		return endPodHoldStreaks(ctx, tx, rel.Project, rel.Issue, "")
	})
	if err != nil {
		return 0, false, fmt.Errorf("record the release of %s: %w", rel.Issue, err)
	}
	return id, wrote, nil
}

<<<<<<< ours
// SettleUnrecordedRelease is the last write of a teardown that gives up on the release's record
// (internal/daemon's releaseIssue): a write of the record that still fails at or past
// workflow.WakeHeldForRelease after the release's mark. It writes nothing to pod_releases, so the
// release records hold no row of this release, and it clears the mark, in place of
// ClearIssueRelease. release is the mark the record names, or 0 for the issue's mark, as for
// RecordPodRelease. Where a record names that mark after all (a write that committed and then
// answered an error), the record stands: this writes nothing, leaves the mark, and answers
// recorded true, and the teardown runs again and reads that record (ReleaseDecision.PodTaken). So
// no resume that a record pointed at its release is changed here.
//
// Otherwise it settles each wake taken while the release stood, the resumes the record would
// point at itself: a resume of the issue above the mark's wake_row, with no first turn and not
// closed, of a claim whose token is in the mark's suspended set or, under an unowned mark, of any
// claim. The start that such a wake queued waits for the teardown row (record's outboxInOrder), so
// it is the claim's one start, in the pod that comes back, as after a recorded release. The
// resume pairs with release 0. The release it ends has no row, and the release before it, which
// the take read (LatestPodRelease), did not take this pod. A
// resume of release 0 that no pause holds is the resume of no release, as the first wake of an
// issue is: the stranded report leaves it out (UnfinishedPodResumesTx), and the stuck warning
// still reads it. Its seen_release stays the issue's newest release when the wake was taken
// (RecordPodWakeTx). While the mark stands, a record of the issue's release names that mark
// (RecordPodRelease), none does, and this writes none, so that is still the issue's newest
// release. Its time and its stuck clock (clock_at) move to at where they were earlier, as the
// record moves them, because the pod starts to come back at the release's end, and at is the
// time of this release's give-up, which the close compares strictly with a resume's own time. So
// the role's next wake does not close the resume as one whose pod went away (ClosePodGoneResume),
// the open resume refuses that wake's take (pod_resumes_one_open_per_claim), and the role gets no
// second start. A release recorded later, or a later release that gives up on its record, takes
// the pod again and lets the next wake close it, as it does for every such resume. A held wake
// keeps its pause. The same transaction retells the start of each such wake in the release's
// words (retellWakesUnderRelease, wakeTask), since the pod is gone, ends every running hold streak
// of the pod, as the record does, records that the teardown gave up on the record of the mark at
// at (recordReleaseGiveUp, pod_release_give_ups), and then deletes the mark (deleteIssueRelease).
// With no mark, or no such resume, it changes no resume, and with no mark it records no give-up.
// The rule of the resumes it settles is the record's own (wakeTakenUnderMark).
//
// The settle, the retell, the give-up's row and the delete of the mark are one transaction, under
// the mark's lock, so each wake of the issue is taken either before it or after it. A take locks
// the mark first (lockReleaseMark; PodRecords.TakePodWake). A take that committed before this
// locked the mark is a wake taken under the mark: this settles its resume and retells its start in
// the release's words. A take that comes while this runs waits for its commit and then finds no
// mark: it pairs with the newest release recorded (LatestPodRelease), as every wake after a
// release's end does, and the read of what stopped its role (StoppingPauseTx) takes the give-up's
// row as the end of this release, as it takes a recorded release's time. So a wake of a role that
// a pause stopped before this release is told the release's words whether it is taken before this
// transaction or after it, and a wake of a role no pause stopped is told them because this release
// stopped it.
//
// The transaction takes RecordPodRelease's lock order, through the same steps (lockMarkForRecord):
// the issue's release mark `for update`, then, before it writes anything, the project's open pause
// row `for share` (LockOpenPauseByTokenTx). So it orders against a take, a cancel and a project's
// resume as the record does (PodRecords.TakePodWake gives the whole lock order), and it reads the
// record that names the mark under the mark's lock.
func (s *Store) SettleUnrecordedRelease(ctx context.Context, project, issue string, release int64, at time.Time,
	wakeTask func(kind, detail, task string) string) (recorded bool, err error) {
	if project == "" || issue == "" {
		return false, errors.New("settling the wakes of an unrecorded release needs its project and issue")
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded = false
		_, last, record, err := lockMarkForRecord(ctx, tx, project, issue, release)
		if err != nil {
			return err
		}
		if record != 0 {
			recorded = true
			return nil
		}
		rows, err := tx.Query(ctx, `with settled as (update pod_resumes r set release_id = 0,
			at = greatest(r.at, $3), clock_at = greatest(r.clock_at, $3)
			from issue_releases m where m.project = $1 and m.issue = $2 and `+wakeTakenUnderMark+`
			returning r.claim)
			select distinct claim from settled`,
			project, issue, at)
		if err != nil {
			return fmt.Errorf("settle the wakes taken during the release: %w", err)
		}
		woken, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("settle the wakes taken during the release: %w", err)
		}
		if err := retellWakesUnderRelease(ctx, tx, issue, woken, last, wakeTask); err != nil {
			return err
		}
		if err := endPodHoldStreaks(ctx, tx, project, issue, ""); err != nil {
			return err
		}
		if err := recordReleaseGiveUp(ctx, tx, project, issue, at); err != nil {
			return err
		}
		return deleteIssueRelease(ctx, tx, project, issue)
	})
	if err != nil {
		return false, fmt.Errorf("settle the wakes of the unrecorded release of %s: %w", issue, err)
	}
	return recorded, nil
}

// wakeTakenUnderMark is the rule of which resumes are the wakes taken while a release stood, over
// the outer tables pod_resumes `r` and issue_releases `m`, the release's mark: a resume of the
// mark's issue above its wake_row, of a claim whose token is in its suspended set, or of any claim
// where the mark took an unowned pod, with no first turn and not closed. The record
// and the teardown that gives up on that record settle the same set of wakes.
const wakeTakenUnderMark = `r.project = m.project and r.issue = m.issue
	and r.id > m.wake_row and (m.kind = 'unowned' or r.claim = any(m.suspended)) and r.first_turn_at is null and r.closed_at is null`

// lockMarkForRecord takes, through tx, the first steps of a release's record (RecordPodRelease)
// and of the teardown that gives up on that record (SettleUnrecordedRelease), in their lock order.
// It locks issue's release mark `for update` and answers its last_row as last (0 with no mark). It
// answers as named the mark a record names: release, or, where that is zero, the issue's mark (0
// where neither stands). Where a record of named stands, it answers that record's id as recorded
// and locks nothing more. Otherwise, before the caller writes anything, it locks the project's open
// pause row `for share` (LockOpenPauseByTokenTx), and recorded is 0, which no record's id is.
func lockMarkForRecord(ctx context.Context, tx pgx.Tx, project, issue string, release int64) (named, last, recorded int64, err error) {
	var mark int64
	err = tx.QueryRow(ctx, `select id, last_row from issue_releases where project = $1 and issue = $2 for update`,
		project, issue).Scan(&mark, &last)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, 0, fmt.Errorf("lock the release mark: %w", err)
	}
	named = release
	if named == 0 {
		named = mark
	}
	if named != 0 {
		err := tx.QueryRow(ctx, `select id from pod_releases where issue_release_id = $1`, named).Scan(&recorded)
		if err == nil {
			return named, last, recorded, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, 0, fmt.Errorf("read the record of the release's mark: %w", err)
		}
	}
	if _, _, err := LockOpenPauseByTokenTx(ctx, tx, project); err != nil {
		return 0, 0, 0, err
	}
	return named, last, 0, nil
}

// recordReleaseGiveUp records, through tx, that the teardown of issue's release gave up on its
// record at at (pod_release_give_ups): one row for the mark that stands, which the caller holds
// `for update` and deletes after this in the same transaction (SettleUnrecordedRelease), and none
// where no mark stands. at is the moment that release ended. The two reads of a pause's stop
// compare the stop's end against it as against a recorded release's time (podReleaseEnded), the
// close of a resume whose pod went away closes a resume written before it (ClosePodGoneResume),
// and no other read counts the row as a release.
func recordReleaseGiveUp(ctx context.Context, tx pgx.Tx, project, issue string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into pod_release_give_ups (project, issue, issue_release_id, at)
		select project, issue, id, $3 from issue_releases where project = $1 and issue = $2`, project, issue, at); err != nil {
		return fmt.Errorf("record the give-up of the release of %s: %w", issue, err)
	}
	return nil
}

// retellWakesUnderRelease rewrites the task of each start that a wake taken under the release's
// mark queued, for the release's record (RecordPodRelease) and for the teardown that gives up on
// that record (SettleUnrecordedRelease). claims are the tokens of the claims whose wakes the record
// points at itself, or that the give-up settles, as the update returns them: each claim that has a
// resume above the mark's wake_row with no first turn and not closed, of the mark's suspended set
// of tokens or, under an unowned mark, any claim of the issue (wakeTakenUnderMark). The update
// changes none of the columns that choose those resumes, so this reads the starts of the same
// claims and does not choose them again. The starts are the starts for those claims above last,
// the mark's last_row, that have a wake's own shape (wakeStartRow), each read by the claim it
// names, or by its role's own claim where it names none (startNamesClaimIn). A root architect's
// entry start and a production check's look are no wake's start, and keep their task. retell
// answers the task a start carries from now on, from the wake kind and the detail the start
// carries (record.SuperviseRequest.WakeKind and WakeDetail), which its task was rendered with, and
// from the task it carries now (PodRelease.WakeTask). The claim's resume shows only that such a
// wake was taken: its kind can be another wake's. A start for a claim with no such resume is no
// such wake's, and keeps its task, and so does a start an earlier daemon queued with no detail
// (retellStarts). With no claim or a nil retell, it writes nothing. A record with no mark points
// at no resume, so it has no claim.
func retellWakesUnderRelease(ctx context.Context, tx pgx.Tx, issue string, claims []string, last int64, retell func(kind, detail, task string) string) error {
	if retell == nil || len(claims) == 0 {
		return nil
	}
	return retellStarts(ctx, tx, issue, retell, `where outbox.issue = $1 and outbox.id > $2 and `+wakeStartRow+`
		and `+startNamesClaimIn("$3::text[]"), issue, last, claims)
}

// retellStarts rewrites, through tx, the task of each start of issue's wakes that it reads, for
// its three callers: a cancel (retellWakesOf), the release's record (retellWakesUnderRelease), and
// the finish of a replacement that took a pod a pause held (FinishPodReplacement). choose is the
// rest of the statement after `from outbox`, the joins and the where clause that choose those
// starts, over args. The statement reads, for each start in the order of its outbox id, its outbox
// id, its role, its task ("" for none), the wake kind it carries (record.SuperviseRequest.WakeKind),
// and the wake's detail
// (record.SuperviseRequest.WakeDetail), NULL where the payload carries none. That kind and that
// detail are what WakeTask rendered the start's task with. retell answers the task the start
// carries from now on: WakeTask of that kind and detail in other words, rendered again
// (workflow's retellWakeTask). Only the task changes: the start keeps its role, generation, wake
// kind, detail, pause and the rest of its payload. A start whose task retell answers unchanged is
// not written.
//
// A start that carries no detail and a task is a start an earlier daemon queued, before the start
// carried the detail. Its task cannot be rendered again, and no words are cut out of it either. So
// it keeps its task as it is, and the transaction logs why, once it commits (logStartWithoutDetail).
// Its words are the words the earlier daemon chose for the state it saw. A start with no task, such
// as a pause's owed launch, has nothing to retell. Each caller chooses only a wake's own start
// (wakeStartRow), which carries a wake kind. A start with a detail and no wake kind is no wake's
// start: record's validateOutboxPayload refuses one when it is written and when it is read, and
// no caller chooses one, so its task is not rendered again either.
func retellStarts(ctx context.Context, tx pgx.Tx, issue string, retell func(kind, detail, task string) string, choose string, args ...any) error {
	// startsToRetell is what the Scan below reads of each start, in the Scan's order.
	const startsToRetell = `select outbox.id, outbox.payload->>'role', coalesce(outbox.payload->>'task', ''),
		outbox.payload->>'wakeKind', outbox.payload->>'wakeDetail' from outbox `
	rows, err := tx.Query(ctx, startsToRetell+choose+` order by outbox.id`, args...)
	if err != nil {
		return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
	}
	type retold struct {
		id   int64
		task string
	}
	var writes []retold
	for rows.Next() {
		var id int64
		var role, task, kind string
		var detail *string
		if err := rows.Scan(&id, &role, &task, &kind, &detail); err != nil {
			rows.Close()
			return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
		}
		if task == "" {
			continue
		}
		if detail == nil {
			logStartWithoutDetail(ctx, issue, id, role, kind, task, "its task is kept as it is")
			continue
		}
		if told := retell(kind, *detail, task); told != task {
			writes = append(writes, retold{id: id, task: told})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
	}
	for _, w := range writes {
		if _, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{task}', to_jsonb($2::text)) where id = $1`,
			w.id, w.task); err != nil {
			return fmt.Errorf("rewrite the task of outbox row %d, the start of a wake of %s: %w", w.id, issue, err)
		}
	}
	return nil
}

// logStartWithoutDetail logs, once the caller's transaction commits, that outbox row id, the start
// of issue's role for a wake of kind, carries no detail (record.SuperviseRequest.WakeDetail), and
// what the transaction did with it instead of rendering its task again: what. Only a start an
// earlier daemon queued is such a start, so the line is rare. The line carries task, the task of
// that start, as one value, which slog writes on the same line. A retell keeps the start in the
// outbox (retellStarts), and the line's task is the task the role reads. A cancel deletes the
// start in the same transaction (dropWakesUnderRelease), and the line is then the one record of
// that task, such as the text of a CI settlement that the cancel's resume does not carry.
//
// The line goes to the logger of the caller's transaction (pg.LoggerOf), as the store's other lines
// about a transaction do.
func logStartWithoutDetail(ctx context.Context, issue string, id int64, role, kind, task, what string) {
	log := pg.LoggerOf(ctx)
	pg.OnCommit(ctx, func() {
		log.Warn("store: the start of a wake that an earlier daemon queued carries no detail, so its task cannot be told again; "+what,
			"issue", issue, "row", id, "role", role, "kind", kind, "task", task)
	})
}

// MarkPodResumeReady stamps when the replacement pod was Ready. It is written once, by the first
// observation: a second observation of the same resume leaves the first time, which is the one
// R5 measures.
func (s *Store) MarkPodResumeReady(ctx context.Context, id int64, at time.Time) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set pod_ready_at = $2 where id = $1 and pod_ready_at is null`, id, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("stamp pod resume %d ready: %w", id, err)
	}
	return nil
}

// MarkPodResumeFirstTurn stamps the woken role's first turn, which ends the resume R5 measures.
// It is written once, as the pod-ready stamp is.
func (s *Store) MarkPodResumeFirstTurn(ctx context.Context, id int64, at time.Time) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set first_turn_at = $2 where id = $1 and first_turn_at is null`, id, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("stamp pod resume %d with its first turn: %w", id, err)
	}
	return nil
}

// MarkPodResumeStuck records a resume with no first turn ten minutes after its wake.
func (s *Store) MarkPodResumeStuck(ctx context.Context, id int64) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set stuck = true where id = $1`, id)
		return err
	})
	if err != nil {
		return fmt.Errorf("mark pod resume %d stuck: %w", id, err)
	}
	return nil
}

// StuckPodResumes are the resumes whose stuck clock started at or before the bound, with no first
// turn and no stuck mark yet: the ones the daemon warns about and counts, read once per pass so
// each warns once. The stranded report reads UnfinishedPodResumesTx instead, which keeps a marked
// row.
func (s *Store) StuckPodResumes(ctx context.Context, project string, before time.Time) ([]PodResume, error) {
	return ReadOnly(ctx, s.pool, "read the unfinished resumes of "+project, func(ctx context.Context, tx pgx.Tx) ([]PodResume, error) {
		return podResumesWithoutAFirstTurn(ctx, tx, project, before, true)
	})
}

// UnfinishedPodResumesTx are the resumes of project the stranded report judges R6 on, read
// through tx's snapshot: those of each pod's newest release that suspended a role, whose stuck
// clock started at or before the bound and whose woken role has not taken its first turn, the
// ones a stuck pass has already marked included — a resume marked stuck is exactly a pod a wake
// never brought back, so dropping it would take the claim out of the report the moment the
// warning was written.
//
// A resume of an older release that suspended a role is left out, whatever became of it: the
// claim it was for has been released again since, which is a pod the daemon has just let go
// rather than one a wake never brought back. Reading those too would list a role as stranded
// the moment its next release was recorded.
//
// A release that suspended no role is no such later release, whichever rule wrote it, and the
// subquery's filter on a roles column that is not empty is what keeps it out. Two releases
// record their roles empty: every release of a pod no claim of the issue can use
// (workflow.UnownedPodRelease), which changes no claim, and the rare idle release whose every
// role stop found a claim that had failed or retired since the mark. After either one a role an
// earlier release left `released` is still released, still woken and still without a first
// turn, which is the stranded claim this read is for, and counting either as the pod's newest
// release would drop exactly those rows from the report's released-claim arm. So the filter is
// of what a release did and never of which rule wrote it.
//
// A resume a pause held pairs with no release (Release 0, decision 15 of dispatch://INFRA-3759),
// so the newest release names none of it. It is kept until a release that suspended a role is
// recorded after it, by the same filter: such a release has let its pod go again.
//
// The stranded report and the state route both read it beside the claims they judge it against,
// in the transaction they have already begun, so the wakes and the released claims they belong
// to come from one moment. There is no form of this read on the pool: every caller of it is
// already inside a transaction of this pool, and asking the pool for a second connection while
// holding one of its own is how a pool of a busy deployment deadlocks (INFRA-3169).
func (s *Store) UnfinishedPodResumesTx(ctx context.Context, tx pgx.Tx, project string, before time.Time) ([]PodResume, error) {
	return podResumesWithoutAFirstTurn(ctx, tx, project, before, false)
}

// podResumesWithoutAFirstTurn is the transaction read of the resumes an unowned pass or a
// stranded report needs. A resume a release closed (closed_at) is left out of each: it is a wake
// of a pod that is gone, which no warning and no stranded report has anything to say about.
//
// Each reads the resume's stuck clock (clock_at), never the wake's own moment (at), and passes
// over every resume of a project paused now: the pause holds the launch the resume waits for, and
// its resume starts the clock again.
// A queued launch has not been let out, so its clock is not running either.
func podResumesWithoutAFirstTurn(ctx context.Context, tx pgx.Tx, project string, before time.Time, unmarked bool) ([]PodResume, error) {
	rows, err := tx.Query(ctx, podResumesWithoutAFirstTurnQuery(unmarked), project, before)
	if err != nil {
		return nil, fmt.Errorf("read the unfinished resumes of %s: %w", project, err)
	}
	defer rows.Close()
	var out []PodResume
	for rows.Next() {
		var r PodResume
		if err := rows.Scan(&r.ID, &r.Release, &r.Project, &r.Issue, &r.Role, &r.Claim, &r.Kind, &r.At, &r.ClockAt, &r.Pause, &r.Stuck); err != nil {
			return nil, fmt.Errorf("read the unfinished resumes of %s: %w", project, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func podResumesWithoutAFirstTurnQuery(unmarked bool) string {
	query := `select id, release_id, project, issue, role, claim, kind, at, clock_at, coalesce(pause_id, 0), stuck
		from pod_resumes r where project = $1 and first_turn_at is null and closed_at is null and clock_at <= $2
		and not queued and not exists (select 1 from project_pauses p where lower(p.project) = r.project and p.ended_at is null)`
	if unmarked {
		query += ` and not stuck`
	} else {
		query += ` and (release_id = (select max(id) from pod_releases
			where project = r.project and issue = r.issue and roles <> '')
			or (pause_id is not null and not exists (select 1 from pod_releases
				where project = r.project and issue = r.issue and roles <> '' and id > r.seen_release)))`
	}
	return query + ` order by id`
}

// RecordPodHold records one pass of the idle rule that kept a pod past the idle period, as the
||||||| base
// SettleUnrecordedRelease is the last write of a teardown that gives up on the release's record
// (internal/daemon's releaseIssue): a write of the record that still fails at or past
// workflow.WakeHeldForRelease after the release's mark. It writes nothing to pod_releases, so the
// release records hold no row of this release, and it clears the mark, in place of
// ClearIssueRelease. release is the mark the record names, or 0 for the issue's mark, as for
// RecordPodRelease. Where a record names that mark after all (a write that committed and then
// answered an error), the record stands: this writes nothing, leaves the mark, and answers
// recorded true, and the teardown runs again and reads that record (ReleaseDecision.PodTaken). So
// no resume that a record pointed at its release is changed here.
//
// Otherwise it settles each wake taken while the release stood, the resumes the record would
// point at itself: a resume of the issue above the mark's wake_row, with no first turn and not
// closed, of a claim whose token is in the mark's suspended set or, under an unowned mark, of any
// claim. The start that such a wake queued waits for the teardown row (record's outboxInOrder), so
// it is the claim's one start, in the pod that comes back, as after a recorded release. The
// resume pairs with release 0. The release it ends has no row, and the release before it, which
// the take read (LatestPodRelease), did not take this pod. A
// resume of release 0 that no pause holds is the resume of no release, as the first wake of an
// issue is: the stranded report leaves it out (UnfinishedPodResumesTx), and the stuck warning
// still reads it. Its seen_release stays the issue's newest release when the wake was taken
// (RecordPodWakeTx). While the mark stands, a record of the issue's release names that mark
// (RecordPodRelease), none does, and this writes none, so that is still the issue's newest
// release. Its time and its stuck clock (clock_at) move to at where they were earlier, as the
// record moves them, because the pod starts to come back at the release's end, and at is the
// time of this release's give-up, which the close compares strictly with a resume's own time. So
// the role's next wake does not close the resume as one whose pod went away (ClosePodGoneResume),
// the open resume refuses that wake's take (pod_resumes_one_open_per_claim), and the role gets no
// second start. A release recorded later, or a later release that gives up on its record, takes
// the pod again and lets the next wake close it, as it does for every such resume. A held wake
// keeps its pause. The same transaction retells the start of each such wake in the release's
// words (retellWakesUnderRelease, wakeTask), since the pod is gone, ends every running hold streak
// of the pod, as the record does, records that the teardown gave up on the record of the mark at
// at (recordReleaseGiveUp, pod_release_give_ups), and then deletes the mark (deleteIssueRelease).
// With no mark, or no such resume, it changes no resume, and with no mark it records no give-up.
// The rule of the resumes it settles is the record's own (wakeTakenUnderMark).
//
// The settle, the retell, the give-up's row and the delete of the mark are one transaction, under
// the mark's lock, so each wake of the issue is taken either before it or after it. A take locks
// the mark first (lockReleaseMark; PodRecords.TakePodWake). A take that committed before this
// locked the mark is a wake taken under the mark: this settles its resume and retells its start in
// the release's words. A take that comes while this runs waits for its commit and then finds no
// mark: it pairs with the newest release recorded (LatestPodRelease), as every wake after a
// release's end does, and the read of what stopped its role (StoppingPauseTx) takes the give-up's
// row as the end of this release, as it takes a recorded release's time. So a wake of a role that
// a pause stopped before this release is told the release's words whether it is taken before this
// transaction or after it, and a wake of a role no pause stopped is told them because this release
// stopped it.
//
// The transaction takes RecordPodRelease's lock order, through the same steps (lockMarkForRecord):
// the issue's release mark `for update`, then, before it writes anything, the project's open pause
// row `for share` (LockOpenPauseByTokenTx). So it orders against a take, a cancel and a project's
// resume as the record does (PodRecords.TakePodWake gives the whole lock order), and it reads the
// record that names the mark under the mark's lock.
func (s *Store) SettleUnrecordedRelease(ctx context.Context, project, issue string, release int64, at time.Time,
	wakeTask func(kind, detail, task string) string) (recorded bool, err error) {
	if project == "" || issue == "" {
		return false, errors.New("settling the wakes of an unrecorded release needs its project and issue")
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded = false
		_, last, record, err := lockMarkForRecord(ctx, tx, project, issue, release)
		if err != nil {
			return err
		}
		if record != 0 {
			recorded = true
			return nil
		}
		rows, err := tx.Query(ctx, `with settled as (update pod_resumes r set release_id = 0,
			at = greatest(r.at, $3), clock_at = greatest(r.clock_at, $3)
			from issue_releases m where m.project = $1 and m.issue = $2 and `+wakeTakenUnderMark+`
			returning r.claim)
			select distinct claim from settled`,
			project, issue, at)
		if err != nil {
			return fmt.Errorf("settle the wakes taken during the release: %w", err)
		}
		woken, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("settle the wakes taken during the release: %w", err)
		}
		if err := retellWakesUnderRelease(ctx, tx, issue, woken, last, wakeTask); err != nil {
			return err
		}
		if err := endPodHoldStreaks(ctx, tx, project, issue, ""); err != nil {
			return err
		}
		if err := recordReleaseGiveUp(ctx, tx, project, issue, at); err != nil {
			return err
		}
		return deleteIssueRelease(ctx, tx, project, issue)
	})
	if err != nil {
		return false, fmt.Errorf("settle the wakes of the unrecorded release of %s: %w", issue, err)
	}
	return recorded, nil
}

// wakeTakenUnderMark is the rule of which resumes are the wakes taken while a release stood, over
// the outer tables pod_resumes `r` and issue_releases `m`, the release's mark: a resume of the
// mark's issue above its wake_row, of a claim whose token is in its suspended set, or of any claim
// where the mark took an unowned pod, with no first turn and not closed. The record
// and the teardown that gives up on that record settle the same set of wakes.
const wakeTakenUnderMark = `r.project = m.project and r.issue = m.issue
	and r.id > m.wake_row and (m.kind = 'unowned' or r.claim = any(m.suspended)) and r.first_turn_at is null and r.closed_at is null`

// lockMarkForRecord takes, through tx, the first steps of a release's record (RecordPodRelease)
// and of the teardown that gives up on that record (SettleUnrecordedRelease), in their lock order.
// It locks issue's release mark `for update` and answers its last_row as last (0 with no mark). It
// answers as named the mark a record names: release, or, where that is zero, the issue's mark (0
// where neither stands). Where a record of named stands, it answers that record's id as recorded
// and locks nothing more. Otherwise, before the caller writes anything, it locks the project's open
// pause row `for share` (LockOpenPauseByTokenTx), and recorded is 0, which no record's id is.
func lockMarkForRecord(ctx context.Context, tx pgx.Tx, project, issue string, release int64) (named, last, recorded int64, err error) {
	var mark int64
	err = tx.QueryRow(ctx, `select id, last_row from issue_releases where project = $1 and issue = $2 for update`,
		project, issue).Scan(&mark, &last)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, 0, fmt.Errorf("lock the release mark: %w", err)
	}
	named = release
	if named == 0 {
		named = mark
	}
	if named != 0 {
		err := tx.QueryRow(ctx, `select id from pod_releases where issue_release_id = $1`, named).Scan(&recorded)
		if err == nil {
			return named, last, recorded, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, 0, fmt.Errorf("read the record of the release's mark: %w", err)
		}
	}
	if _, _, err := LockOpenPauseByTokenTx(ctx, tx, project); err != nil {
		return 0, 0, 0, err
	}
	return named, last, 0, nil
}

// recordReleaseGiveUp records, through tx, that the teardown of issue's release gave up on its
// record at at (pod_release_give_ups): one row for the mark that stands, which the caller holds
// `for update` and deletes after this in the same transaction (SettleUnrecordedRelease), and none
// where no mark stands. at is the moment that release ended. The two reads of a pause's stop
// compare the stop's end against it as against a recorded release's time (podReleaseEnded), the
// close of a resume whose pod went away closes a resume written before it (ClosePodGoneResume),
// and no other read counts the row as a release.
func recordReleaseGiveUp(ctx context.Context, tx pgx.Tx, project, issue string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into pod_release_give_ups (project, issue, issue_release_id, at)
		select project, issue, id, $3 from issue_releases where project = $1 and issue = $2`, project, issue, at); err != nil {
		return fmt.Errorf("record the give-up of the release of %s: %w", issue, err)
	}
	return nil
}

// retellWakesUnderRelease rewrites the task of each start that a wake taken under the release's
// mark queued, for the release's record (RecordPodRelease) and for the teardown that gives up on
// that record (SettleUnrecordedRelease). claims are the tokens of the claims whose wakes the record
// points at itself, or that the give-up settles, as the update returns them: each claim that has a
// resume above the mark's wake_row with no first turn and not closed, of the mark's suspended set
// of tokens or, under an unowned mark, any claim of the issue (wakeTakenUnderMark). The update
// changes none of the columns that choose those resumes, so this reads the starts of the same
// claims and does not choose them again. The starts are the starts for those claims above last,
// the mark's last_row, that have a wake's own shape (wakeStartRow), each read by the claim it
// names, or by its role's own claim where it names none (startNamesClaimIn). A root architect's
// entry start and a production check's look are no wake's start, and keep their task. retell
// answers the task a start carries from now on, from the wake kind and the detail the start
// carries (record.SuperviseRequest.WakeKind and WakeDetail), which its task was rendered with, and
// from the task it carries now (PodRelease.WakeTask). The claim's resume shows only that such a
// wake was taken: its kind can be another wake's. A start for a claim with no such resume is no
// such wake's, and keeps its task, and so does a start an earlier daemon queued with no detail
// (retellStarts). With no claim or a nil retell, it writes nothing. A record with no mark points
// at no resume, so it has no claim.
func retellWakesUnderRelease(ctx context.Context, tx pgx.Tx, issue string, claims []string, last int64, retell func(kind, detail, task string) string) error {
	if retell == nil || len(claims) == 0 {
		return nil
	}
	return retellStarts(ctx, tx, issue, retell, `where outbox.issue = $1 and outbox.id > $2 and `+wakeStartRow+`
		and `+startNamesClaimIn("$3::text[]"), issue, last, claims)
}

// retellStarts rewrites, through tx, the task of each start of issue's wakes that it reads, for
// its three callers: a cancel (retellWakesOf), the release's record (retellWakesUnderRelease), and
// the finish of a replacement that took a pod a pause held (FinishPodReplacement). choose is the
// rest of the statement after `from outbox`, the joins and the where clause that choose those
// starts, over args. The statement reads, for each start in the order of its outbox id, its outbox
// id, its role, its task ("" for none), the wake kind it carries (record.SuperviseRequest.WakeKind),
// and the wake's detail
// (record.SuperviseRequest.WakeDetail), NULL where the payload carries none. That kind and that
// detail are what WakeTask rendered the start's task with. retell answers the task the start
// carries from now on: WakeTask of that kind and detail in other words, rendered again
// (workflow's retellWakeTask). Only the task changes: the start keeps its role, generation, wake
// kind, detail, pause and the rest of its payload. A start whose task retell answers unchanged is
// not written.
//
// A start that carries no detail and a task is a start an earlier daemon queued, before the start
// carried the detail. Its task cannot be rendered again, and no words are cut out of it either. So
// it keeps its task as it is, and the transaction logs why, once it commits (logStartWithoutDetail).
// Its words are the words the earlier daemon chose for the state it saw. A start with no task, such
// as a pause's owed launch, has nothing to retell. Each caller chooses only a wake's own start
// (wakeStartRow), which carries a wake kind. A start with a detail and no wake kind is no wake's
// start: record's validateOutboxPayload refuses one when it is written and when it is read, and
// no caller chooses one, so its task is not rendered again either.
func retellStarts(ctx context.Context, tx pgx.Tx, issue string, retell func(kind, detail, task string) string, choose string, args ...any) error {
	// startsToRetell is what the Scan below reads of each start, in the Scan's order.
	const startsToRetell = `select outbox.id, outbox.payload->>'role', coalesce(outbox.payload->>'task', ''),
		outbox.payload->>'wakeKind', outbox.payload->>'wakeDetail' from outbox `
	rows, err := tx.Query(ctx, startsToRetell+choose+` order by outbox.id`, args...)
	if err != nil {
		return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
	}
	type retold struct {
		id   int64
		task string
	}
	var writes []retold
	for rows.Next() {
		var id int64
		var role, task, kind string
		var detail *string
		if err := rows.Scan(&id, &role, &task, &kind, &detail); err != nil {
			rows.Close()
			return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
		}
		if task == "" {
			continue
		}
		if detail == nil {
			logStartWithoutDetail(ctx, issue, id, role, kind, task, "its task is kept as it is")
			continue
		}
		if told := retell(kind, *detail, task); told != task {
			writes = append(writes, retold{id: id, task: told})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the starts of %s's wakes to tell again: %w", issue, err)
	}
	for _, w := range writes {
		if _, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{task}', to_jsonb($2::text)) where id = $1`,
			w.id, w.task); err != nil {
			return fmt.Errorf("rewrite the task of outbox row %d, the start of a wake of %s: %w", w.id, issue, err)
		}
	}
	return nil
}

// logStartWithoutDetail logs, once the caller's transaction commits, that outbox row id, the start
// of issue's role for a wake of kind, carries no detail (record.SuperviseRequest.WakeDetail), and
// what the transaction did with it instead of rendering its task again: what. Only a start an
// earlier daemon queued is such a start, so the line is rare. The line carries task, the task of
// that start, as one value, which slog writes on the same line. A retell keeps the start in the
// outbox (retellStarts), and the line's task is the task the role reads. A cancel deletes the
// start in the same transaction (dropWakesUnderRelease), and the line is then the one record of
// that task, such as the text of a CI settlement that the cancel's resume does not carry.
//
// The line goes to the logger of the caller's transaction (scopeLog), as the store's other lines
// about a transaction do.
func logStartWithoutDetail(ctx context.Context, issue string, id int64, role, kind, task, what string) {
	log := scopeLog(ctx)
	OnCommit(ctx, func() {
		log.Warn("store: the start of a wake that an earlier daemon queued carries no detail, so its task cannot be told again; "+what,
			"issue", issue, "row", id, "role", role, "kind", kind, "task", task)
	})
}

// MarkPodResumeReady stamps when the replacement pod was Ready. It is written once, by the first
// observation: a second observation of the same resume leaves the first time, which is the one
// R5 measures.
func (s *Store) MarkPodResumeReady(ctx context.Context, id int64, at time.Time) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set pod_ready_at = $2 where id = $1 and pod_ready_at is null`, id, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("stamp pod resume %d ready: %w", id, err)
	}
	return nil
}

// MarkPodResumeFirstTurn stamps the woken role's first turn, which ends the resume R5 measures.
// It is written once, as the pod-ready stamp is.
func (s *Store) MarkPodResumeFirstTurn(ctx context.Context, id int64, at time.Time) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set first_turn_at = $2 where id = $1 and first_turn_at is null`, id, at)
		return err
	})
	if err != nil {
		return fmt.Errorf("stamp pod resume %d with its first turn: %w", id, err)
	}
	return nil
}

// MarkPodResumeStuck records a resume with no first turn ten minutes after its wake.
func (s *Store) MarkPodResumeStuck(ctx context.Context, id int64) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set stuck = true where id = $1`, id)
		return err
	})
	if err != nil {
		return fmt.Errorf("mark pod resume %d stuck: %w", id, err)
	}
	return nil
}

// StuckPodResumes are the resumes whose stuck clock started at or before the bound, with no first
// turn and no stuck mark yet: the ones the daemon warns about and counts, read once per pass so
// each warns once. The stranded report reads UnfinishedPodResumesTx instead, which keeps a marked
// row.
func (s *Store) StuckPodResumes(ctx context.Context, project string, before time.Time) ([]PodResume, error) {
	return ReadOnly(ctx, s.pool, "read the unfinished resumes of "+project, func(ctx context.Context, tx pgx.Tx) ([]PodResume, error) {
		return podResumesWithoutAFirstTurn(ctx, tx, project, before, true)
	})
}

// UnfinishedPodResumesTx are the resumes of project the stranded report judges R6 on, read
// through tx's snapshot: those of each pod's newest release that suspended a role, whose stuck
// clock started at or before the bound and whose woken role has not taken its first turn, the
// ones a stuck pass has already marked included — a resume marked stuck is exactly a pod a wake
// never brought back, so dropping it would take the claim out of the report the moment the
// warning was written.
//
// A resume of an older release that suspended a role is left out, whatever became of it: the
// claim it was for has been released again since, which is a pod the daemon has just let go
// rather than one a wake never brought back. Reading those too would list a role as stranded
// the moment its next release was recorded.
//
// A release that suspended no role is no such later release, whichever rule wrote it, and the
// subquery's filter on a roles column that is not empty is what keeps it out. Two releases
// record their roles empty: every release of a pod no claim of the issue can use
// (workflow.UnownedPodRelease), which changes no claim, and the rare idle release whose every
// role stop found a claim that had failed or retired since the mark. After either one a role an
// earlier release left `released` is still released, still woken and still without a first
// turn, which is the stranded claim this read is for, and counting either as the pod's newest
// release would drop exactly those rows from the report's released-claim arm. So the filter is
// of what a release did and never of which rule wrote it.
//
// A resume a pause held pairs with no release (Release 0, decision 15 of dispatch://INFRA-3759),
// so the newest release names none of it. It is kept until a release that suspended a role is
// recorded after it, by the same filter: such a release has let its pod go again.
//
// The stranded report and the state route both read it beside the claims they judge it against,
// in the transaction they have already begun, so the wakes and the released claims they belong
// to come from one moment. There is no form of this read on the pool: every caller of it is
// already inside a transaction of this pool, and asking the pool for a second connection while
// holding one of its own is how a pool of a busy deployment deadlocks (INFRA-3169).
func (s *Store) UnfinishedPodResumesTx(ctx context.Context, tx pgx.Tx, project string, before time.Time) ([]PodResume, error) {
	return podResumesWithoutAFirstTurn(ctx, tx, project, before, false)
}

// podResumesWithoutAFirstTurn is the transaction read of the resumes an unowned pass or a
// stranded report needs. A resume a release closed (closed_at) is left out of each: it is a wake
// of a pod that is gone, which no warning and no stranded report has anything to say about.
//
// Each reads the resume's stuck clock (clock_at), never the wake's own moment (at), and passes
// over every resume of a project paused now: the pause holds the launch the resume waits for, and
// its resume starts the clock again.
// A queued launch has not been let out, so its clock is not running either.
func podResumesWithoutAFirstTurn(ctx context.Context, tx pgx.Tx, project string, before time.Time, unmarked bool) ([]PodResume, error) {
	rows, err := tx.Query(ctx, podResumesWithoutAFirstTurnQuery(unmarked), project, before)
	if err != nil {
		return nil, fmt.Errorf("read the unfinished resumes of %s: %w", project, err)
	}
	defer rows.Close()
	var out []PodResume
	for rows.Next() {
		var r PodResume
		if err := rows.Scan(&r.ID, &r.Release, &r.Project, &r.Issue, &r.Role, &r.Claim, &r.Kind, &r.At, &r.ClockAt, &r.Pause, &r.Stuck); err != nil {
			return nil, fmt.Errorf("read the unfinished resumes of %s: %w", project, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func podResumesWithoutAFirstTurnQuery(unmarked bool) string {
	query := `select id, release_id, project, issue, role, claim, kind, at, clock_at, coalesce(pause_id, 0), stuck
		from pod_resumes r where project = $1 and first_turn_at is null and closed_at is null and clock_at <= $2
		and not queued and not exists (select 1 from project_pauses p where lower(p.project) = r.project and p.ended_at is null)`
	if unmarked {
		query += ` and not stuck`
	} else {
		query += ` and (release_id = (select max(id) from pod_releases
			where project = r.project and issue = r.issue and roles <> '')
			or (pause_id is not null and not exists (select 1 from pod_releases
				where project = r.project and issue = r.issue and roles <> '' and id > r.seen_release)))`
	}
	return query + ` order by id`
}

// RecordPodHold records one pass of the idle rule that kept a pod past the idle period, as the
=======
// RecordPodHold records one pass of the pod rule that kept a pod past the quiet period, as the
>>>>>>> theirs
// first pass of a streak or as another pass of the one that is running: the row is keyed by the
// pod and the rule's reason, so a reason read again only moves the streak's end on and counts
// the pass. greatest keeps At the newest pass read, so a pass recorded out of order never moves
// the streak's end backwards.
//
// Every streak of that pod under another reason ends in the same transaction: the rule reads one
// reason per pass — the first condition that held the pod — so a pass that reads a new reason is
// a pass that no longer reads the old one.
func (s *Store) RecordPodHold(ctx context.Context, hold PodHold) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return RecordPodHoldTx(ctx, tx, hold)
	}); err != nil {
		return fmt.Errorf("record the hold of %s: %w", hold.Issue, err)
	}
	return nil
}

// RecordPodHoldTx records hold inside the caller's transaction.
func RecordPodHoldTx(ctx context.Context, tx pgx.Tx, hold PodHold) error {
	if hold.Project == "" || hold.Issue == "" || hold.Reason == "" {
		return errors.New("a pod hold record needs its project, issue and reason")
	}
	if err := endPodHoldStreaks(ctx, tx, hold.Project, hold.Issue, hold.Reason); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into pod_holds (project, issue, reason, detail, first_at, at, passes)
		values ($1, $2, $3, $4, $5, $5, 1)
		on conflict (project, issue, reason) where not ended do update
		set detail = excluded.detail, at = greatest(pod_holds.at, excluded.at), passes = pod_holds.passes + 1`,
		hold.Project, hold.Issue, hold.Reason, hold.Detail, hold.At)
	return err
}

// EndPodHoldStreaks ends every hold streak of a pod: the daemon's own call for a pass of the pod
// rule that held the pod for no reason worth a row — it was released, it is not quiet yet, or it
// has no pod at all — after which the next pass that does read a reason opens a streak of its own.
func (s *Store) EndPodHoldStreaks(ctx context.Context, project, issue string) error {
	if project == "" || issue == "" {
		return errors.New("ending a pod's hold streaks needs its project and issue")
	}
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return endPodHoldStreaks(ctx, tx, project, issue, "")
	}); err != nil {
		return fmt.Errorf("end the hold streaks of %s: %w", issue, err)
	}
	return nil
}

// OpenPodHold is whether a hold streak of the pod is running. The release of a pod no claim owns
// needs it before it opens its decision transaction, because an issue whose Sandbox the runtime
// no longer holds still has a streak to end. The answer bounds a write and nothing else.
func (s *Store) OpenPodHold(ctx context.Context, project, issue string) (bool, error) {
	return ReadOnly(ctx, s.pool, "read whether a hold streak of "+issue+" is running", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return openPodHold(ctx, tx, project, issue)
	})
}

// openPodHold is the question that both OpenPodHold and readIdleView ask, through the transaction
// they each own, so a view's Holding and this answer read one question.
func openPodHold(ctx context.Context, tx pgx.Tx, project, issue string) (bool, error) {
	var holding bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from pod_holds where project = $1 and issue = $2 and not ended)`,
		project, issue).Scan(&holding); err != nil {
		return false, fmt.Errorf("read whether a hold streak of %s is running: %w", issue, err)
	}
	return holding, nil
}

const podHoldColumns = `id, project, issue, reason, detail, first_at, at, passes`

func scanPodHold(row pgx.Row, hold *PodHold) error {
	return row.Scan(&hold.ID, &hold.Project, &hold.Issue, &hold.Reason, &hold.Detail, &hold.FirstAt, &hold.At, &hold.Passes)
}

// StandingPodHoldsTx is the standing hold of each pod of project, keyed by its issue, read
// through the caller's transaction: the hold streak of that pod that no pass, release or other
// reason has ended. The state route reads it in its own snapshot, so the holds it shows and every
// other fact of that state come from one moment.
//
// A pod holds one running streak at most, because RecordPodHold ends every other reason's streak
// in the transaction that records a reason; rows older than that rule may leave more than one, and
// the read answers the streak of the newest pass.
func (s *Store) StandingPodHoldsTx(ctx context.Context, tx pgx.Tx, project string) (map[string]PodHold, error) {
	rows, err := tx.Query(ctx, `select distinct on (issue) `+podHoldColumns+`
		from pod_holds where project = $1 and not ended order by issue, at desc, id desc`, project)
	if err != nil {
		return nil, fmt.Errorf("read the standing pod holds of %s: %w", project, err)
	}
	defer rows.Close()
	holds := map[string]PodHold{}
	for rows.Next() {
		var h PodHold
		if err := scanPodHold(rows, &h); err != nil {
			return nil, fmt.Errorf("read the standing pod holds of %s: %w", project, err)
		}
		holds[h.Issue] = h
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the standing pod holds of %s: %w", project, err)
	}
	return holds, nil
}

// StandingPodHoldTx reads one issue's hold using the same newest-pass rule as StandingPodHoldsTx.
func (s *Store) StandingPodHoldTx(ctx context.Context, tx pgx.Tx, project, issue string) (PodHold, bool, error) {
	var hold PodHold
	err := scanPodHold(tx.QueryRow(ctx, `select `+podHoldColumns+`
		from pod_holds where project = $1 and issue = $2 and not ended order by at desc, id desc limit 1`,
		project, issue), &hold)
	if errors.Is(err, pgx.ErrNoRows) {
		return PodHold{}, false, nil
	}
	if err != nil {
		return PodHold{}, false, fmt.Errorf("read the standing pod hold of %s: %w", issue, err)
	}
	return hold, true, nil
}

// endPodHoldStreaks marks the running streaks of the pod ended through the caller's transaction.
// A streak already ended is left as it is, so its first_at, at and passes stay what the passes
// of that streak made them.
func endPodHoldStreaks(ctx context.Context, tx pgx.Tx, project, issue, except string) error {
	_, err := tx.Exec(ctx, `update pod_holds set ended = true
		where project = $1 and issue = $2 and reason <> $3 and not ended`, project, issue, except)
	return err
}
