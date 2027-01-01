package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type agents struct{ tables, rows, tokens []string }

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
		var row, issue string
		var role claim.Role
		var named claim.Token
		if _, err := pgx.ForEachRow(rows, []any{&row, &issue, &role, &named}, func() error {
			if agent, stands := agentOf(issue, role, named); stands {
				read.tables, read.rows, read.tokens = append(read.tables, from.table), append(read.rows, row), append(read.tokens, string(agent))
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return read, nil
}

func agentOf(issue string, role claim.Role, named claim.Token) (claim.Token, bool) {
	project, err := claim.ProjectToken(claim.ProjectOfKey(issue))
	if err != nil {
		return "", false
	}
	token, err := record.ClaimOrOwn(project, issue, role, named)
	if err != nil {
		return "", false
	}
	of, _ := token.IssueKey()
	return token, of == issue
}

func agentsAs(name string, first int) string {
	return fmt.Sprintf("%s as (select * from unnest($%d::text[], $%d::text[], $%d::text[]) as named(source, id, agent))", name, first, first+1, first+2)
}

func (a *agents) arguments() []any { return []any{a.tables, a.rows, a.tokens} }
