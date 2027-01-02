package conversationkit

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

// NamesLegionRole says whether target has the form of the address that a writer makes from the name of a role.
func NamesLegionRole(target string) bool {
	_, _, _, named := legionRoleOf(target)
	return named
}

func legionRoleOf(target string) (token, issue, role string, named bool) {
	token, routed := strings.CutPrefix(target, "role:")
	project, issue, role, cut := legionclaim.CutClaimToken(token)
	named = routed && cut && project == strings.ToLower(core.LegionProjectOf(issue))
	return token, issue, role, named
}

// ReadRoleAddresses reads the addresses of those targets that name a Legion role. A holder that claims the
// role's own name keeps its posts. Of the others it takes the one that legionkit.RoleHolderFoldWins picks, among
// those that the caller of ctx sees.
func (s *Server) ReadRoleAddresses(ctx context.Context, q core.Queryer, targets []string) (RoleAddresses, error) {
	var tokens, issues, roles []string
	for _, target := range targets {
		if token, issue, role, named := legionRoleOf(target); named {
			tokens, issues, roles = append(tokens, token), append(issues, issue), append(roles, role)
		}
	}
	if len(tokens) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select asked.token, h.session, h.claim
		from unnest($1::text[], $2::text[], $3::text[]) asked (token, issue_key, role)
		join issue_role_session_holders h on h.issue_key = asked.issue_key and (h.role = asked.role or h.claim = asked.token)
		order by h.claim = asked.token desc, h.works_step desc, h.recorded_at desc, h.session collate "C" desc
	`, tokens, issues, roles)
	if err != nil {
		return nil, fmt.Errorf("read who holds the roles that a post names: %w", err)
	}
	type holder struct{ token, session, claim string }
	holders, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holder, error) {
		var read holder
		return read, row.Scan(&read.token, &read.session, &read.claim)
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
		target := "role:" + held.token
		if _, decided := addresses[target]; decided || held.claim != held.token && hidden(held.session) {
			continue
		}
		addresses[target] = "role:" + cmp.Or(held.claim, held.token)
	}
	return addresses, nil
}
