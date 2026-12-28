package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type VolumeNoticeCounts struct {
	Notices int
	LastAt  time.Time
}

func (p *PodRecords) VolumeNoticeCounts(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int) (VolumeNoticeCounts, error) {
	if issue == "" || podUID == "" {
		return VolumeNoticeCounts{}, errors.New("the bounds of a volume notice need its issue and pod")
	}
	var counts VolumeNoticeCounts
	var notices *int64
	var last *time.Time
	err := tx.QueryRow(ctx, `select
		(select notices from pod_volume_notices
			where project = $1 and issue = $2 and pod_uid = $3 and trimmer = $4 and episode = $5),
		(select max(at) from pod_volume_notices
			where project = $1 and issue = $2 and pod_uid = $3)`,
		p.project, issue, podUID, trimmer, int64(episode)).Scan(&notices, &last)
	if err != nil {
		return VolumeNoticeCounts{}, fmt.Errorf("read the volume notice bounds of %s: %w", issue, err)
	}
	if notices != nil {
		counts.Notices = int(*notices)
	}
	if last != nil {
		counts.LastAt = last.UTC()
	}
	return counts, nil
}

func (p *PodRecords) RecordVolumeNotice(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int, at time.Time) (int, error) {
	if issue == "" || podUID == "" {
		return 0, errors.New("a volume notice record needs its issue and pod")
	}
	var notices int64
	err := tx.QueryRow(ctx, `insert into pod_volume_notices (project, issue, pod_uid, trimmer, episode, notices, at)
		values ($1, $2, $3, $4, $5, 1, $6)
		on conflict (project, issue, pod_uid, trimmer, episode) do update
		set notices = pod_volume_notices.notices + 1, at = greatest(pod_volume_notices.at, excluded.at)
		returning notices`,
		p.project, issue, podUID, trimmer, int64(episode), at).Scan(&notices)
	if err != nil {
		return 0, fmt.Errorf("record the volume notice of %s: %w", issue, err)
	}
	return int(notices), nil
}
