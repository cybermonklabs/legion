package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// podTroubleToldSource keeps, as ISSUE, the last notice to the project's controller that the architect of the
// issue cannot start.
const podTroubleToldSource = "pod-trouble-told"

// The sources below hold the failure counts of issue pods that an earlier daemon kept. No daemon writes them
// now; ForgetPodFailures drops an issue's rows.
const (
	podStartFailedSource  = "pod-start-failed"
	podFrozeSource        = "pod-froze"
	podFrozeLaterSource   = "pod-froze-later"
	podUpdateFailedSource = "pod-update-failed"
	podTriesStoppedSource = "pod-tries-stopped"
	podCountSinceSource   = "pod-count-since"
	podRoundSource        = "pod-round"
)

// PodTroubleTold keeps that the project's controller gets a notice that the issue's root architect cannot
// start. With since it answers false, and keeps nothing, when the controller got one after since already.
func PodTroubleTold(ctx context.Context, tx pgx.Tx, issue string, at time.Time, since *time.Time) (first bool, err error) {
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at
			where $4::timestamptz is null or processed_events.processed_at <= $4`, podTroubleToldSource, issue, at, since)
	if err != nil {
		return false, fmt.Errorf("record that the controller is told of %s: %w", issue, err)
	}
	return tag.RowsAffected() > 0, nil
}

// ForgetPodFailures drops the mark of the issue's last notice to the controller, so the next notice goes, and
// the failure counts that an earlier daemon kept of the issue's pod.
func ForgetPodFailures(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `delete from processed_events where source in ($2, $3, $4) and event_id = $1
		or source in ($5, $6, $7, $8, $9) and starts_with(event_id, $1 || '/')`, issue,
		podTroubleToldSource, podTriesStoppedSource, podCountSinceSource,
		podStartFailedSource, podFrozeSource, podFrozeLaterSource, podUpdateFailedSource, podRoundSource)
	if err != nil {
		return fmt.Errorf("forget the failures of the pod of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
