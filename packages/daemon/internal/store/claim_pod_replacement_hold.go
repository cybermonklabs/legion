package store

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *Store) HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	if hold.Operation == "" || hold.Incarnation == "" || hold.PodUID == "" || supervise.PodRound(hold.PodUID) != round {
		return false, supervise.ErrPodReplacementStale
	}
	tag, err := s.pool.Exec(ctx, `update claims set pod_replacement_operation=$2,
		pod_replacement_incarnation=$3, pod_replacement_pod_uid=$4
		where token=$1 and locator->>'incarnation'=$3 and locator#>>'{sandbox,podUid}'=$4
		and ($6::timestamptz is null or (update_round=$5 and update_opened_at=$6))
		and (pod_replacement_operation='' or (pod_replacement_operation=$2
			and pod_replacement_incarnation=$3 and pod_replacement_pod_uid=$4))`,
		string(token), hold.Operation, hold.Incarnation, hold.PodUID, round, instant(opened))
	if err != nil {
		return false, fmt.Errorf("prepare pod replacement %s for %s: %w", hold.Operation, token, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) ReleasePodReplacement(ctx context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	_, err := s.pool.Exec(ctx, `update claims set pod_replacement_operation='',
		pod_replacement_incarnation='', pod_replacement_pod_uid=''
		where token=$1 and pod_replacement_operation=$2 and pod_replacement_incarnation=$3
		and pod_replacement_pod_uid=$4 and locator->>'incarnation'=$3
		and locator#>>'{sandbox,podUid}'=$4`, string(token), hold.Operation, hold.Incarnation, hold.PodUID)
	if err != nil {
		return fmt.Errorf("release pod replacement %s for %s: %w", hold.Operation, token, err)
	}
	return nil
}
