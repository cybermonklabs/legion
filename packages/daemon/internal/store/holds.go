package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// HoldClass is the actor class whose deliberate stop a claim hold keeps: an operator may consume
// a hold of either class, the controller only a controller's.
type HoldClass string

const (
	HoldByOperator   HoldClass = "operator"
	HoldByController HoldClass = "controller"
)

// ClaimHold is a claim's deliberate stop that the upgrade conversion kept, with the identity the
// claim had when it was captured. No start of the claim runs while its hold stands.
type ClaimHold struct {
	ID              int64
	ConversionID    string
	Token           claim.Token
	Class           HoldClass
	Project         string
	Tree            string
	Issue           string
	Role            claim.Role
	TreeEpoch       int64
	ClaimGeneration int64
	IssueGeneration *int64
	Session         string
	Incarnation     string
	Entry           *int64
	DeliveryID      string
	OwedStartRow    int64
	Reason          string
	HeldAt          time.Time
}

// PersonHold is a task's, or with no task an issue's own phase's, wait for a person that the
// upgrade conversion kept. No launch of that task, or of the issue, runs while it stands.
type PersonHold struct {
	ID           int64
	ConversionID string
	Issue        string
	Generation   uint64
	PlanVersion  int64
	Task         string
	HoldReason   string
	WaitsFor     string
	HeldAt       time.Time
}

const claimHoldColumns = `id, conversion_id::text, token, class, project, tree, issue, role, tree_epoch, claim_generation,
	issue_generation, session, incarnation, entry, coalesce(delivery_id, ''), coalesce(owed_start_row, 0), reason, held_at`

func scanClaimHold(row pgx.Row) (ClaimHold, error) {
	var h ClaimHold
	var token, class, role string
	err := row.Scan(&h.ID, &h.ConversionID, &token, &class, &h.Project, &h.Tree, &h.Issue, &role, &h.TreeEpoch, &h.ClaimGeneration,
		&h.IssueGeneration, &h.Session, &h.Incarnation, &h.Entry, &h.DeliveryID, &h.OwedStartRow, &h.Reason, &h.HeldAt)
	h.Token, h.Class, h.Role = claim.Token(token), HoldClass(class), claim.Role(role)
	return h, err
}

// StandingClaimHoldsTx reads the unconsumed hold of each of tokens that has one.
func StandingClaimHoldsTx(ctx context.Context, tx pgx.Tx, tokens []claim.Token) (map[claim.Token]ClaimHold, error) {
	names := make([]string, len(tokens))
	for i, token := range tokens {
		names[i] = string(token)
	}
	rows, err := tx.Query(ctx, `select `+claimHoldColumns+` from claim_holds
		where token = any($1::text[]) and consumed_at is null order by token`, names)
	if err != nil {
		return nil, fmt.Errorf("read the standing holds of %d claims: %w", len(tokens), err)
	}
	defer rows.Close()
	holds := map[claim.Token]ClaimHold{}
	for rows.Next() {
		hold, err := scanClaimHold(rows)
		if err != nil {
			return nil, fmt.Errorf("read the standing holds of %d claims: %w", len(tokens), err)
		}
		holds[hold.Token] = hold
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the standing holds of %d claims: %w", len(tokens), err)
	}
	return holds, nil
}

// StandingPersonHoldsTx reads the unconsumed person holds of issue at generation, its tasks' and
// its own (Task ""), in task order.
func StandingPersonHoldsTx(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]PersonHold, error) {
	rows, err := tx.Query(ctx, `select id, conversion_id::text, issue, generation, plan_version, task, hold_reason, waits_for, held_at
		from person_holds where issue = $1 and generation = $2 and consumed_at is null order by task collate "C"`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read the standing person holds of %s: %w", issue, err)
	}
	defer rows.Close()
	var holds []PersonHold
	for rows.Next() {
		var h PersonHold
		var gen int64
		if err := rows.Scan(&h.ID, &h.ConversionID, &h.Issue, &gen, &h.PlanVersion, &h.Task, &h.HoldReason, &h.WaitsFor, &h.HeldAt); err != nil {
			return nil, fmt.Errorf("read the standing person holds of %s: %w", issue, err)
		}
		h.Generation = uint64(gen)
		holds = append(holds, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the standing person holds of %s: %w", issue, err)
	}
	return holds, nil
}
