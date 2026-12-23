package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ArchitectWait is a declaration on the issue's architect claim, not on a phase run.
// Generation fences the declaration to the issue's work, even when its architect serves the tree's run.
type ArchitectWait struct {
	RunWait
	Generation uint64      `json:"generation"`
	Issue      string      `json:"-"`
	Claim      claim.Token `json:"-"`

	claimSession string
	claimState   supervise.ClaimState
	suspendedBy  supervise.SuspendSource
}

// Applies also accepts an ended declaration: the outbox fences the delivery of an expired wait.
func (w ArchitectWait) Applies(issue Issue) bool {
	return w.Issue == issue.Key && w.Generation == issue.Generation && InWorkflow(issue) &&
		w.Session == w.claimSession && supervise.HoldsRole(w.claimState, w.suspendedBy)
}

// PutArchitectWait replaces only the requesting session's own architect declaration. Claim saves
// leave this column alone. Lock the claim until the declaration and its timer commit together.
func (s *Postgres) PutArchitectWait(ctx context.Context, tx pgx.Tx, wait ArchitectWait) (bool, error) {
	var state supervise.ClaimState
	var suspended supervise.SuspendSource
	err := tx.QueryRow(ctx, `select state, suspended_by from claims
		where token = $1 and issue = $2 and role = 'architect' and session = $3 for update`,
		string(wait.Claim), wait.Issue, wait.Session).Scan(&state, &suspended)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the declaring architect of %s: %w", wait.Issue, err)
	}
	if !supervise.HoldsRole(state, suspended) {
		return false, nil
	}
	body, err := json.Marshal(wait)
	if err != nil {
		return false, fmt.Errorf("encode the architect wait of %s: %w", wait.Issue, err)
	}
	_, err = tx.Exec(ctx, `update claims set architect_wait = $2::jsonb where token = $1`, string(wait.Claim), body)
	if err != nil {
		return false, fmt.Errorf("write the architect wait of %s: %w", wait.Issue, err)
	}
	return true, nil
}

func (s *Postgres) ArchitectWaitOfClaim(ctx context.Context, tx pgx.Tx, token claim.Token) (ArchitectWait, bool, error) {
	return scanArchitectWait(tx.QueryRow(ctx, architectWaitRead+`and token = $1`, string(token)))
}

func (s *Postgres) ArchitectWaitOfID(ctx context.Context, tx pgx.Tx, issue, id string) (ArchitectWait, bool, error) {
	return scanArchitectWait(tx.QueryRow(ctx, architectWaitRead+`and issue = $1 and architect_wait->>'id' = $2`, issue, id))
}

const architectWaitRead = `select architect_wait, issue, token, session, state, suspended_by from claims
	where architect_wait is not null and role = 'architect' `

func scanArchitectWait(row pgx.Row) (ArchitectWait, bool, error) {
	var wait ArchitectWait
	var body []byte
	if err := row.Scan(&body, &wait.Issue, &wait.Claim, &wait.claimSession, &wait.claimState, &wait.suspendedBy); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ArchitectWait{}, false, nil
		}
		return ArchitectWait{}, false, fmt.Errorf("read architect wait: %w", err)
	}
	if err := json.Unmarshal(body, &wait); err != nil {
		return ArchitectWait{}, false, fmt.Errorf("decode the architect wait of %s: %w", wait.Issue, err)
	}
	return wait, true, nil
}

// EndArchitectWait leaves the expired declaration in place for the delivery fence. A late end
// compares the declaration's id and cannot end a newer wait on the claim.
func (s *Postgres) EndArchitectWait(ctx context.Context, tx pgx.Tx, wait ArchitectWait, cause, by string, at time.Time) (bool, error) {
	ended, err := tx.Exec(ctx, `update claims set architect_wait = architect_wait ||
		jsonb_build_object('endedAt', $3::timestamptz, 'endCause', $4::text, 'endedBy', $5::text)
		where token = $1 and architect_wait->>'id' = $2 and not (architect_wait ? 'endedAt')`,
		string(wait.Claim), wait.ID, at.UTC(), cause, by)
	if err != nil {
		return false, fmt.Errorf("end the architect wait of %s: %w", wait.Issue, err)
	}
	return ended.RowsAffected() == 1, nil
}
