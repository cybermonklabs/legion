package api

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func validAdmissionExperiment(experiment *engineevent.EngineAdmissionExperiment) bool {
	return experiment == nil || experiment.ExperimentID != "" && experiment.Group >= 1 && experiment.Group <= 3
}

func saveAdmissionExperiment(ctx context.Context, tx pgx.Tx, key string, experiment *engineevent.EngineAdmissionExperiment) error {
	if experiment == nil {
		return nil
	}
	return saveIssueExperiment(ctx, tx, key, experiment.ExperimentID, strconv.FormatInt(experiment.Group, 10))
}

func saveIssueExperiment(ctx context.Context, tx pgx.Tx, key, experiment, arm string) error {
	_, err := tx.Exec(ctx, `insert into issue_experiment_assignments(issue_key, experiment_id, arm)
		values($1,$2,$3) on conflict(issue_key, experiment_id) do nothing`, key, experiment, arm)
	return err
}

func readIssueAdmissionExperiment(ctx context.Context, tx queryer, key string) (*engineevent.EngineAdmissionExperiment, error) {
	var assignment engineevent.EngineAdmissionExperiment
	err := tx.QueryRow(ctx, `select experiment_id, case arm when 'a' then 1 when 'b' then 2 when 'c' then 3 else arm::int end
		from issue_experiment_assignments where issue_key=$1
		and (arm in ('1','2','3') or experiment_id='planning' and arm in ('a','b','c'))
		order by assigned_at desc, experiment_id limit 1`, key).Scan(&assignment.ExperimentID, &assignment.Group)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &assignment, err
}
