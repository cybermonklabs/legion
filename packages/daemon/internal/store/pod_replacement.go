package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type PodReplacement struct {
	Operation string
	Issue     string
	PodUID    string
	Act       runtime.RecordedAct
	WithPod   bool
	Record    []byte
}

func (r PodReplacement) Targets() []runtime.RecordedAct {
	if r.WithPod && r.PodUID != "" {
		return []runtime.RecordedAct{r.Act, runtime.PodAct(r.PodUID)}
	}
	return []runtime.RecordedAct{r.Act}
}

func (s *Store) RecordPodReplacement(ctx context.Context, project string, r PodReplacement) error {
	if project == "" || r.Operation == "" || r.Issue == "" || r.Act.Takes == "" || r.Act.Target == "" || len(r.Record) == 0 {
		return errors.New("the record of a pod's replacement needs its project, its operation, its issue, what it takes, its target and the record")
	}
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, with_pod, record, written_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, now())
			on conflict (project, operation) do nothing`,
			project, r.Operation, r.Issue, r.PodUID, string(r.Act.Takes), r.Act.Target, r.WithPod, string(r.Record))
		return err
	}); err != nil {
		return fmt.Errorf("record the replacement %s of %s's pod %s: %w", r.Operation, r.Issue, r.PodUID, err)
	}
	return nil
}

const replacementColumns = `operation, issue, pod_uid, takes, target_uid, with_pod, record::text`

func scanReplacements(rows pgx.Rows) ([]PodReplacement, error) {
	defer rows.Close()
	var standing []PodReplacement
	for rows.Next() {
		var (
			r             PodReplacement
			takes, record string
		)
		if err := rows.Scan(&r.Operation, &r.Issue, &r.PodUID, &takes, &r.Act.Target, &r.WithPod, &record); err != nil {
			return nil, err
		}
		r.Act.Takes, r.Record = runtime.Takes(takes), []byte(record)
		standing = append(standing, r)
	}
	return standing, rows.Err()
}

func (s *Store) PodReplacements(ctx context.Context, project string) ([]PodReplacement, error) {
	standing, err := s.podReplacements(ctx, project, false)
	if err != nil {
		return nil, fmt.Errorf("read the records of %s's pod replacements: %w", project, err)
	}
	return standing, nil
}

func (s *Store) FinishedPodReplacements(ctx context.Context, project string) ([]PodReplacement, error) {
	finished, err := s.podReplacements(ctx, project, true)
	if err != nil {
		return nil, fmt.Errorf("read the finished records of %s's pod replacements: %w", project, err)
	}
	return finished, nil
}

func (s *Store) podReplacements(ctx context.Context, project string, finished bool) ([]PodReplacement, error) {
	var read []PodReplacement
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select `+replacementColumns+`
			from pod_replacements where project = $1 and (record->'finished' is not null) = $2 order by written_at, operation`, project, finished)
		if err != nil {
			return err
		}
		read, err = scanReplacements(rows)
		return err
	})
	return read, err
}

func (s *Store) PodReplacementStands(ctx context.Context, project, issue string) (bool, error) {
	var stands bool
	if err := s.pool.QueryRow(ctx, `select exists (select 1 from pod_replacements where project = $1 and issue = $2 and record->'finished' is null)`,
		project, issue).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether a record of %s's pod replacement stands: %w", issue, err)
	}
	return stands, nil
}

type PodReplacementFinish struct {
	Found   bool
	Yielded bool
	Took    []PodReplacement
}

// Lock all rows for the issue in one order so concurrent finishes cannot
// deadlock while deciding which records share a target.
// A call that did not reach the final fence yields to a recorded Sandbox
// deletion that owns its pod, leaving that deletion for its own confirmation.
func (s *Store) FinishPodReplacement(ctx context.Context, project, issue, operation string, yield bool, keep func(PodReplacement) bool) (PodReplacementFinish, error) {
	var finish PodReplacementFinish
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		finish = PodReplacementFinish{}
		if err := LockIssueForPause(ctx, tx, issue); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select `+replacementColumns+`
			from pod_replacements where project = $1 and issue = $2 and record->'finished' is null
			order by written_at, operation for update`, project, issue)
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
		if yield && coveredByAnotherAct(finished, standing) {
			if err := retireReplacements(ctx, tx, project, issue, []PodReplacement{finished}, keep); err != nil {
				return err
			}
			finish.Yielded = true
			return nil
		}
		took := takenWith(finished, standing)
		if err := retireReplacements(ctx, tx, project, issue, took, keep); err != nil {
			return err
		}
		finish.Took = took
		return nil
	})
	if err != nil {
		return PodReplacementFinish{}, fmt.Errorf("finish the replacement %s of %s's pod: %w", operation, issue, err)
	}
	return finish, nil
}

func retireReplacements(ctx context.Context, tx pgx.Tx, project, issue string, records []PodReplacement, keep func(PodReplacement) bool) error {
	var kept, gone []string
	for _, r := range records {
		if keep != nil && keep(r) {
			kept = append(kept, r.Operation)
		} else {
			gone = append(gone, r.Operation)
		}
	}
	if len(kept) > 0 {
		if _, err := tx.Exec(ctx, `update pod_replacements set record = record || jsonb_build_object('finished', now())
			where project = $1 and issue = $2 and operation = any($3)`, project, issue, kept); err != nil {
			return err
		}
	}
	if len(gone) > 0 {
		if _, err := tx.Exec(ctx, `delete from pod_replacements where project = $1 and issue = $2 and operation = any($3)`,
			project, issue, gone); err != nil {
			return err
		}
	}
	return nil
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

func coveredByAnotherAct(finished PodReplacement, standing []PodReplacement) bool {
	return slices.ContainsFunc(standing, func(r PodReplacement) bool {
		return r.Act != finished.Act && slices.Contains(r.Targets(), finished.Act)
	})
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

func (s *Store) ForgetFinishedPodReplacement(ctx context.Context, project, issue, operation string) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from pod_replacements where project = $1 and issue = $2 and operation = $3 and record->'finished' is not null`,
			project, issue, operation)
		return err
	}); err != nil {
		return fmt.Errorf("forget the finished replacement %s of %s's pod: %w", operation, issue, err)
	}
	return nil
}
