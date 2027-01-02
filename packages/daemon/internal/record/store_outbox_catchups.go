package record

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func LockCatchUps(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := pg.TakeLock(ctx, tx, pg.KeyOutboxCatchUp, issue); err != nil {
		return fmt.Errorf("lock the claims of the catch-ups of %s: %w", issue, err)
	}
	return nil
}

func (s *Postgres) DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error) {
	if err := LockCatchUps(ctx, tx, issue); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `delete from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'catch-up'
		and not exists (select 1 from processed_events where source = $3
			and event_id = $4 || coalesce((outbox.payload->>'resend_of')::bigint, outbox.id))
		and not (payload->'catch_up'->'kept' is not null and exists (select 1 from outbox live
			where live.kind = outbox.kind and live.issue = outbox.issue
			and coalesce((live.payload->>'resend_of')::bigint, live.id) = coalesce((outbox.payload->>'resend_of')::bigint, outbox.id)
			and live.lease_token <> ''))
		returning id`, string(OutboxKindNotice), issue, KeptToldSource, outboxKeyPrefix)
	if err != nil {
		return nil, fmt.Errorf("drop the queued catch-ups of %s: %w", issue, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the dropped catch-ups of %s: %w", issue, err)
	}
	return ids, nil
}

// QueuedRelaunch reads why the architect of issue was relaunched, as a catch-up of this launch tells it that is
// still in the outbox. It answers "" where none does.
func QueuedRelaunch(ctx context.Context, tx pgx.Tx, issue string, launch uint64) (string, error) {
	var relaunch string
	if err := tx.QueryRow(ctx, `select coalesce(max(payload->'catch_up'->>'relaunch'), '') from outbox
		where kind = $1 and issue = $2 and payload->>'kind' = 'catch-up' and (payload->'catch_up'->>'launch')::bigint = $3`,
		string(OutboxKindNotice), issue, int64(launch)).Scan(&relaunch); err != nil {
		return "", fmt.Errorf("read the relaunch that the queued catch-up of %s tells: %w", issue, err)
	}
	return relaunch, nil
}

const publishedCatchUpSource = "catch-up-published:"

func catchUpContent(notice Notice) (string, error) {
	if notice.CatchUp == nil {
		return "", fmt.Errorf("a %s notice is no catch-up", notice.Kind)
	}
	catchUp, reason := *notice.CatchUp, notice.Reason
	if catchUp.Relaunch != "" {
		reason, catchUp.Relaunch = strings.TrimPrefix(reason, catchUp.Relaunch+"\n\n"), ""
	}
	told, err := json.Marshal(struct {
		Reason  string  `json:"reason"`
		CatchUp CatchUp `json:"catch_up"`
	}{reason, catchUp})
	if err != nil {
		return "", fmt.Errorf("read what a catch-up tells: %w", err)
	}
	sum := sha256.Sum256(told)
	return hex.EncodeToString(sum[:]), nil
}

// KeepPublishedCatchUp records notice, a catch-up published to the architect of issue, as the last
// catch-up that architect was told: its generation, its launch, its tree and its text. The sentence that says
// why the architect was relaunched is left out, since only the ready of the launch itself carries it.
func KeepPublishedCatchUp(ctx context.Context, tx pgx.Tx, issue string, notice Notice) error {
	content, err := catchUpContent(notice)
	if err != nil {
		return err
	}
	if err := LockCatchUps(ctx, tx, issue); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id <> $2`, publishedCatchUpSource+issue, content); err != nil {
		return fmt.Errorf("forget the earlier catch-up published for %s: %w", issue, err)
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at`, publishedCatchUpSource+issue, content); err != nil {
		return fmt.Errorf("keep the catch-up published for %s: %w", issue, err)
	}
	return nil
}

// ForgetPublishedCatchUp forgets the last catch-up published for issue, where what its architect read
// is not known: a publish that sent the text of an earlier attempt, or a catch-up Envoy reported unread.
func ForgetPublishedCatchUp(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := LockCatchUps(ctx, tx, issue); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1`, publishedCatchUpSource+issue); err != nil {
		return fmt.Errorf("forget the catch-up published for %s: %w", issue, err)
	}
	return nil
}

// CatchUpPublished answers whether the last catch-up published for issue told what notice tells, a relaunch
// sentence aside.
func CatchUpPublished(ctx context.Context, tx pgx.Tx, issue string, notice Notice) (bool, error) {
	content, err := catchUpContent(notice)
	if err != nil {
		return false, err
	}
	var told bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
		publishedCatchUpSource+issue, content).Scan(&told); err != nil {
		return false, fmt.Errorf("read whether the catch-up of %s was published: %w", issue, err)
	}
	return told, nil
}

type CatchUpLetOut struct {
	At                  time.Time
	Turns               int
	Due                 time.Time
	PassedBy, LeftAhead int
	Late                time.Duration
}

func ReleaseHeldCatchUp(ctx context.Context, tx pgx.Tx, id int64, out CatchUpLetOut) (bool, error) {
	var due any
	if !out.Due.IsZero() {
		due = out.Due.UTC()
	}
	tag, err := tx.Exec(ctx, `update outbox set next_at = $3,
		payload = payload || jsonb_build_object('paced_turns', $4::int, 'paced_at', to_jsonb($3::timestamptz))
			|| jsonb_strip_nulls(jsonb_build_object('paced_due', $5::timestamptz, 'paced_passed_by', nullif($6::int, 0),
				'paced_left_ahead', nullif($7::int, 0), 'paced_late', nullif($8::bigint, 0)))
		where id = $1 and next_at = $2 and kind = 'notice' and payload->>'kind' = 'catch-up'`,
		id, CatchUpHeldAt, out.At.UTC(), out.Turns, due, out.PassedBy, out.LeftAhead, int64(out.Late))
	if err != nil {
		return false, fmt.Errorf("release held catch-up row %d: %w", id, err)
	}
	return tag.RowsAffected() != 0, nil
}

func CatchUpHeld(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where id = $1 and next_at = $2
		and kind = 'notice' and payload->>'kind' = 'catch-up')`, id, CatchUpHeldAt).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether catch-up row %d is still held: %w", id, err)
	}
	return held, nil
}
