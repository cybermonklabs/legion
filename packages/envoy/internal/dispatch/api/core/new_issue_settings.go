package core

import (
	"context"

	"errors"

	"github.com/jackc/pgx/v5"
)

type NewIssueSettings struct {
	Label   string `json:"label"`
	Session string `json:"session"`
}

func (s *Server) ConfiguredNewIssue(ctx context.Context) (NewIssueSettings, error) {
	if set := s.NewIssueOverride.Load(); set != nil {
		return *set, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return NewIssueSettings{}, err
	}
	var set NewIssueSettings
	err = pool.QueryRow(ctx, `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewIssueSettings{Label: s.Deps.NewIssueLabel, Session: s.Deps.NewIssueSession}, nil
	}
	return set, err
}
