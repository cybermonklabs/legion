package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	runBearerPrefix = "dhr_"
	harnessRunLease = 30 * time.Second
)

var errHarnessRunNotOwned = errors.New("the harness run is ended, expired, or held by another starter")

type harnessRun struct {
	ID           uuid.UUID
	Kind, Ref    string
	Session      uuid.UUID
	Grant        runGrant
	RewriteBasis json.RawMessage
}

// The feature's stable run ID is also the root creation key for every attempt.
func (s *server) createHarnessRun(ctx context.Context, id uuid.UUID, kind, ref string, g runGrant, endsAt time.Time) error {
	if id == uuid.Nil {
		return errors.New("a harness run needs the feature's run id")
	}
	if _, err := uuid.Parse(ref); err != nil {
		return err
	}
	if _, err := s.actorForGrant(ctx, g); err != nil {
		return err
	}
	_, err := s.deps.Store.Pool.Exec(ctx, `insert into harness_runs (id, kind, ref, actor_grant, ends_at) values ($1, $2, $3, $4, $5)`,
		id, kind, ref, g, endsAt)
	return err
}

// A starter ID is unique to one feature worker's attempt. Reclaiming a lease
// uses a new ID; renewing it retains the current ID and cannot revive expiry.
func (s *server) claimHarnessRunStarter(ctx context.Context, id uuid.UUID, starter string) (bool, error) {
	if starter == "" {
		return false, errors.New("a harness run needs a starter identity")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var locked uuid.UUID
	if err := tx.QueryRow(ctx, `select id from harness_runs where id = $1 for update`, id).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	result, err := tx.Exec(ctx, `update harness_runs
		set consumer = $2, consumer_expires_at = clock_timestamp() + $3::interval,
			starters = case when consumer = $2 then starters else array_append(starters, $2) end
		where id = $1 and state = 'open' and ends_at > clock_timestamp()
		and ((not ($2 = any(starters)) and (consumer is null or consumer_expires_at <= clock_timestamp()))
			or (consumer = $2 and consumer_expires_at > clock_timestamp()))`, id, starter, intervalOf(harnessRunLease))
	if err != nil || result.RowsAffected() != 1 {
		return false, err
	}
	err = tx.Commit(ctx)
	return err == nil, err
}

func (s *server) harnessRunGrant(ctx context.Context, runID uuid.UUID, starter string) (runGrant, error) {
	var grant runGrant
	err := s.deps.Store.Pool.QueryRow(ctx, `select actor_grant from harness_runs where id = $1 and state = 'open'
		and ends_at > clock_timestamp() and consumer = $2 and consumer_expires_at > clock_timestamp()`, runID, starter).Scan(&grant)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errHarnessRunNotOwned
	}
	if err == nil {
		_, err = s.actorForGrant(ctx, grant)
	}
	return grant, err
}

func (s *server) beginHarnessRunAttempt(ctx context.Context, runID uuid.UUID, starter string) (uuid.UUID, string, error) {
	if _, err := s.harnessRunGrant(ctx, runID, starter); err != nil {
		return uuid.Nil, "", err
	}
	tx, err := s.lockHarnessRunOwner(ctx, runID, starter)
	if err != nil {
		return uuid.Nil, "", err
	}
	defer tx.Rollback(ctx)
	var secret [32]byte
	rand.Read(secret[:])
	bearer := runBearerPrefix + base64.RawURLEncoding.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(bearer))
	attempt := uuid.New()
	var created uuid.UUID
	err = tx.QueryRow(ctx, `with claimed as (
		update harness_runs set starts = starts + 1
		where id = $1 and state = 'open' and session is null and ends_at > clock_timestamp()
		and consumer = $2 and consumer_expires_at > clock_timestamp()
		and starts < $5
		returning id
	) insert into harness_run_attempts (id, run_id, starter, bearer_sha256)
	select $3, id, $2, $4 from claimed returning id`, runID, starter, attempt, digest[:], definitionAttempts).Scan(&created)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errors.New("the harness run is already bound, has no start attempts left, or the starter lost the run")
	}
	if err != nil {
		return uuid.Nil, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, "", err
	}
	return created, bearer, nil
}

type harnessRunRoot struct {
	ID      uuid.UUID
	Attempt *uuid.UUID
}

// Lookup also finds a late Start whose grant is revoked, so the cleanup path
// can close that session without ever admitting its bearer or prompting it.
func (s *server) lookupHarnessRunSession(ctx context.Context, runID uuid.UUID) (harnessRunRoot, error) {
	if s.deps.HarnessReader == nil {
		return harnessRunRoot{}, errors.New("the harness provenance database is not configured")
	}
	var session harnessRunRoot
	err := s.deps.HarnessReader.QueryRow(ctx, `select id, creation_attempt from sessions
		where parent_id is null and owner = 'service:dispatch' and create_key = $1 and workspace is null`,
		"run:"+runID.String()).Scan(&session.ID, &session.Attempt)
	return session, err
}

