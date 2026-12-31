package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Writer is a store connection or transaction that writes.
type Writer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// BarActor is the person as Dispatch records a write the command bar's run made for them.
func BarActor(person, run string) model.Actor {
	return model.Actor{Kind: "user", ID: person, Act: &model.ActorAct{Agent: model.ActAgentCommandBar, Run: run}}
}

// PlantMessage writes a message by author on issue to target, with the message.created event
// Dispatch logs for it, and no plan row. It returns the message's id.
func PlantMessage(ctx context.Context, q Writer, issue, target, body string, author model.Actor) (string, error) {
	by, err := json.Marshal(author)
	if err != nil {
		return "", err
	}
	message := model.Message{IssueKey: &issue, Author: author, Body: body, Target: &target}
	if err := q.QueryRow(ctx, `insert into messages (issue_key, author, body, target) values ($1, $2::jsonb, $3, $4)
		returning id::text, created_at`, issue, by, body, target).Scan(&message.ID, &message.CreatedAt); err != nil {
		return "", fmt.Errorf("eval: plant a message: %w", err)
	}
	return message.ID, LogEvent(ctx, q, issue, "message.created", author, model.MessageEventPayload{Message: message}, message.CreatedAt)
}

// LogEvent appends an event to the issue's log as Dispatch stores it.
func LogEvent(ctx context.Context, q Writer, issue, kind string, actor model.Actor, payload any, at time.Time) error {
	by, err := json.Marshal(actor)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, coalesce(max(seq), 0) + 1, $2, $3::jsonb, $4::jsonb, false, $5 from events where issue_key = $1`,
		issue, kind, by, body, at); err != nil {
		return fmt.Errorf("eval: log a %s event: %w", kind, err)
	}
	return nil
}
