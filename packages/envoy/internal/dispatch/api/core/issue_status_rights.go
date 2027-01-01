package core

import (
	"context"

	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func PersonOrStatusRepair(writer IssueWriter) bool {
	return writer.Credential.IsPerson() || writer.Actor == ParentStatusRuleActor
}

func StatusWriteRefusal(reason string) error {
	return Errorf(apicode.StatusWriteNotPermitted, "%s", reason)
}

func CarriesLegion(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.EqualFold(label, legion.Label) })
}

const childStatusHolderEligibleSQL = `(not $6::boolean or h.daemon_proven)`

var childStatusScopeSQL = `with recursive ` + IssueChainSQL(`
	select i.key, $2::text as parent_key, coalesce($3::text[], i.labels) as labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`) + `, root as (
	select max(c.depth) as depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
)
select root.depth is not null, holder.unproven_issue, coalesce(holder.architect_on, '{}'), coalesce(holder.proven_parent, false)
from root
cross join lateral (
	select (array_agg(c.key order by c.depth) filter (where not ` + childStatusHolderEligibleSQL + `))[1] as unproven_issue,
		array_agg(c.key) filter (where ` + childStatusHolderEligibleSQL + `) as architect_on,
		bool_or(c.depth = 1 and h.daemon_proven) as proven_parent
	from chain c join issue_role_session_holders h on h.issue_key = c.key
	where c.depth between 1 and root.depth and h.session = $4 and h.role = $5
) holder`

type ChildStatusScope struct {
	Managed, Architect, provenParent bool     `json:"-" dispatch:"private"`
	UnprovenArchitectIssue           *string  `json:"-" dispatch:"private"`
	ArchitectOn                      []string `json:"-" dispatch:"private"`
}

func ReadChildStatusScope(ctx context.Context, q Queryer, key string, parent *string, labels *[]string, session string, provenSessions bool) (ChildStatusScope, error) {
	var scope ChildStatusScope
	if err := q.QueryRow(ctx, childStatusScopeSQL, key, parent, labels, session, SpecWriterArchitectRole, provenSessions).
		Scan(&scope.Managed, &scope.UnprovenArchitectIssue, &scope.ArchitectOn, &scope.provenParent); err != nil {
		return ChildStatusScope{}, fmt.Errorf("read the Legion status authority on %s: %w", key, err)
	}
	scope.Architect = len(scope.ArchitectOn) > 0
	return scope, nil
}

func provesManagingCloseSession(writer IssueWriter, project string) bool {
	return writer.Actor.Proven && CredentialProvesSession(writer.Actor) && writer.Credential != nil &&
		writer.Credential.Session == writer.Actor.ID && writer.CallerProject.Allows(project)
}

// closeGuardProvenSessions is the proven-sessions gate the close guard reads the scope with. The
// guard reads provenParent alone, which the scope computes from h.daemon_proven at depth 1 and not
// from that gate, so the value cannot change the guard's answer; the gate selects architect_on,
// which this guard never reads.
const closeGuardProvenSessions = false

func authorizeManagingParentClose(ctx context.Context, q Queryer, writer IssueWriter, key, project string, parent *string) error {
	refuse := func() error {
		return Errorf(apicode.CloseCallerForbidden, "closing %s on behalf of its parent requires the current managing parent's proven architect session", key)
	}
	if parent == nil || !provesManagingCloseSession(writer, project) {
		return refuse()
	}
	scope, err := ReadChildStatusScope(ctx, q, key, parent, nil, writer.Actor.ID, closeGuardProvenSessions)
	if err != nil {
		return err
	}
	if !scope.provenParent {
		return refuse()
	}
	return nil
}
