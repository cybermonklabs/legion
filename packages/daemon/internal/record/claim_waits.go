package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type ClaimWait struct {
	RunWait
	EndsOn   []string `json:"endsOn,omitempty"`
	RunEpoch int64    `json:"runEpoch"`
}

func (w ClaimWait) EndsOnEvent(eventType string) bool {
	return w.EndedAt == nil && slices.Contains(w.EndsOn, eventType)
}

func (w ClaimWait) Woke() bool {
	return w.EndedAt != nil && (w.EndCause == ClaimWaitTimeCame || strings.HasPrefix(w.EndCause, ClaimWaitNewsCause))
}

const (
	ClaimWaitTimeCame  = "its time came"
	ClaimWaitNewsCause = "news: "
)

type HeldWait struct {
	Claim     claim.Token
	Role      claim.Role
	Wait      ClaimWait
	TurnStart *time.Time
}

func (s *Postgres) PutClaimWait(ctx context.Context, tx pgx.Tx, token claim.Token, wait ClaimWait) error {
	if token == "" || wait.ID == "" || wait.Session == "" {
		return errors.New("a claim's wait needs its claim, id and session")
	}
	body, err := json.Marshal(wait)
	if err != nil {
		return fmt.Errorf("encode the wait of %s: %w", token, err)
	}
	written, err := tx.Exec(ctx, `update claims set declared_wait = $2 where token = $1 and session = $3`, string(token), body, wait.Session)
	if err != nil {
		return fmt.Errorf("declare the wait of %s: %w", token, err)
	}
	if written.RowsAffected() != 1 {
		return fmt.Errorf("declare the wait of %s: the claim no longer runs session %s", token, wait.Session)
	}
	noteRowsWritten(ctx, written)
	return nil
}

func (s *Postgres) EndClaimWait(ctx context.Context, tx pgx.Tx, token claim.Token, id, cause, by string, at time.Time) (bool, error) {
	if token == "" || id == "" || cause == "" || by == "" {
		return false, errors.New("a claim's wait end needs its claim, id, cause and source")
	}
	written, err := tx.Exec(ctx, `update claims set declared_wait = declared_wait ||
		jsonb_build_object('endedAt', $3::timestamptz, 'endCause', $4::text, 'endedBy', $5::text)
		where token = $1 and declared_wait->>'id' = $2 and not (declared_wait ? 'endedAt')`,
		string(token), id, at.UTC(), cause, by)
	if err != nil {
		return false, fmt.Errorf("end the wait of %s: %w", token, err)
	}
	noteRowsWritten(ctx, written)
	return written.RowsAffected() == 1, nil
}

func (s *Postgres) ClaimWaitOf(ctx context.Context, tx pgx.Tx, token claim.Token) (HeldWait, bool, error) {
	waits, err := heldWaits(ctx, tx, `select token, role, declared_wait, last_turn_start from claims
		where token = $1 and declared_wait is not null`, string(token))
	if err != nil || len(waits) == 0 {
		return HeldWait{}, false, err
	}
	return waits[0], true, nil
}

func (s *Postgres) OpenClaimWaits(ctx context.Context, tx pgx.Tx, issue string) ([]HeldWait, error) {
	return heldWaits(ctx, tx, `select token, role, declared_wait, last_turn_start from claims
		where issue = $1 and declared_wait is not null and not (declared_wait ? 'endedAt') order by token`, issue)
}

func heldWaits(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]HeldWait, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the waits of claims: %w", err)
	}
	waits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (HeldWait, error) {
		var held HeldWait
		var body []byte
		if err := row.Scan(&held.Claim, &held.Role, &body, &held.TurnStart); err != nil {
			return HeldWait{}, err
		}
		if err := json.Unmarshal(body, &held.Wait); err != nil {
			return HeldWait{}, fmt.Errorf("decode the wait of %s: %w", held.Claim, err)
		}
		return held, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the waits of claims: %w", err)
	}
	return waits, nil
}

type EngineNewsMark struct {
	Seq       int64     `json:"seq"`
	ID        string    `json:"id"`
	RunEpoch  int64     `json:"runEpoch"`
	AppliedAt time.Time `json:"appliedAt"`
}

func (s *Postgres) PutEngineNews(ctx context.Context, tx pgx.Tx, issue, eventType string, mark EngineNewsMark) error {
	body, err := json.Marshal(mark)
	if err != nil {
		return fmt.Errorf("encode the %s news of %s: %w", eventType, issue, err)
	}
	written, err := tx.Exec(ctx, `update issues set engine_news = jsonb_set(engine_news, array[$2::text], $3::jsonb)
		where key = $1 and coalesce((engine_news->$2->>'seq')::bigint, 0) < $4`, issue, eventType, body, mark.Seq)
	if err != nil {
		return fmt.Errorf("record the %s news of %s: %w", eventType, issue, err)
	}
	noteRowsWritten(ctx, written)
	return nil
}

func (s *Postgres) EngineNewsOf(ctx context.Context, tx pgx.Tx, issue string) (map[string]EngineNewsMark, error) {
	var body []byte
	if err := tx.QueryRow(ctx, `select engine_news from issues where key = $1`, issue).Scan(&body); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the engine news of %s: %w", issue, err)
	}
	news := map[string]EngineNewsMark{}
	if err := json.Unmarshal(body, &news); err != nil {
		return nil, fmt.Errorf("decode the engine news of %s: %w", issue, err)
	}
	return news, nil
}
