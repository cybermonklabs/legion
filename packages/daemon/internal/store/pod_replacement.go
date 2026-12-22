package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// PodReplacement is the record of a replacement of an issue's pod that may take a disk (R7 of
// #5285, GPT-6.1 Sol's points 1 and 2 on #5285): the daemon writes it before the
// runtime acts, and deletes it once the act is made, with every other record of a target the act
// took, in the transaction that queues the issue's architect's notice of what the act took
// (FinishPodReplacement), or once the runtime shows the act was not made (ForgetPodReplacement).
// Operation is the act's own identity, which keys the row (pod_replacements): two acts on the same
// pod are two rows, and no record is written over a row that stands (GPT-6.1 Sol's point 3 on #5285
// at fa9deb04). The one write over a standing row is a yield's (FinishPodReplacement), which moves
// the read of the record that yields onto the record it yields to and changes nothing of that
// record but its read. PodUID is the pod the act takes, "" where the issue's Sandbox ran no pod of
// its own. Act is what the act takes and the uid of its target
// (runtime.RecordedAct; GPT-6.1 Sol's point 4), which the daemon has the runtime read to say
// whether the act was made. WithPod is the act's runtime.TakenPod.WithPod: a launch's delete of the
// issue's Sandbox and its kept volume over PodUID, a live pod of that Sandbox, which takes that pod
// with the volume (Targets). PauseHoldID is the hold a project's pause had on the issue's pod when
// the record was written (project_pause_pod_holds.id), and 0 where none stood: the store reads it
// in the statement that writes the row (RecordPodReplacement), a yield keeps the larger of two on
// the record that stands, and the finish of an act that took the pod ends that hold where it still
// stands (FinishPodReplacement). Record is the daemon's own encoding of the replacement. The store
// keeps it whole: it answers the JSON value the daemon wrote, adds nothing to it, and writes
// another only where a yield's daemon answers one.
type PodReplacement struct {
	Operation   string
	Issue       string
	PodUID      string
	Act         runtime.RecordedAct
	WithPod     bool
	PauseHoldID int64
	Record      []byte
}

// Targets is every target the act r records takes: its own (Act), and, for a delete of the issue's
// Sandbox and its kept volume over a live pod of that Sandbox (WithPod), that pod (runtime.PodAct).
// It is the one rule of what an act takes, which the finish of a record reads to say which records
// go with it (FinishPodReplacement), and the daemon's sweep reads to say which records it decided
// (internal/daemon's finishReplacements; the Legion reviewer's Important on #5285 at 69e00593).
func (r PodReplacement) Targets() []runtime.RecordedAct {
	if r.WithPod && r.PodUID != "" {
		return []runtime.RecordedAct{r.Act, runtime.PodAct(r.PodUID)}
	}
	return []runtime.RecordedAct{r.Act}
}

