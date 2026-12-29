package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *Store) HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold, activity ...supervise.PodReplacementActivity) (bool, error) {
	if hold.Operation == "" || hold.Incarnation == "" || hold.PodUID == "" || supervise.PodRound(hold.PodUID) != round {
		return false, supervise.ErrPodReplacementStale
	}
	var generation *uint64
	var turn *time.Time
	var exited, noProcess bool
	if len(activity) != 0 {
		basis := activity[0]
		generation, turn = &basis.Generation, instant(basis.LastTurnStart)
		exited, noProcess = basis.ConfirmedExit, basis.NoProcess
	}
	var held bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update claims set pod_replacement_operation=$2,
			pod_replacement_incarnation=$3, pod_replacement_pod_uid=$4
			where token=$1 and locator->>'incarnation'=$3 and locator#>>'{sandbox,podUid}'=$4
			and ($6::timestamptz is null or (update_round=$5 and update_opened_at=$6))
			and ($7::bigint is null or (generation=$7
				and (last_turn_start is null or last_turn_start <= $8::timestamptz)
				and ($10 or case
					when activity_at is null or activity_at < $8::timestamptz then $9
					else not activity_background end)))
			and (pod_replacement_operation='' or (pod_replacement_operation=$2
				and pod_replacement_incarnation=$3 and pod_replacement_pod_uid=$4))`,
			string(token), hold.Operation, hold.Incarnation, hold.PodUID, round, instant(opened),
			generation, turn, exited, noProcess)
		held = tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return false, fmt.Errorf("prepare pod replacement %s for %s: %w", hold.Operation, token, err)
	}
	return held, nil
}

func (s *Store) ReleasePodReplacement(ctx context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update claims set pod_replacement_operation='',
			pod_replacement_incarnation='', pod_replacement_pod_uid=''
			where token=$1 and pod_replacement_operation=$2 and pod_replacement_incarnation=$3
			and pod_replacement_pod_uid=$4 and locator->>'incarnation'=$3
			and locator#>>'{sandbox,podUid}'=$4`, string(token), hold.Operation, hold.Incarnation, hold.PodUID)
		return err
	})
	if err != nil {
		return fmt.Errorf("release pod replacement %s for %s: %w", hold.Operation, token, err)
	}
	return nil
}
