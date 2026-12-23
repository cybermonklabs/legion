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

type PodReplacement struct {
	Operation   string
	Issue       string
	PodUID      string
	Act         runtime.RecordedAct
	WithPod     bool
	PauseHoldID int64
	Record      []byte
}

// (internal/daemon's finishStanding; the Legion reviewer's Important on #5285 at 69e00593).
func (r PodReplacement) Targets() []runtime.RecordedAct {
	if r.WithPod && r.PodUID != "" {
		return []runtime.RecordedAct{r.Act, runtime.PodAct(r.PodUID)}
	}
	return []runtime.RecordedAct{r.Act}
}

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

const replacementColumns = `operation, issue, pod_uid, takes, target_uid, with_pod, coalesce(pause_hold_id, 0), record::text`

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

func (s *Store) PodReplacements(ctx context.Context, project string) ([]PodReplacement, error) {
	var standing []PodReplacement
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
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

type PodReplacementFinish struct {
	Found   bool
	Yielded bool
	Took    []PodReplacement
	Told    bool
}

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

func yieldTarget(finished PodReplacement, standing []PodReplacement) (to int, ok bool) {
	for i, r := range slices.Backward(standing) {
		if r.Act != finished.Act && slices.Contains(r.Targets(), finished.Act) {
			return i, true
		}
	}
	return -1, false
}

func (s *Store) ForgetPodReplacement(ctx context.Context, project, issue, operation string) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from pod_replacements where project = $1 and issue = $2 and operation = $3`, project, issue, operation)
		return err
	}); err != nil {
		return fmt.Errorf("forget the replacement %s of %s's pod: %w", operation, issue, err)
	}
	return nil
}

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
