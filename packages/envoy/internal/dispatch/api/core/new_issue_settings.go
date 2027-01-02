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

// LockNewIssueSettings holds the deployment's new-issue settings in share mode until tx ends.
func LockNewIssueSettings(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table new_issue_settings in share mode`)
}

// ConfiguredNewIssueIn reads the deployment's new-issue settings in db, or on the ready pool when db is nil.
func (s *Server) ConfiguredNewIssueIn(ctx context.Context, db Queryer) (NewIssueSettings, error) {
	if set := s.Hooks.newIssueOverride(); set != nil {
		return *set, nil
	}
	if db == nil {
		if _, err := s.ReadyPool(); err != nil {
			return NewIssueSettings{}, err
		}
		db = s.StoreOf(ctx).Pool
	}
	var set NewIssueSettings
	err := store.AsOwnerIn(ctx, db, store.OwnerReadsNewIssueSettings, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return NewIssueSettings{Label: s.Deps.NewIssueLabel, Session: s.Deps.NewIssueSession}, nil
	}
	return set, err
}
