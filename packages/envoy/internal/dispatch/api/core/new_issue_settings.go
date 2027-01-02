package core

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type NewIssueSettings struct {
	Label   string `json:"label"`
	Session string `json:"session"`
}

func (s *Server) ConfiguredNewIssue(ctx context.Context) (NewIssueSettings, error) {
	return s.aroundNewIssueSettings(s.storedNewIssueSettings)(ctx)
}

func (s *Server) storedNewIssueSettings(ctx context.Context) (NewIssueSettings, error) {
	if _, err := s.ReadyPool(); err != nil {
		return NewIssueSettings{}, err
	}
	var set NewIssueSettings
	err := store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerReadsNewIssueSettings, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return NewIssueSettings{Label: s.Deps.NewIssueLabel, Session: s.Deps.NewIssueSession}, nil
	}
	return set, err
}
