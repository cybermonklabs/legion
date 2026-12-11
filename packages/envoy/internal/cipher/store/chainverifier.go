package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// ChainVerifier builds the record.ChainVerifier that re-verifies records of one kind
// (record.KindAgentSecret for requests.Machine's grants, record.KindLauncherCredential for
// enroll.Service.AuthenticateLauncher) straight from this store: FetchRecord finds a record only
// of that kind, so a record of one kind never backs the other's credential, and FetchDecisions
// reads every terminal decision event the record carries, oldest first. Its rows map onto
// record.TerminalEvent by column name, never by position: which arm of the chain check admits an
// approval is read off actor (record.ChainVerifier.Verify), and actor and login are both strings
// in the same select list, so a select read by position would still compile with the two columns
// swapped. login is the one column of the three that is nullable (0006_approval_by_login.up.sql:
// an event no human decided has none), so it alone is coalesced, and the coalesce is given the
// column's own name to be matched by.
func (s *Store) ChainVerifier(kind, audience string, skew time.Duration) *record.ChainVerifier {
	return chainVerifier(s.Pool, kind, audience, skew)
}

// ChainVerifierTx uses the same record verification readers in a caller-owned
// transaction. It sees uncommitted constituent and aggregate writes, and takes
// no row locks of its own; the caller supplies the parent-lock discipline.
func ChainVerifierTx(tx pgx.Tx, kind, audience string, skew time.Duration) *record.ChainVerifier {
	return chainVerifier(tx, kind, audience, skew)
}

type recordQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func chainVerifier(q recordQuerier, kind, audience string, skew time.Duration) *record.ChainVerifier {
	return &record.ChainVerifier{
		Kind:     kind,
		Audience: audience,
		Skew:     skew,
		FetchRecord: func(ctx context.Context, recordID string) (string, time.Time, bool, error) {
			var body string
			var createdAt time.Time
			err := q.QueryRow(ctx, `select body, created_at from credential_requests where id=$1 and kind=$2`, recordID, kind).Scan(&body, &createdAt)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", time.Time{}, false, nil
			}
			if err != nil {
				return "", time.Time{}, false, err
			}
			return body, createdAt, true, nil
		},
		FetchDecisions: func(ctx context.Context, recordID string) ([]record.TerminalEvent, error) {
			rows, err := q.Query(ctx, `select event, coalesce(login, '') as login, actor from credential_request_events
				where record_id=$1 and event = any($2) order by id`, recordID, record.TerminalEventNames())
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowToStructByName[record.TerminalEvent])
		},
		Revoked: func(ctx context.Context, recordID string) (bool, error) {
			var revoked bool
			err := q.QueryRow(ctx, `select exists(select 1 from credential_request_events where record_id=$1 and event='revoked')`, recordID).Scan(&revoked)
			return revoked, err
		},
		FetchKeyState: func(ctx context.Context, parentRecordID string) (record.KeyState, error) {
			var state record.KeyState
			var requestID string
			if err := q.QueryRow(ctx, `select id, decision_mode, coalesce(aggregate_record_id, '') from requests where record_id=$1`, parentRecordID).
				Scan(&requestID, &state.Mode, &state.AggregateRecordID); err != nil {
				return state, err
			}
			rows, err := q.Query(ctx, `select name, decision, coalesce(key_approver, ''), key_lifetime_seconds,
				coalesce(key_result, ''), coalesce(key_actor, ''), coalesce(decision_record_id, ''),
				source, airlock_digest, airlock_kind, coalesce(target_account, ''), target_repositories,
				github_app_field, github_app_read_only, key_revoked_at is not null
				from request_secrets where request_id=$1 order by name`, requestID)
			if err != nil {
				return state, err
			}
			defer rows.Close()
			for rows.Next() {
				var key record.KeyRow
				var kind []byte
				if err := rows.Scan(&key.Name, &key.Decision, &key.Approver, &key.LifetimeSeconds, &key.Result,
					&key.Actor, &key.RecordID, &key.Authority.Source, &key.Authority.ProfileDigest, &kind,
					&key.Authority.Target.Account, &key.Authority.Target.Repositories,
					&key.Authority.GitHubAppField, &key.Authority.GitHubAppReadOnly, &key.Revoked); err != nil {
					return state, err
				}
				if len(kind) != 0 {
					if err := json.Unmarshal(kind, &key.Authority.Kind); err != nil {
						return state, err
					}
				}
				state.Rows = append(state.Rows, key)
			}
			return state, rows.Err()
		},
	}
}
