package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type agents struct{ tables, rows, tokens []string }

const noAgent = "no agent"

var agentRows = []struct{ table, query string }{
	{"outbox", `select id::text, issue, coalesce(payload->>'role', ''), coalesce(payload->>'claim', '') from outbox where kind = 'supervise' and payload->>'op' = 'start'`},
	{"pod_wake_backstops", `select id::text, issue, role, coalesce(to_jsonb(pod_wake_backstops)->>'claim', '') from pod_wake_backstops`},
}

func readAgents(ctx context.Context, conn *pgx.Conn) (*agents, error) {
	read := &agents{}
	for _, from := range agentRows {
		var stands bool
		if err := conn.QueryRow(ctx, "select to_regclass($1) is not null", from.table).Scan(&stands); err != nil {
			return nil, err
		}
		if !stands {
			continue
		}
		rows, err := conn.Query(ctx, from.query)
		if err != nil {
			return nil, err
		}
		var row, issue, role, named string
		if _, err := pgx.ForEachRow(rows, []any{&row, &issue, &role, &named}, func() error {
			read.tables, read.rows, read.tokens = append(read.tables, from.table), append(read.rows, row), append(read.tokens, agentOf(issue, role, named))
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return read, nil
}

func agentOf(issue, role, named string) string {
	project, err := claim.ProjectToken(claim.ProjectOfKey(issue))
	if err != nil {
		return noAgent
	}
	token, err := record.SuperviseRequest{Role: claim.Role(role), Claim: claim.Token(named)}.ClaimOf(project, issue)
	if err != nil {
		return noAgent
	}
	return string(token)
}

func agentsAs(name string, first int) string {
	return fmt.Sprintf("%s as (select * from unnest($%d::text[], $%d::text[], $%d::text[]) as named(source, id, agent))", name, first, first+1, first+2)
}

func (a *agents) arguments() []any { return []any{a.tables, a.rows, a.tokens} }