// RecordPodReplacement writes r, the record of a replacement of one of project's issue pods, with
// the moment of this write. A row of r's operation that stands already is kept as it is: no record
// is written over another; only a yield moves a read onto a standing record (FinishPodReplacement).
// The record's PauseHoldID is the hold that stands on r's issue's pod as the insert's own statement
// reads it, whatever r carries. The hold it names says only which hold the finish may end. The
// finish takes the issue's pause lock and ends the hold of that id only where it still stands, so
// a hold that ended after this read keeps the end it has, and a hold opened after it, which this
// record never named, is not ended for this act.
//
// Before it writes, it reads the stops of the project's pauses in its own transaction
// (PauseStopFence of r's PodUID, the pod the act takes): where a stop covers that pod and the act
// was not decided over the clean read of every head of its disk (allHeadsClean), it writes nothing
// and answers runtime.ErrPauseStopCovers, so the act that waits on this record takes nothing. The
// record is the daemon's last write before the runtime acts on a round's replacement and on a
// launch's own, so a stop whose record committed after the daemon's last read of the stops and
// before this write is still read. The transaction takes the issue's pause lock (LockIssueForPause)
// before that read and holds no other lock before it, so it orders against a stop, which takes that
// lock before it writes its row, and waits on no lock a stop holds while the stop waits on it. A
// fence with nothing to read takes no lock (refusesTx).
func (s *Store) RecordPodReplacement(ctx context.Context, project string, r PodReplacement, allHeadsClean bool) error {
	if project == "" || r.Operation == "" || r.Issue == "" || r.Act.Takes == "" || r.Act.Target == "" || len(r.Record) == 0 {
		return errors.New("the record of a pod's replacement needs its project, its operation, its issue, what it takes, its target and the record")
	}
	fence := PauseStopFence{Pod: r.PodUID, AllHeadsClean: allHeadsClean}
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		stopped, err := fence.refusesTx(ctx, tx, project, r.Issue)
		if err != nil {
			return err
		}
		if stopped {
			return runtime.ErrPauseStopCovers
		}
		_, err = tx.Exec(ctx, `insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, with_pod, record, written_at, pause_hold_id)
			values ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, now(),
				(select id from project_pause_pod_holds where lower(project) = $1 and issue = $3 and ended_at is null))
			on conflict (project, operation) do nothing`,
			project, r.Operation, r.Issue, r.PodUID, string(r.Act.Takes), r.Act.Target, r.WithPod, string(r.Record))
		return err
	}); err != nil {
		return fmt.Errorf("record the replacement %s of %s's pod %s: %w", r.Operation, r.Issue, r.PodUID, err)
	}
	return nil
}

// replacementColumns is what scanReplacements reads of each row, in its order.
const replacementColumns = `operation, issue, pod_uid, takes, target_uid, with_pod, coalesce(pause_hold_id, 0), record::text`

// scanReplacements is every record rows hold, in their order: rows select replacementColumns.
func scanReplacements(rows pgx.Rows) ([]PodReplacement, error) {
	defer rows.Close()
	var standing []PodReplacement
	for rows.Next() {
		var (
			r             PodReplacement
			takes, record string
		)
		if err := rows.Scan(&r.Operation, &r.Issue, &r.PodUID, &takes, &r.Act.Target, &r.WithPod, &r.PauseHoldID, &record); err != nil {
			return nil, err
		}
		r.Act.Takes, r.Record = runtime.Takes(takes), []byte(record)
		standing = append(standing, r)
	}
	return standing, rows.Err()
}

