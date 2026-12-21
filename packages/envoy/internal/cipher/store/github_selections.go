package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type GitHubSelection struct {
	ID                 uuid.UUID
	At                 time.Time
	Revision           int64
	Route              string
	Principal          string
	Repositories       []string
	RequestType        []string
	Host, Method, Path string
	GraphQL            json.RawMessage
	Credential         string
	Installation       int64
	Reason             string
	Policies           []string
	Apps               []string
}

func (s *Store) RecordSelection(ctx context.Context, rec GitHubSelection) error {
	if rec.ID == uuid.Nil {
		id, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		rec.ID = id
	}
	var at *time.Time
	if !rec.At.IsZero() {
		at = &rec.At
	}
	_, err := s.Pool.Exec(ctx, `insert into github_selections
		(id,at,revision,route,principal,repositories,request_type,host,method,path,graphql,credential,installation,reason,policies,apps)
		values ($1,coalesce($2,now()),$3,$4,$5,coalesce($6::text[],'{}'),coalesce($7::text[],'{}'),$8,$9,$10,$11,
			nullif($12,''),nullif($13::bigint,0),nullif($14,''),coalesce($15::text[],'{}'),coalesce($16::text[],'{}'))`,
		rec.ID, at, rec.Revision, rec.Route, rec.Principal, rec.Repositories, rec.RequestType, rec.Host, rec.Method, rec.Path,
		rec.GraphQL, rec.Credential, rec.Installation, rec.Reason, rec.Policies, rec.Apps)
	return err
}

// Unresolved targets can leave the same recorded inputs as a resolved request. Keep the
// policy-independent invalid-request case separate so it cannot hide a case to replay.
func (s *Store) SelectionCases(ctx context.Context, since time.Time) ([]GitHubSelection, error) {
	rows, err := s.Pool.Query(ctx, `select distinct on
		(route,principal,repositories,request_type,host,method,path,graphql,reason is not distinct from 'invalid-request')
		id,at,revision,route,principal,repositories,request_type,host,method,path,graphql,
		coalesce(credential,''),coalesce(installation,0),coalesce(reason,''),policies,apps
		from github_selections where at >= $1
		order by route,principal,repositories,request_type,host,method,path,graphql,reason is not distinct from 'invalid-request',at desc,id desc`, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rec GitHubSelection, err error) {
		err = row.Scan(&rec.ID, &rec.At, &rec.Revision, &rec.Route, &rec.Principal, &rec.Repositories, &rec.RequestType,
			&rec.Host, &rec.Method, &rec.Path, &rec.GraphQL, &rec.Credential, &rec.Installation, &rec.Reason, &rec.Policies, &rec.Apps)
		return rec, err
	})
}

func (s *Store) SweepSelections(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `delete from github_selections where at < $1`, before)
	return tag.RowsAffected(), err
}
