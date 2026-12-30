package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func AskRewriteBound() time.Duration {
	return 2*reviewer.DefaultTimeout + time.Minute
}

const askRewriteStopped = "the rewrite did not finish"

const (
	RunHeartbeat      = 5 * time.Second
	RunHeartbeatLapse = inboxsql.RewriteHeartbeatLapse
)

func StoppedRun(alias string, bound time.Duration) string {
	return inboxsql.StoppedRewrite(alias, "interval '"+IntervalOf(bound)+"'")
}

func stoppedAt(startedAt time.Time, heartbeatAt *time.Time, bound time.Duration) time.Time {
	if heartbeatAt != nil && !heartbeatAt.Before(startedAt) {
		return heartbeatAt.Add(RunHeartbeatLapse)
	}
	return startedAt.Add(bound)
}

func QueueAskRewrites(b *pgx.Batch, askIDs []string, into map[string]model.TextRewrite) {
	if len(askIDs) == 0 {
		return
	}
	bound := AskRewriteBound()
	b.Queue(inboxsql.AskRewrites, askIDs, IntervalOf(bound)).Query(func(rows pgx.Rows) error {
		return ScanAskRewrites(rows, bound, into)
	})
}

func ApplyAskRewrites(asks []*model.Ask, rewrites map[string]model.TextRewrite) {
	for _, ask := range asks {
		if rewrite, held := rewrites[ask.ID]; held {
			ask.Rewrite = &rewrite
		}
	}
}

func ScanAskRewrites(rows pgx.Rows, bound time.Duration, into map[string]model.TextRewrite) error {
	defer rows.Close()
	for rows.Next() {
		if err := ScanAskRewrite(rows, bound, into); err != nil {
			return err
		}
	}
	return rows.Err()
}

func ScanAskRewrite(source pgx.Row, bound time.Duration, into map[string]model.TextRewrite) error {
	var row AskRewriteRow
	if err := source.Scan(&row.Id, &row.EditedAt, &row.Previous, &row.Rewrite, &row.State, &row.StartedAt,
		&row.FinishedAt, &row.HeartbeatAt, &row.RunOriginal, &row.Reason, &row.Instructions, &row.Running); err != nil {
		return err
	}
	rewrite, err := row.TextRewrite(bound)
	if err != nil {
		return err
	}
	if rewrite != nil {
		into[row.Id] = *rewrite
	}
	return nil
}

type AskRewriteRow struct {
	Id                                 string     `json:"-" dispatch:"private"`
	EditedAt                           *time.Time `json:"-" dispatch:"private"`
	Previous, Rewrite                  []byte     `json:"-" dispatch:"private"`
	State                              *string    `json:"-" dispatch:"private"`
	StartedAt, FinishedAt, HeartbeatAt *time.Time `json:"-" dispatch:"private"`
	RunOriginal                        []byte     `json:"-" dispatch:"private"`
	Reason, Instructions               string     `json:"-" dispatch:"private"`
	Running                            bool       `json:"-" dispatch:"private"`
}

func (row AskRewriteRow) TextRewrite(bound time.Duration) (*model.TextRewrite, error) {
	var (
		rewritten *model.TextRewrite
		wordingAt time.Time
	)
	if row.EditedAt != nil {
		wordingAt = *row.EditedAt
		if len(row.Rewrite) > 0 && string(row.Rewrite) != "null" {
			var (
				record   model.AskRewriteEdit
				previous model.AskEditPrevious
			)
			if err := json.Unmarshal(row.Rewrite, &record); err != nil {
				return nil, fmt.Errorf("read the rewrite of ask %s: %w", row.Id, err)
			}
			if err := json.Unmarshal(row.Previous, &previous); err != nil {
				return nil, fmt.Errorf("read the original of ask %s: %w", row.Id, err)
			}
			rewritten = &model.TextRewrite{
				State: model.RewriteRewritten, By: record.By, At: row.EditedAt.UTC(), Instructions: record.Reason,
				Reason:   keptSentences(record.Kept),
				Original: model.TextWording{Body: previous.Question, Options: previous.Options, Multiple: previous.Multiple},
			}
			if record.Original != nil {
				rewritten.Original = *record.Original
			}
		}
	}
	if row.State == nil || row.StartedAt == nil {
		return rewritten, nil
	}
	run := model.TextRewrite{By: model.RewriteByPerson, Instructions: row.Instructions}
	if err := json.Unmarshal(row.RunOriginal, &run.Original); err != nil {
		return nil, fmt.Errorf("read the original of ask %s's rewrite: %w", row.Id, err)
	}
	switch {
	case *row.State == model.RewriteRewriting && row.Running:
		run.State, run.At = model.RewriteRewriting, row.StartedAt.UTC()
		return &run, nil
	case *row.State == model.RewriteRewriting && row.StartedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, stoppedAt(*row.StartedAt, row.HeartbeatAt, bound).UTC(), askRewriteStopped
		return &run, nil
	case *row.State == model.RewriteFailed && row.FinishedAt != nil && row.FinishedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, row.FinishedAt.UTC(), row.Reason
		return &run, nil
	}
	return rewritten, nil
}

func keptSentences(kept []string) string {
	sentences := make([]string, 0, len(kept))
	for _, name := range kept {
		if sentence := reviewer.Keep(name).Sentence(); sentence != "" {
			sentences = append(sentences, sentence)
		}
	}
	return strings.Join(sentences, " ")
}