// PodReplacements is every record of a replacement of project's issue pods that stands, oldest
// first.
func (s *Store) PodReplacements(ctx context.Context, project string) ([]PodReplacement, error) {
	var standing []PodReplacement
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select `+replacementColumns+`
			from pod_replacements where project = $1 order by written_at, operation`, project)
		if err != nil {
			return err
		}
		standing, err = scanReplacements(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the records of %s's pod replacements: %w", project, err)
	}
	return standing, nil
}

// PodReplacementFinish is what a finish of a record did (FinishPodReplacement).
type PodReplacementFinish struct {
	// Found is whether the record stood. A record that another finish took, or that a finish of
	// the same act took before, is not found, and nothing is queued for it.
	Found bool
	// Yielded is whether the finish yielded to the record of another act that took the target: it
	// took nothing and queued nothing, the read of its record moved onto that record where the
	// yield answered so, and its record went, so one record stands for the one act.
	Yielded bool
	// Took is every record the finish took, oldest first: the finished record and each record its
	// act took with it (takenWith). It is empty where the record was not found or the finish
	// yielded.
	Took []PodReplacement
	// Told is whether the notice was queued.
	Told bool
}

// FinishPodReplacement finishes the record of operation, a replacement of issue's pod whose act is
// made. In one transaction it deletes that record and every standing record of the issue that the
// act took with it (takenWith), and queues the act's notice, where there is one, as the issue's
// outbox row (insertOutboxRow). A target is taken once, so every act recorded on a target the act
// took is over once the act is made, and the issue's architect is told of it once (the Legion
// reviewer's Important 1 on #5285 at 7da847c0): two acts on one target each stand recorded under an
// operation of their own (a replacement by issue and the launch that replaced the round's pod while
// it waited, a launch that failed and the act after it, a launch that stopped before its delete and
// the next launch), and the runtime reads each made from the target alone. The finish first takes
// the issue's pause lock (LockIssueForPause), which every writer of the issue's pod hold takes
// first, and then every record of the issue with its row locked, oldest first, in one statement,
// and holds no row of the issue before it: two finishes of one issue take the rows in one order, so
// neither holds a row the other waits on while it waits itself, and neither is aborted as a
// deadlock (the Legion reviewer's fix 1 on #5285 at 4b123279). It then decides in Go which records
// go, by the targets each names (PodReplacement.Targets), so the rule of what an act takes is
// written once (the Legion reviewer's Important on #5285 at 69e00593).
//
// Where the act took the issue's pod (its targets name the pod's own act, runtime.PodAct), the
// finish ends the hold a project's pause had on that pod: the hold that the records it takes of
// that pod name (PodReplacement.PauseHoldID, the larger where they name two), as `deleted`
// (EndPausePodHoldTx), at the database's clock and never before the hold began, and only where
// that hold still stands. A hold that ended after its record was written stays as it ended, and a
// hold no record names stays. Once the hold has ended so, a wake of a role a pause stopped reads
// the pod as gone (StoppingPauseTx). wakeTask, where it is not nil, then retells in the same
// transaction each wake taken before it: the start (wakeStartRow) of each role of the issue whose
// resume is still open, with no first turn and not closed, whose task can say that the pause kept
// the pod. wakeTask answers the task such a start carries from now on, as PodRelease.WakeTask does
// for a release's record (retellStarts). A wake that read the hold before the end holds the
// hold's row `for share` until it commits (PauseOfWake; TakePodWake gives the lock order), so the
// end waits for that wake, and the retell reads its start.
//
// notice, where it is not nil, is asked for the act's notice in the same transaction, with every
// record the finish took (PodReplacementFinish.Took), so the notice is built from the reads of all
// of them and not only of the record the caller finishes (internal/daemon's tellingRecord; the
// Legion reviewer's item 2 on #5285 at 69e00593). It answers nil where the act owes nobody a
// notice: every read it took found nothing that origin does not hold. Its error is the finish's,
// which then takes nothing. The notice is queued exactly when the records go, so a store that refuses either
// keeps them all as they were, and a later finish of any of those records finds nothing and asks
// for no notice. A notice of an issue of another project than project is queued by no daemon of
// this one, so the records go with no row queued, and Told says so.
//
// yield, where it is not nil, is a finish whose caller's own call took nothing of the record's
// target: the runtime found the target taken already, and answered without asking the act's last
// word. Where a standing record of another act names that target beside its own (Targets: a
// launch's delete of the issue's Sandbox and its kept volume over the pod, WithPod), that act took
// it, and the finish yields to it (the Legion reviewer's Important on #5285 at 69e00593, path a):
// it takes nothing and asks for no notice, and in the same transaction yield is asked for that
// record's new record (onto, the newest such record) with the finished record's read beside its
// own, and the finished record goes. So the one act stands under one record, which tells the
// architect once its own act is confirmed and is forgotten alone where the runtime shows its act
// not made; no record of the call that took nothing is left to be read later as an act of its own
// (the Legion reviewer's Medium 1 on #5285 at 18d81dad). yield is handed onto and both, the two
// records oldest first as this finish holds them, so it weighs them by the order of their writes,
// as every notice of an act does. It answers onto's record carrying the read that tells of the two,
// so a read that found work before the call is told though the other act's own read failed (the
// Legion reviewer's Medium 1 on #5285 at 4b123279), or nil to keep onto's record as it is; its error
// is the finish's, which then changes nothing. The record that stands keeps the larger of the two
// records' pause holds (PauseHoldID): records of one act can be written on either side of a pause's
// hold of the pod, and the ids order the holds, so the daemon's clock and the database's are never
// compared. Where no such record stands, the finish takes what the act took, as every other finish
// does.
func (s *Store) FinishPodReplacement(ctx context.Context, project, issue, operation string,
	yield func(onto PodReplacement, both []PodReplacement) ([]byte, error),
	notice func(took []PodReplacement) (*IdleReleaseRow, error),
	wakeTask func(kind, detail, task string) string) (PodReplacementFinish, error) {
	var finish PodReplacementFinish
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		finish = PodReplacementFinish{}
		if err := LockIssueForPause(ctx, tx, issue); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select `+replacementColumns+`
			from pod_replacements where project = $1 and issue = $2 order by written_at, operation for update`, project, issue)
		if err != nil {
			return err
		}
		standing, err := scanReplacements(rows)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(standing, func(r PodReplacement) bool { return r.Operation == operation })
		if at < 0 {
			return nil
		}
		finish.Found = true
		finished := standing[at]
		if to, ok := yieldTarget(finished, standing); ok && yield != nil {
			onto := standing[to]
			both := []PodReplacement{standing[min(at, to)], standing[max(at, to)]}
			record, err := yield(onto, both)
			if err != nil {
				return err
			}
			if record != nil || finished.PauseHoldID > onto.PauseHoldID {
				var written any
				if record != nil {
					written = string(record)
				}
				if _, err := tx.Exec(ctx, `update pod_replacements set record = coalesce($4::jsonb, record),
					pause_hold_id = greatest(pause_hold_id, nullif($5::bigint, 0))
					where project = $1 and issue = $2 and operation = $3`,
					project, issue, onto.Operation, written, finished.PauseHoldID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `delete from pod_replacements where project = $1 and issue = $2 and operation = $3`,
				project, issue, operation); err != nil {
				return err
			}
			finish.Yielded = true
			return nil
		}
		took := takenWith(finished, standing)
		if err := endTakenPodHold(ctx, tx, project, issue, finished, took, wakeTask); err != nil {
			return err
		}
		operations := make([]string, 0, len(took))
		for _, r := range took {
			operations = append(operations, r.Operation)
		}
		if _, err := tx.Exec(ctx, `delete from pod_replacements where project = $1 and issue = $2 and operation = any($3)`,
			project, issue, operations); err != nil {
			return err
		}
		finish.Took = took
		if notice == nil {
			return nil
		}
		row, err := notice(finish.Took)
		if err != nil {
			return err
		}
		if row == nil || !claim.KeyOfProject(project, issue) {
			return nil
		}
		if _, err := insertOutboxRow(ctx, tx, project, issue, *row); err != nil {
			return err
		}
		finish.Told = true
		return nil
	})
	if err != nil {
		return PodReplacementFinish{}, fmt.Errorf("finish the replacement %s of %s's pod: %w", operation, issue, err)
	}
	return finish, nil
}

