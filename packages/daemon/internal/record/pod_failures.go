package record

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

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
	// PodTroubleToldSource keeps, as the key of TellController, the last notice of the key to the project's controller.
	PodTroubleToldSource = "pod-trouble-told"
	// PodCountSinceSource keeps, as ISSUE, the time of the last ready agent that ended a stop. A failure from
	// before then counts nowhere. Who records a failure and who starts the count over both write this row
	// first, so the one waits until the other is over.
	PodCountSinceSource = "pod-count-since"
	// PodRoundSource keeps, as ISSUE/ROUND, the round of the issue's tries. The first round is 1 and has no row,
	// and each new start of the count raises it by one. A start keeps the round in which it began, and its
	// failure counts in no other, so no clock decides which failures are from before.
	PodRoundSource = "pod-round"
)

const stoppedPods = `select stop.event_id from processed_events stop where stop.source = '` + PodTriesStoppedSource + `' and not exists (
		select 1 from claims where claims.issue = stop.event_id and claims.last_ready > stop.processed_at)`

// PodTriesStopped says that the daemon starts nothing of issue, because its pod failed too often in a row.
func PodTriesStopped(ctx context.Context, tx pgx.Tx, issue string) (stopped bool, err error) {
	if err := tx.QueryRow(ctx, `select exists (`+stoppedPods+` and stop.event_id = $1)`, issue).Scan(&stopped); err != nil {
		return false, fmt.Errorf("read whether the daemon stopped the tries to start the pod of %s: %w", issue, err)
	}
	return stopped, nil
}

// PodRound answers the round of the issue's tries.
func PodRound(ctx context.Context, tx pgx.Tx, issue string) (round int64, err error) {
	if err := tx.QueryRow(ctx, `select coalesce(max(split_part(event_id, '/', 2)::bigint), 1) from processed_events
		where source = $2 and starts_with(event_id, $1 || '/')`, issue, PodRoundSource).Scan(&round); err != nil {
		return 0, fmt.Errorf("read the round of the tries to start the pod of %s: %w", issue, err)
	}
	return round, nil
}

// StopPodTries makes the daemon start nothing of issue until ForgetPodFailures.
func StopPodTries(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	return markPod(ctx, tx, PodTriesStoppedSource, issue, at)
}

func markPod(ctx context.Context, tx pgx.Tx, source, issue string, at time.Time) error {
	_, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at`, source, issue, at)
	if err != nil {
		return fmt.Errorf("record %s of %s: %w", source, issue, err)
	}
	return nil
}

// ControllerWord is a worker-died notice of an issue to the project's controller, of something that happened At.
// Key makes it once: TellController queues none when the controller was told of something with the same key that
// happened after Since. So a zero Since makes it the only one of its key, and with no Since each one goes out.
// The notices that an issue's pod or its root's architect cannot go on have the issue as their key, so the
// controller hears one of them and not each.
type ControllerWord struct {
	Issue string
	Key   string
	At    time.Time
	Since *time.Time
	Role  claim.Role
	Text  string
}

// TellController queues word, unless its key says that the controller knows it.
func TellController(ctx context.Context, tx pgx.Tx, records Store, word ControllerWord, now time.Time) error {
	first, err := podTroubleTold(ctx, tx, word.Key, word.At, word.Since)
	if err != nil || !first {
		return err
	}
	row, err := NewOutboxRow(word.Issue, ControllerNotice{Kind: "worker-died", Role: word.Role, Reason: word.Text}, now)
	if err != nil {
		return err
	}
	return records.Enqueue(ctx, tx, row)
}

// ControllerOrder is the command that the project's controller gives the agent an order with, as a notice shows it.
func ControllerOrder(order string, agent claim.Token) string {
	return fmt.Sprintf("`legion controller %s --claim %s`", order, agent)
}

func podTroubleTold(ctx context.Context, tx pgx.Tx, key string, at time.Time, since *time.Time) (first bool, err error) {
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at
			where $4::timestamptz is null or processed_events.processed_at <= $4`, PodTroubleToldSource, key, at, since)
	if err != nil {
		return false, fmt.Errorf("record that the controller is told of %s: %w", key, err)
	}
	return tag.RowsAffected() > 0, nil
}

// StoppedPods answers the issues of the project of which the daemon starts nothing, in the order of their keys.
func StoppedPods(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	rows, err := tx.Query(ctx, stoppedPods+` and exists (select 1 from issues where key = stop.event_id and project = $1) order by stop.event_id`, project)
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s whose pods the daemon stopped starting: %w", project, err)
	}
	stopped, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s whose pods the daemon stopped starting: %w", project, err)
	}
	return stopped, nil
}

// LetPodTriesGoOn ends the stop of issue, and says whether the project has a stop of it. For more than one issue,
// use a transaction for each: only a transaction that holds the lock of admission may start more than one count over.
func LetPodTriesGoOn(ctx context.Context, tx pgx.Tx, project, issue string) (bool, error) {
	stopped, err := StoppedPods(ctx, tx, project)
	if err != nil || !slices.Contains(stopped, issue) {
		return false, err
	}
	return true, ForgetPodFailures(ctx, tx, issue)
}

// PodCount answers the round of the issue's tries and from when on its failures count, and lets nobody start the
// count over or record another failure until tx ends.
func PodCount(ctx context.Context, tx pgx.Tx, issue string) (round int64, since time.Time, err error) {
	if err := tx.QueryRow(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, 'epoch')
		on conflict (source, event_id) do update set processed_at = processed_events.processed_at returning processed_at`,
		PodCountSinceSource, issue).Scan(&since); err != nil {
		return 0, time.Time{}, fmt.Errorf("read since when the failures of the pod of %s count: %w", issue, err)
	}
	round, err = PodRound(ctx, tx, issue)
	return round, since, err
}

// ForgetPodFailures starts the count of the issue's pod over and ends its stop. No failure of a start from before
// then counts, whatever its time and however late its record.
func ForgetPodFailures(ctx context.Context, tx pgx.Tx, issue string) error {
	round, _, err := PodCount(ctx, tx, issue)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with last as (delete from processed_events where source = $1 and starts_with(event_id, $2 || '/'))
		insert into processed_events (source, event_id) values ($1, $3)`, PodRoundSource, issue, fmt.Sprintf("%s/%d", issue, round+1)); err != nil {
		return fmt.Errorf("start the count of the failures of the pod of %s over: %w", issue, err)
	}
	return dropPodFailures(ctx, tx, issue, nil)
}

// ForgetPodFailuresBefore ends the stop of the issue's pod because an agent was ready then. The round goes on,
// because a start from after then can be in it, and a notice that the controller got after then stays told.
func ForgetPodFailuresBefore(ctx context.Context, tx pgx.Tx, issue string, ready time.Time) error {
	if err := markPod(ctx, tx, PodCountSinceSource, issue, ready); err != nil {
		return err
	}
	return dropPodFailures(ctx, tx, issue, &ready)
}

func dropPodFailures(ctx context.Context, tx pgx.Tx, issue string, toldUntil *time.Time) error {
	tag, err := tx.Exec(ctx, `delete from processed_events where source = $2 and event_id = $1
		or source = $3 and event_id = $1 and ($8::timestamptz is null or processed_at <= $8)
		or source in ($4, $5, $6, $7) and starts_with(event_id, $1 || '/')`, issue,
		PodTriesStoppedSource, PodTroubleToldSource,
		PodStartFailedSource, PodFrozeSource, PodFrozeLaterSource, PodUpdateFailedSource, toldUntil)
	if err != nil {
		return fmt.Errorf("forget the failures of the pod of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
