package conversationkit

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// RoleAddresses gives the address that reaches the agent of a Legion role, by the address that a writer
// makes from the role's name. An agent in a free place of its issue's pod, a task agent and an agent with
// a plan's name claim their own names, and nobody claims the role's.
type RoleAddresses map[string]string

// Of is the address that a post to target goes to: target itself, unless it names a role whose agent
// claims another name.
func (a RoleAddresses) Of(target string) string {
	return cmp.Or(a[target], target)
}

// legionRoleOf reads target as the token of a role's name, or as the name alone of a role of issue.
func legionRoleOf(target string, issue *string) (token, key, role string, named bool) {
	name, routed := strings.CutPrefix(target, "role:")
	if !routed {
		return "", "", "", false
	}
	if project, key, role, cut := legionclaim.CutClaimToken(name); cut {
		return name, key, role, project == strings.ToLower(core.LegionProjectOf(key))
	}
	if issue == nil || !legionclaim.IsRole(name) {
		return "", "", "", false
	}
	return legionclaim.RoleToken(strings.ToLower(core.LegionProjectOf(*issue)), *issue, name), *issue, name, true
}

// ReadRoleAddresses reads the addresses of those targets of a post by writer that name a Legion role. An agent
// that holds a role of issue, the issue that the post is on, can also name another role of it by the name alone.
// A holder that claims the role's own name keeps its posts. Of the others it takes the one that
// legionkit.RoleHolderFoldWins picks, among those that the caller of ctx sees.
func (s *Server) ReadRoleAddresses(
	ctx context.Context, q core.Queryer, writer model.Actor, issue *string, targets []string,
) (RoleAddresses, error) {
	var asked, tokens, issues, roles []string
	for _, target := range targets {
		if token, key, role, named := legionRoleOf(target, issue); named {
			asked, tokens = append(asked, target), append(tokens, token)
			issues, roles = append(issues, key), append(roles, role)
		}
	}
	if len(asked) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select asked.target, asked.token, h.session, h.claim
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) asked (target, token, issue_key, role)
		join issue_role_session_holders h on h.issue_key = asked.issue_key and (h.role = asked.role or h.claim = asked.token)
		where asked.target = 'role:' || asked.token or exists (
			select from issue_role_session_holders w where w.issue_key = asked.issue_key and w.session = $5
		)
		order by h.claim = asked.token desc, h.works_step desc, h.recorded_at desc, h.session collate "C" desc
	`, asked, tokens, issues, roles, core.SessionOf(writer))
	if err != nil {
		return nil, fmt.Errorf("read who holds the roles that a post names: %w", err)
	}
	type holder struct{ target, token, session, claim string }
	holders, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holder, error) {
		var read holder
		return read, row.Scan(&read.target, &read.token, &read.session, &read.claim)
	})
	if err != nil {
		return nil, fmt.Errorf("read who holds the roles that a post names: %w", err)
	}
	sessions := make([]string, len(holders))
	for index, held := range holders {
		sessions[index] = held.session
	}
	hidden, err := s.SessionHidden(ctx, q, sessions)
	if err != nil {
		return nil, fmt.Errorf("read which role holders the writer of a post sees: %w", err)
	}
	addresses := RoleAddresses{}
	for _, held := range holders {
		if _, decided := addresses[held.target]; decided || held.claim != held.token && hidden(held.session) {
			continue
		}
		addresses[held.target] = "role:" + cmp.Or(held.claim, held.token)
	}
	return addresses, nil
}
