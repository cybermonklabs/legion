package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

type builtSQL string

func ownTokenSQL(project, issue, role string) string {
	return `'legion-' || ` + project + ` || '-' || lower(` + issue + `) || '-' || ` + role
}

func startNamesClaim(token string) string {
	return `(outbox.payload->>'claim' = ` + token + ` or (coalesce(outbox.payload->>'claim', '') = '' and ` + token + ` = ` + string(startOwnTokenSQL) + `))`
}

var startOwnTokenSQL = builtSQL(ownTokenSQL("lower(split_part(outbox.issue, '-', 1))", "outbox.issue", "coalesce(outbox.payload->>'role', '')"))

func SignOffStartQueued(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, generation uint64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1
		and kind = 'supervise' and payload->>'op' = 'start'
		and payload @> jsonb_build_object('role', 'merger', 'afterSignOff', true, 'generation', $3::bigint)
		and `+startNamesClaim("$2")+`)`, issue, string(token), int64(generation)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a marked merger start of %s's claim %s is queued: %w", issue, token, err)
	}
	return queued, nil
}

func StandsForUnstartedClaim(ctx context.Context, tx pgx.Tx, issue string, outOfWorkflow func(status string) bool) (bool, error) {
	var issuePhase, status, rootPhase, rootStatus string
	var lingering, rootLingering, openCheck bool
	err := tx.QueryRow(ctx, `select i.phase, i.status, i.linger_until is not null,
		root.phase, root.status, root.linger_until is not null,
		exists (select 1 from production_checks pc where pc.issue = i.key and pc.closed_at is null)
		from issues i join issues root on root.key = i.tree where i.key = $1 for share of i, root`, issue).Scan(
		&issuePhase, &status, &lingering, &rootPhase, &rootStatus, &rootLingering, &openCheck)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether %s stands for a claim no start has run against: %w", issue, err)
	}
	if openCheck {
		return true, nil
	}
	return pods.InWorkflowNotLingering(
		pods.Standing{Phase: phase.Phase(issuePhase), Status: status, Lingers: lingering},
		pods.Standing{Phase: phase.Phase(rootPhase), Status: rootStatus, Lingers: rootLingering},
		outOfWorkflow), nil
}

func IssuePhaseAndStatusForShare(ctx context.Context, tx pgx.Tx, issue string) (phase.Phase, string, bool, error) {
	var at, status string
	err := tx.QueryRow(ctx, `select phase, status from issues where key = $1 for share`, issue).Scan(&at, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("read the phase and status of %s under a share lock: %w", issue, err)
	}
	return phase.Phase(at), status, true, nil
}
