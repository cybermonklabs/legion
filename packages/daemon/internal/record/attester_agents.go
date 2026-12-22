package record

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func (s *Postgres) ImplementationRolesOf(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct coalesce(nullif(record->>'role', ''), role) as work_role from step_starts
		where issue = $1 and claim = $2 and kind = 'step' and record->>'type' = 'implementation' order by work_role`, issue, string(token))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// AttesterHistory is the work a launch will read. Heads are the selected pull
// request head, or the pinned inputs that the first agent will join. Inputs
// are needed commits that can already be below the pull request's own base.
type AttesterHistory struct {
	Base, DefaultBranch, Session string
	Heads, Inputs, Roles         []string
	OwnerRuns                    []OwnerImplementationRange
}

// OwnerImplementationRange identifies commits added during a recorded
// implementation run. The first base is the branch's start; any remaining
// bases are inputs the owner was asked to join, not work that run created.
type OwnerImplementationRange struct {
	Task  string
	Bases []string
	// Head is empty when the run ended without a readable branch head.
	Head string
}

// OwnerImplementationReport is the authenticated completion being applied
// before its own run has an end in the store.
type OwnerImplementationReport struct {
	Task, Claim, Session, Head string
}

func (s *Postgres) OwnerImplementationRanges(ctx context.Context, tx pgx.Tx, issue string, token claim.Token,
	session string, completing OwnerImplementationReport,
) ([]OwnerImplementationRange, error) {
	if completing.Claim != string(token) || completing.Session != session {
		completing = OwnerImplementationReport{}
	}
	rows, err := tx.Query(ctx, `select task, owner_implementation_bases,
		case when run = 'open' then $5 when owner_implementation_end_unknown then '' else end_commit end as head
		from step_starts where issue = $1 and claim = $2 and role = 'architect' and kind = 'step'
		and record->>'type' = 'implementation' and cardinality(owner_implementation_bases) > 0
		and ((run = 'ended' and owner_implementation_session = $3 and (end_commit <> '' or owner_implementation_end_unknown))
			or (run = 'open' and task = $4 and $5 <> '' and owner_told_session in ('', $3)))
		order by head, task, owner_implementation_bases`, issue, string(token), session, completing.Task, completing.Head)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OwnerImplementationRange, error) {
		var span OwnerImplementationRange
		err := row.Scan(&span.Task, &span.Bases, &span.Head)
		return span, err
	})
}

// ExcludeCurrentOwnerInputs adds the input heads reached since the owner
// started. Their commits can enter the branch through a later join but are
// not implementation by this owner run. Keep the run's starting base first.
func (p *StoredPlan) ExcludeCurrentOwnerInputs(ranges []OwnerImplementationRange) {
	for i := range ranges {
		span := &ranges[i]
		inputs, _ := p.KnownJoinInputs(span.Task)
		for _, head := range slices.Compact(slices.Sorted(maps.Values(inputs))) {
			if !slices.Contains(span.Bases, head) {
				span.Bases = append(span.Bases, head)
			}
		}
	}
}

func (s *Postgres) KeepOwnerImplementationEnd(ctx context.Context, tx pgx.Tx, ref StepRef, session string, unknown bool) error {
	_, err := tx.Exec(ctx, `update step_starts set owner_implementation_session = $7, owner_implementation_end_unknown = $8 where `+runKey+
		` and run = 'ended' and role = 'architect' and record->>'type' = 'implementation'`, ref.keyArgs(session, unknown)...)
	return err
}

// ReserveIndependentAttester leaves the original key and its claim intact. Name
// allocation and the binding to this plan place commit with the step start.
func (s *Postgres) ReserveIndependentAttester(ctx context.Context, tx pgx.Tx, step PlanStep) (claim.Agent, error) {
	rows, err := tx.Query(ctx, `select agent, independent_agent from plan_steps where issue = $1
		union all select name, '' from plan_key_names where issue = $1
		union all select role, '' from plan_roles where issue = $1
		union all select token, '' from claims where issue = $1`, step.Issue)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	used := make(map[claim.Agent]bool)
	for rows.Next() {
		var assigned, independent claim.Agent
		if err := rows.Scan(&assigned, &independent); err != nil {
			return "", err
		}
		used[assigned], used[independent] = true, true
		if _, slot, ok := claim.Token(assigned).Cut(); ok {
			used[slot] = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	for n := claim.FirstAgentNumber; ; n++ {
		name := claim.NumberedAgentName(claim.Role(step.Role), n)
		if used[name] || pods.ClaimNameReserved(ctx, name, claim.Role(step.Role)) {
			continue
		}
		updated, err := tx.Exec(ctx, `update plan_steps set independent_agent = $7
			where issue = $1 and generation = $2 and task = $3 and position = $4 and role = $5 and agent_key = $6 and independent_agent = ''`,
			step.Issue, int64(step.Generation), step.Task, step.Position, step.Role, step.AgentKey, string(name))
		if err != nil {
			return "", err
		}
		if updated.RowsAffected() != 1 {
			return "", fmt.Errorf("reserve independent agent of %s task %s step %d: the assignment changed", step.Issue, step.Task, step.Position)
		}
		return name, nil
	}
}
