package searchkit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/asks"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func NullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

type RelatedCheckRecord struct {
	Source      SuggestionSource          `json:"-" dispatch:"private"`
	Suggestions *displaymodel.Suggestions `json:"-" dispatch:"private"`
	Record      RelatedRecord             `json:"-" dispatch:"private"`
}

// Queue adds the record to a batch of the transaction that makes the write it belongs to.
func (row RelatedCheckRecord) Queue(batch *pgx.Batch) { asks.QueueRelatedCheck(batch, row.stored()) }

func (row RelatedCheckRecord) stored() asks.RelatedCheck {
	source, record, suggestions := row.Source, row.Record, row.Suggestions
	if source.IssueKey != "" {
		source.ArtifactID = ""
	}
	return asks.RelatedCheck{
		ID: uuid.New(), Project: record.Project, Source: storedSource(source),
		Outcome: suggestions.Outcome, Search: suggestions.Search, Reason: record.Reason, Terms: record.Terms,
		KeywordMS: record.keywordMS, MeaningMS: record.meaningMS, TotalMS: record.totalMS, Related: len(suggestions.Related),
		CrossProject: record.crossProject,
	}
}

func (s *Server) RecordRelatedChecks(ctx context.Context, rows ...RelatedCheckRecord) {
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(ctx), relatedRecordTimeout)
	defer cancel()
	var checks []asks.RelatedCheck
	for _, row := range rows {
		source, record, suggestions := row.Source, row.Record, row.Suggestions
		if source.Kind == "issue" || source.Kind == "ask" {
			s.persistSuggestions(ctx, source, suggestions)
		}
		if record.Project == "" || (source.IssueKey == "" && source.ArtifactID == "") {
			continue
		}
		checks = append(checks, row.stored())
	}
	if len(checks) == 0 {
		return
	}
	err := s.insertRelatedChecks(ctx, checks)
	if err == nil {
		return
	}
	s.RetryRecord(ctx, err, func(ctx context.Context) error { return s.insertRelatedChecks(ctx, checks) },
		"dispatch: related-item check not recorded", "rows", len(checks))
}

func (s *Server) RetryRecord(request context.Context, err error, write func(context.Context) error, message string, attrs ...any) {
	logged := func(err error) []any { return append(slices.Clip(attrs), "error", err) }
	if !relatedRecordRetryable(err) {
		s.Log().Warn(message, logged(err)...)
		return
	}
	if s.RelatedRecordRetrying.Add(1) > relatedRecordRetryLimit {
		s.RelatedRecordRetrying.Add(-1)
		s.Log().Warn(message+": too many records are already being retried", logged(err)...)
		return
	}
	if !s.GoDetached(request, func() {
		defer s.RelatedRecordRetrying.Add(-1)
		ctx, cancel := s.Clock().WithTimeout(store.WithFenceStep(s.Lifetime, store.FenceStepOf(request)), RelatedRecordRetryTimeout)
		defer cancel()
		if err := write(ctx); err != nil {
			s.Log().Warn(message, logged(err)...)
		}
	}) {
		s.RelatedRecordRetrying.Add(-1)
		s.Log().Warn(message, logged(err)...)
	}
}

// ExecRecord runs one statement that records what a request did, in a transaction of its own
// aside from the request (store.AsideFromRequest). The fence's step of a daemon's write still runs.
func (s *Server) ExecRecord(ctx context.Context, statement string, args ...any) error {
	tx, err := s.Deps.Store.Pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) insertRelatedChecks(ctx context.Context, checks []asks.RelatedCheck) error {
	tx, err := s.Deps.Store.Pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return fmt.Errorf("begin the related_checks rows: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	batch := &pgx.Batch{}
	for _, check := range checks {
		asks.QueueRelatedCheck(batch, check)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func relatedRecordRetryable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	s := store.ReadSQLState(err)
	return s.TransactionRollback() || s.ObjectNotInPrerequisiteState()
}

func (s *Server) persistSuggestions(ctx context.Context, source SuggestionSource, suggestions *displaymodel.Suggestions) {
	offered := make([]asks.Suggestion, 0, len(suggestions.Related)+len(suggestions.OtherProjects))
	offer := func(role string, items []displaymodel.WriteSuggestion) {
		for rank, item := range items {
			offered = append(offered, asks.Suggestion{Role: role, Rank: rank, Kind: item.Kind, ID: item.ID, IssueKey: suggestedIssueKey(item)})
		}
	}
	offer("related", suggestions.Related)
	offer("other_project", suggestions.OtherProjects)
	if len(offered) == 0 {
		return
	}
	batch := &pgx.Batch{}
	asks.QueueSuggestions(batch, storedSource(source), offered)
	tx, err := s.Deps.Store.Pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		slog.Warn("dispatch: write suggestion not recorded", "error", err)
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		slog.Warn("dispatch: write suggestion not recorded", "error", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.Warn("dispatch: write suggestion not recorded", "error", err)
	}
}

func storedSource(source SuggestionSource) asks.SuggestionSource {
	return asks.SuggestionSource{
		Kind: source.Kind, IssueKey: source.IssueKey, ArtifactID: source.ArtifactID, AskID: source.AskID,
		BlockID: source.BlockID, Writer: source.Actor,
	}
}