// A session/new response (including one from the losing Start) gives no grant
// provenance. Only the winning root row supplies the attempt whose hash is bound.
func (s *server) recoverHarnessRunSession(ctx context.Context, runID uuid.UUID, starter string) (uuid.UUID, error) {
	root, err := s.lookupHarnessRunSession(ctx, runID)
	if err != nil {
		return uuid.Nil, err
	}
	if root.Attempt == nil {
		return uuid.Nil, errors.New("the harness root has no committed creation attempt")
	}
	if _, err := s.harnessRunGrant(ctx, runID, starter); err != nil {
		return uuid.Nil, err
	}
	tx, err := s.lockHarnessRunOwner(ctx, runID, starter)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	var session uuid.UUID
	err = tx.QueryRow(ctx, `with picked as (
		update harness_runs r set session = $3, winning_attempt = $4,
			bearer_sha256 = coalesce(r.bearer_sha256, a.bearer_sha256)
		from (select (select bearer_sha256 from harness_run_attempts where run_id = $1 and id = $4) as bearer_sha256) a
		where r.id = $1 and r.state = 'open' and r.ends_at > clock_timestamp()
		and r.consumer = $2 and r.consumer_expires_at > clock_timestamp()
		and ((r.session is null and a.bearer_sha256 is not null) or (r.session = $3 and r.winning_attempt = $4))
		returning r.session
	), discarded as (
		delete from harness_run_attempts where run_id = $1 and exists (select 1 from picked)
	)
	select session from picked`, runID, starter, root.ID, *root.Attempt).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errors.New("the committed creation attempt does not match a live grant of this run")
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	return session, err
}

func (s *server) endHarnessRun(ctx context.Context, id uuid.UUID, starter string) error {
	tx, err := s.lockHarnessRunOwner(ctx, id, starter)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var ended bool
	err = tx.QueryRow(ctx, `with ended as (
		update harness_runs set state = 'ended', end_state='pending', ended_at=clock_timestamp(),
			end_retry_at=clock_timestamp(), end_reason='starter_ended' where id = $1 and state = 'open'
		and consumer = $2 and consumer_expires_at > clock_timestamp() returning id
	), discarded as (
		delete from harness_run_attempts where run_id = $1 and exists (select 1 from ended)
	) select exists (select 1 from ended)`, id, starter).Scan(&ended)
	if err == nil && !ended {
		err = errHarnessRunNotOwned
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	return err
}

// Lock before reading or deleting attempts: a single statement that waits
// behind a concurrent mint cannot see its newly inserted attempt rows.
func (s *server) lockHarnessRunOwner(ctx context.Context, id uuid.UUID, starter string) (pgx.Tx, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	var held uuid.UUID
	err = tx.QueryRow(ctx, `select id from harness_runs where id=$1 and state='open'
		and consumer=$2 and consumer_expires_at > clock_timestamp() for update`, id, starter).Scan(&held)
	if err != nil {
		_ = tx.Rollback(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			err = errHarnessRunNotOwned
		}
		return nil, err
	}
	return tx, nil
}

func (s *server) harnessRunForBearer(ctx context.Context, token string) (harnessRun, error) {
	digest := sha256.Sum256([]byte(token))
	var run harnessRun
	err := s.deps.Store.Pool.QueryRow(ctx, `select r.id, r.kind, r.ref, r.session, r.actor_grant, r.rewrite_basis
		from harness_runs r where r.bearer_sha256 = $1 and r.state = 'open'
		and r.session is not null and r.ends_at > clock_timestamp()
		and case r.kind
			when 'define' then exists (select 1 from definitions d where d.id = r.ref::uuid
				and d.person = r.actor_grant ->> 'Login' and d.finished_at is null)
			when 'rewrite' then exists (
				select 1 from ask_rewrites w join asks a on a.id = w.ask_id
				where w.ask_id = r.ref::uuid and w.run = r.id and a.state = 'open'
				and (w.state = 'rewriting' or (w.state = 'rewritten' and w.refined_at is null and r.result = '"applied"'::jsonb
					and a.edited_at = r.applied_edited_at
					and r.applied_edited_at = nullif(r.rewrite_basis ->> 'AppliedAt', '')::timestamptz)))
			else false end`, digest[:]).Scan(&run.ID, &run.Kind, &run.Ref, &run.Session, &run.Grant, &run.RewriteBasis)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.Unauthorized, "the harness run grant or its feature run is no longer active")
	}
	return run, err
}
