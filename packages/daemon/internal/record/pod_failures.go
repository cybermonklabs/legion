package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The sources under which processed_events keeps the failures of an issue's pod, and what the daemon did of
// them. The pod of an issue has one count, and no agent is charged for a failure of it.
const (
	// PodStartFailedSource keeps each failed start, as ISSUE/CLAIM/POD/TIME. POD is the pod that the start
	// waited in, and empty when the start got none.
	PodStartFailedSource = "pod-start-failed"
	// PodFrozeSource keeps, as ISSUE/POD, a pod that stopped answering before an agent finished a turn in it.
	PodFrozeSource = "pod-froze"
	// PodFrozeLaterSource keeps, as ISSUE/POD, a pod that stopped answering after an agent finished a turn in it.
	PodFrozeLaterSource = "pod-froze-later"
	// PodUpdateFailedSource keeps, as ISSUE/TIME, each try of an update whose old pod did not go.
	PodUpdateFailedSource = "pod-update-failed"
	// PodTriesStoppedSource keeps, as ISSUE, that the daemon starts nothing of the issue.
	PodTriesStoppedSource = "pod-tries-stopped"
	// PodTroubleToldSource keeps, as ISSUE, the last notice of the issue's pod to the project's controller.
	PodTroubleToldSource = "pod-trouble-told"
	// PodCountSinceSource keeps, as ISSUE, when the count of the issue's pod last started over. A failure from
	// before counts nowhere, however late its record comes. Who records a failure and who starts the count over
	// both write this row first, so the one waits until the other is over.
	PodCountSinceSource = "pod-count-since"
)

// stoppedPods selects the issues that the daemon starts nothing of. An agent that was ready after
// the stop ends it: it started in a way that the stop did not hold.
const stoppedPods = `select stop.event_id from processed_events stop where stop.source = '` + PodTriesStoppedSource + `' and not exists (
		select 1 from claims where claims.issue = stop.event_id and claims.last_ready > stop.processed_at)`

// PodTriesStopped says that the daemon starts nothing of issue, because its pod failed too often in a row.
func PodTriesStopped(ctx context.Context, tx pgx.Tx, issue string) (stopped bool, err error) {
	if err := tx.QueryRow(ctx, `select exists (`+stoppedPods+` and stop.event_id = $1)`, issue).Scan(&stopped); err != nil {
		return false, fmt.Errorf("read whether the daemon stopped the tries to start the pod of %s: %w", issue, err)
	}
	return stopped, nil
}

// StopPodTries makes the daemon start nothing of issue until ForgetPodFailures.
func StopPodTries(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	_, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at`, PodTriesStoppedSource, issue, at)
	if err != nil {
		return fmt.Errorf("record that the daemon stops the tries to start the pod of %s: %w", issue, err)
	}
	return nil
}

// PodTroubleTold keeps that the project's controller gets a notice of the issue's pod or of its root's
// architect. With since it answers false, and keeps nothing, when the controller got one after since already.
func PodTroubleTold(ctx context.Context, tx pgx.Tx, issue string, at time.Time, since *time.Time) (first bool, err error) {
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at
			where $4::timestamptz is null or processed_events.processed_at <= $4`, PodTroubleToldSource, issue, at, since)
	if err != nil {
		return false, fmt.Errorf("record that the controller is told of %s: %w", issue, err)
	}
	return tag.RowsAffected() > 0, nil
}

// LetPodTriesGoOn ends the stop of issue, or of each issue of the project when issue is empty, and answers the
// issues that had one.
func LetPodTriesGoOn(ctx context.Context, tx pgx.Tx, project, issue string) ([]string, error) {
	rows, err := tx.Query(ctx, stoppedPods+` and ($2 = '' or stop.event_id = $2)
		and exists (select 1 from issues where key = stop.event_id and project = $1) order by stop.event_id`, project, issue)
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s whose pods the daemon stopped starting: %w", project, err)
	}
	stopped, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s whose pods the daemon stopped starting: %w", project, err)
	}
	for _, key := range stopped {
		if err := ForgetPodFailures(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	return stopped, nil
}

// PodCountSince answers when the count of the issue's pod last started over, and lets nobody start it over or
// record another failure until tx ends.
func PodCountSince(ctx context.Context, tx pgx.Tx, issue string) (since time.Time, err error) {
	if err := tx.QueryRow(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, 'epoch')
		on conflict (source, event_id) do update set processed_at = processed_events.processed_at returning processed_at`,
		PodCountSinceSource, issue).Scan(&since); err != nil {
		return time.Time{}, fmt.Errorf("read when the count of the failures of the pod of %s started: %w", issue, err)
	}
	return since, nil
}

// ForgetPodFailures starts the count of the issue's pod over now, and ends its stop.
func ForgetPodFailures(ctx context.Context, tx pgx.Tx, issue string) error {
	return forgetPodFailures(ctx, tx, issue, nil)
}

// ForgetPodFailuresBefore starts the count of the issue's pod over at since, and ends its stop.
func ForgetPodFailuresBefore(ctx context.Context, tx pgx.Tx, issue string, since time.Time) error {
	return forgetPodFailures(ctx, tx, issue, &since)
}

func forgetPodFailures(ctx context.Context, tx pgx.Tx, issue string, since *time.Time) error {
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, coalesce($3::timestamptz, now()))
		on conflict (source, event_id) do update set processed_at = greatest(processed_events.processed_at, excluded.processed_at)`,
		PodCountSinceSource, issue, since); err != nil {
		return fmt.Errorf("start the count of the failures of the pod of %s over: %w", issue, err)
	}
	tag, err := tx.Exec(ctx, `delete from processed_events where source in ($2, $3) and event_id = $1
		or source in ($4, $5, $6, $7) and starts_with(event_id, $1 || '/')`, issue,
		PodTriesStoppedSource, PodTroubleToldSource,
		PodStartFailedSource, PodFrozeSource, PodFrozeLaterSource, PodUpdateFailedSource)
	if err != nil {
		return fmt.Errorf("forget the failures of the pod of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