// takenWith is every record of standing, the issue's records oldest first with finished among
// them, that the act finished records takes, in standing's order: finished itself, and every
// other record by the targets each names (PodReplacement.Targets). The act takes its own targets.
// A record whose own act is on a taken target is over, and so is each target it names beside its
// own: the delete of a Sandbox took the live pod of that Sandbox (WithPod), so a record of that
// pod's own act goes too, whichever record of the Sandbox's delete is the one finished. Every
// record that names a taken target goes. A record that names a taken target beside its own act's
// target goes, but the target of its own act is not taken by that: the suspension of a pod takes
// no volume, so the finish of a round's act on the pod takes a launch's record of the Sandbox's
// delete over that pod, and no other record of that Sandbox. That launch's delete may not have
// come yet: the launch suspended the Sandbox over the pod and stopped before it, and the round's
// finish takes its record all the same, and tells from the read that tells most of the two. When
// the delete comes, with the next launch's record of it, its finish weighs that record's read, and
// not the earlier launch's (the Legion reviewer's Minor on #5285 at 4b123279).
func takenWith(finished PodReplacement, standing []PodReplacement) []PodReplacement {
	taken := map[runtime.RecordedAct]bool{}
	for _, target := range finished.Targets() {
		taken[target] = true
	}
	for grew := true; grew; {
		grew = false
		for _, r := range standing {
			if !taken[r.Act] {
				continue
			}
			for _, target := range r.Targets() {
				if !taken[target] {
					taken[target], grew = true, true
				}
			}
		}
	}
	var took []PodReplacement
	for _, r := range standing {
		if slices.ContainsFunc(r.Targets(), func(target runtime.RecordedAct) bool { return taken[target] }) {
			took = append(took, r)
		}
	}
	return took
}

