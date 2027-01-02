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

func LockNewIssueSettings(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table new_issue_settings in share mode`)
}

func (s *Server) ConfiguredNewIssue(ctx context.Context, db Queryer) (NewIssueSettings, error) {
	if set := s.NewIssueOverride.Load(); set != nil {
		return *set, nil
	}
	if db == nil {
		pool, err := s.ReadyPool()
		if err != nil {
			return NewIssueSettings{}, err
		}
		db = pool
	}
	var set NewIssueSettings
	err := db.QueryRow(ctx, `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewIssueSettings{Label: s.Deps.NewIssueLabel, Session: s.Deps.NewIssueSession}, nil
	}
	return set, err
}
