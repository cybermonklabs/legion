package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type RequestDecision struct {
	ID                 uuid.UUID
	At                 time.Time
	Revision           int64
	Route              string
	Principal          string
	Profile            string
	Kind               string
	LifetimeSeconds    int32
	Session            bool
	Project, Issue     string
	Repositories       []string
	RequestType        []string
	Host, Method, Path string
	// APIHost is whether the request went to the deployment's GitHub API host, which a replay
	// reads rather than deriving it from Host (ghrequest.Record.APIHost).
	APIHost  bool
	GraphQL  json.RawMessage
	Allowed  bool
	Reason   string
	Policies []string
	// InvalidRequest marks a case whose latest answer does not depend on policy, so a dry run
	// counts it and never replays it.
	InvalidRequest bool
}

// DecisionDrop is one replica's count of decisions it could not record in one minute. The writer
// carries it in the next batch's transaction, so a dry run can tell that its window is incomplete.
type DecisionDrop struct {
	Replica string
	Minute  time.Time
	Dropped int64
}

// RecordRequestDecisions writes the batch and its drop counts in one transaction, so a dry run
// never reads rows of a window whose drop count has not landed. An empty recs with drops writes
// the drops alone.
func (s *Store) RecordRequestDecisions(ctx context.Context, recs []RequestDecision, drops []DecisionDrop) error {
	if len(recs) == 0 && len(drops) == 0 {
		return nil
	}
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		for _, rec := range recs {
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
			batch.Queue(`insert into github_request_decisions
				(id,at,revision,route,principal,profile,kind,lifetime_seconds,session,project,issue,
					repositories,request_type,host,api_host,method,path,graphql,allowed,reason,policies)
				values ($1,coalesce($2,now()),$3,$4,$5,$6,$7,$8,$9,nullif($10,''),nullif($11,''),
					coalesce($12::text[],'{}'),coalesce($13::text[],'{}'),$14,$15,$16,$17,$18,$19,nullif($20,''),
					coalesce($21::text[],'{}'))`,
				rec.ID, at, rec.Revision, rec.Route, rec.Principal, rec.Profile, rec.Kind, rec.LifetimeSeconds,
				rec.Session, rec.Project, rec.Issue, rec.Repositories, rec.RequestType, rec.Host, rec.APIHost,
				rec.Method, rec.Path, rec.GraphQL, rec.Allowed, rec.Reason, rec.Policies)
		}
		for _, drop := range drops {
			if drop.Dropped <= 0 {
				continue
			}
			batch.Queue(`insert into github_request_decision_drops (minute,replica,dropped)
				values (date_trunc('minute',$1::timestamptz),$2,$3)
				on conflict (minute,replica) do update set
					dropped = github_request_decision_drops.dropped + excluded.dropped`,
				drop.Minute, drop.Replica, drop.Dropped)
		}
		if batch.Len() == 0 {
			return nil
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

// RequestDecisionDrops answers every replica's drops since, 0 where no row is.
func (s *Store) RequestDecisionDrops(ctx context.Context, since time.Time) (int64, error) {
	var dropped int64
	err := s.Pool.QueryRow(ctx, `select coalesce(sum(dropped),0) from github_request_decision_drops
		where minute >= date_trunc('minute',$1::timestamptz)`, since).Scan(&dropped)
	return dropped, err
}

// RequestDecisionCases answers each distinct case with its latest row. An invalid-request answer
// does not depend on policy, so its case is kept apart from a case of the same inputs that a
// policy decided: replaying one in place of the other would hide a case the dry run must show.
// api_host is part of a case because host does not say it: the setting that names a deployment's
// API host can change, and the same request is then decided with a request type or without one.
func (s *Store) RequestDecisionCases(ctx context.Context, since time.Time) ([]RequestDecision, error) {
	rows, err := s.Pool.Query(ctx, `select distinct on
		(route,principal,profile,kind,lifetime_seconds,session,project,issue,repositories,host,api_host,method,path,graphql,
			reason is not distinct from 'invalid-request')
		id,at,revision,route,principal,profile,kind,lifetime_seconds,session,
		coalesce(project,''),coalesce(issue,''),repositories,request_type,host,api_host,method,path,graphql,
		allowed,coalesce(reason,''),policies
		from github_request_decisions where at >= $1
		order by route,principal,profile,kind,lifetime_seconds,session,project,issue,repositories,host,api_host,method,path,graphql,
			reason is not distinct from 'invalid-request',at desc,id desc`, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rec RequestDecision, err error) {
		err = row.Scan(&rec.ID, &rec.At, &rec.Revision, &rec.Route, &rec.Principal, &rec.Profile, &rec.Kind,
			&rec.LifetimeSeconds, &rec.Session, &rec.Project, &rec.Issue, &rec.Repositories, &rec.RequestType,
			&rec.Host, &rec.APIHost, &rec.Method, &rec.Path, &rec.GraphQL, &rec.Allowed, &rec.Reason, &rec.Policies)
		rec.InvalidRequest = rec.Reason == "invalid-request"
		return rec, err
	})
}

// SweepRequestDecisions deletes the rows of both tables older than before.
func (s *Store) SweepRequestDecisions(ctx context.Context, before time.Time) (int64, error) {
	var deleted int64
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from github_request_decisions where at < $1`, before)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected()
		drops, err := tx.Exec(ctx, `delete from github_request_decision_drops
			where minute < date_trunc('minute',$1::timestamptz)`, before)
		if err != nil {
			return err
		}
		deleted += drops.RowsAffected()
		return nil
	})
	return deleted, err
}