// yieldTarget is the place in standing, the issue's records oldest first, of the newest record that
// names the act that finished records as a target it takes beside its own (PodReplacement.Targets):
// another act took that target with its own. ok is false where none does.
func yieldTarget(finished PodReplacement, standing []PodReplacement) (to int, ok bool) {
	for i, r := range slices.Backward(standing) {
		if r.Act != finished.Act && slices.Contains(r.Targets(), finished.Act) {
			return i, true
		}
	}
	return -1, false
}

// ForgetPodReplacement deletes the record of operation, a replacement of issue's pod whose act was
// not made: the runtime shows the target still in use, or the act's last word refused it. It
// deletes that record alone, since an act not made says nothing of another act on the same
// target, which the runtime reads of its own.
func (s *Store) ForgetPodReplacement(ctx context.Context, project, issue, operation string) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from pod_replacements where project = $1 and issue = $2 and operation = $3`, project, issue, operation)
		return err
	}); err != nil {
		return fmt.Errorf("forget the replacement %s of %s's pod: %w", operation, issue, err)
	}
	return nil
}

// endTakenPodHold ends, through tx, which holds issue's pause lock, the hold a project's pause had
// on issue's pod where finished's act took that pod (FinishPodReplacement says when and which), and
// then retells through wakeTask the wakes of the issue that are still coming back. took is every
// record the act takes, finished among them (takenWith). project is the project token, as
// pod_replacements and pod_resumes hold it; the hold carries the pause's Dispatch key.
func endTakenPodHold(ctx context.Context, tx pgx.Tx, project, issue string, finished PodReplacement, took []PodReplacement,
	wakeTask func(kind, detail, task string) string) error {
	pod := runtime.PodAct(finished.PodUID)
	if finished.PodUID == "" || !slices.Contains(finished.Targets(), pod) {
		return nil
	}
	var hold int64
	for _, r := range took {
		if slices.Contains(r.Targets(), pod) {
			hold = max(hold, r.PauseHoldID)
		}
	}
	if hold == 0 {
		return nil
	}
	var key string
	var at time.Time
	err := tx.QueryRow(ctx, `select project, greatest(clock_timestamp(), held_at) from project_pause_pod_holds
		where id = $1 and lower(project) = $2 and issue = $3 and ended_at is null`, hold, project, issue).Scan(&key, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read pause hold %d of %s's pod: %w", hold, issue, err)
	}
	if _, err := EndPausePodHoldTx(ctx, tx, key, issue, PausePodHoldDeleted, at); err != nil {
		return err
	}
	if wakeTask == nil {
		return nil
	}
	return retellStarts(ctx, tx, issue, wakeTask, `where outbox.issue = $1 and `+wakeStartRow+`
		and exists (select 1 from pod_resumes r where r.project = $2 and r.issue = $1
			and `+startNamesClaim("r.claim")+` and r.first_turn_at is null and r.closed_at is null)`, issue, project)
}
