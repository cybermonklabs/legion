package core

import (
	"context"

	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func PersonOrStatusRepair(writer IssueWriter) bool {
	return writer.Credential.IsPerson() || writer.Actor.SameAs(ParentStatusRuleActor)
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

// treeReachSQL walks from the issue of start to the last issue above it in its Legion tree: reach.depth
// is how far above start that issue is, and reach has no row where no issue of the walk carries the
// Legion label. field is the placeholder that holds legion.FieldTree.
func treeReachSQL(start, field string) string {
	return IssueChainSQL(start) + `, reported as (
	select c.depth, c.key, case when jsonb_typeof(r.value) = 'string' then r.value #>> '{}' end as tree
	from chain c left join legion_current r on r.project = c.project_key and r.issue_key = c.key and r.field = ` + field + `
), own as (
	select tree from reported where tree is not null order by depth limit 1
), root as (
	select max(c.depth) as depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
), tree_root as (
	select min(r.depth) as depth from reported r left join own on true where r.tree = r.key or r.key = own.tree
), effective as (
	select r.depth, (select coalesce(t.tree, t.key) from reported t, own
		where t.depth >= r.depth and (t.tree is not null or t.key = own.tree) order by t.depth limit 1) as tree
	from reported r
), other_tree as (
	select min(a.depth) as depth from effective a, own where a.tree is distinct from own.tree
), reach as (
	select least(root.depth, coalesce((select depth from tree_root), root.depth),
		coalesce((select depth from other_tree) - 1, root.depth)) as depth
	from root where root.depth is not null
)`
}

var treeCloseBoundsSQL = `with recursive ` + treeReachSQL(`
	select i.key, $2::text as parent_key, i.labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`, `$5`) + `, architects as (
	select c.depth, h.session
	from chain c join issue_role_session_holders h on h.issue_key = c.key
	where h.role = $4 and h.daemon_proven
), managing as (
	select a.depth, a.session from architects a, reach where a.depth between 1 and reach.depth
)
select exists (select 1 from managing m where m.session = $3 and m.depth = (select min(depth) from managing))
		and not exists (select 1 from architects a where a.depth = 0 and a.session <> $3),
	exists (select 1 from reported r left join own on true where r.depth = 0 and (r.tree = r.key or r.key = own.tree))
		or exists (select 1 from effective p, own where p.depth = 1 and p.tree is distinct from own.tree)`

var treeArchitectsSQL = `with recursive ` + treeReachSQL(`
	select i.key, i.parent_key, i.labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`, `$3`) + `
select key, session from (
	select distinct on (c.depth) c.depth, c.key, h.session, h.daemon_proven
	from chain c join issue_role_session_holders h on h.issue_key = c.key and h.role = $2
	where c.depth <= coalesce((select depth from reach), 0)
	order by c.depth, h.works_step desc, h.recorded_at desc, h.session collate "C" desc
) newest
where daemon_proven order by depth`

// TreeArchitect is the session that the Legion daemon records as the current architect of Issue.
type TreeArchitect struct {
	Issue   string `json:"-" dispatch:"private"`
	Session string `json:"-" dispatch:"private"`
}

// ReadTreeArchitects reads the current architect of issue and of each issue above it in its Legion
// tree, the nearest first. An issue whose newest architect the daemon has not proven has none, and an
// older proven session of that issue does not stand for it. The walk ends where a reasoned close of a
// child ends (treeReachSQL).
func ReadTreeArchitects(ctx context.Context, q Queryer, issue string) ([]TreeArchitect, error) {
	rows, err := q.Query(ctx, treeArchitectsSQL, issue, SpecWriterArchitectRole, legion.FieldTree)
	if err != nil {
		return nil, fmt.Errorf("read the architects of %s and above it: %w", issue, err)
	}
	architects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TreeArchitect, error) {
		var architect TreeArchitect
		err := row.Scan(&architect.Issue, &architect.Session)
		return architect, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the architects of %s and above it: %w", issue, err)
	}
	return architects, nil
}

// NearestTaskArchitect reads the current proven architect of issue or, where issue has none, of the
// nearest issue above it in its Legion tree that has one. holderIssue is the issue that session
// leads. Both are empty where no issue of the walk has a proven architect.
func NearestTaskArchitect(ctx context.Context, q Queryer, issue string) (session, holderIssue string, err error) {
	architects, err := ReadTreeArchitects(ctx, q, issue)
	if err != nil || len(architects) == 0 {
		return "", "", err
	}
	return architects[0].Session, architects[0].Issue, nil
}

type treeCloseBounds struct {
	nearest, parentOutside bool
}

func readTreeCloseBounds(ctx context.Context, q Queryer, key string, parent *string, session string) (treeCloseBounds, error) {
	var bounds treeCloseBounds
	if err := q.QueryRow(ctx, treeCloseBoundsSQL, key, parent, session, SpecWriterArchitectRole, legion.FieldTree).
		Scan(&bounds.nearest, &bounds.parentOutside); err != nil {
		return treeCloseBounds{}, fmt.Errorf("read the Legion tree that bounds a reasoned close of %s: %w", key, err)
	}
	return bounds, nil
}

func authorizeVerifiedClose(ctx context.Context, q Queryer, writer IssueWriter, key, project string) error {
	refuse := func() error {
		return Errorf(apicode.CloseCallerForbidden, "a close of %s on Dispatch's verified basis requires a person, the project's proven daemon, or the current proven "+
			"architect session of %s or of an issue above it in its Legion tree", key, key)
	}
	if !provesManagingCloseSession(writer, project) {
		return refuse()
	}
	architects, err := ReadTreeArchitects(ctx, q, key)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(architects, func(architect TreeArchitect) bool { return architect.Session == writer.Actor.ID }) {
		return nil
	}
	return refuse()
}

func authorizeManagingParentClose(ctx context.Context, q Queryer, writer IssueWriter, key, project string, parent *string) error {
	refuse := func() error {
		return Errorf(apicode.CloseCallerForbidden, "closing %s with a reason on behalf of its parent requires the current managing parent's proven architect session. "+
			"It also takes the proven architect of the nearest issue above %s in its Legion tree that has one, when %s has no other proven architect. "+
			"Its tree, and each ancestor's, is the one the Legion daemon reports for it or, where it reports none, for its nearest ancestor that reports one. "+
			"The walk stops at the Legion-labelled root, at an issue that reports itself as its tree's root, at an ancestor whose key is %s's tree, "+
			"and before an ancestor whose tree differs from %s's. "+
			"An ancestor whose key is %s's tree counts as reporting that tree. While %s's tree is known, an ancestor whose tree is unknown, as neither it nor any issue above it reports one, "+
			"counts as another tree: it stops the walk, and as the parent it bars the parent's architect. While %s's own tree is unknown, no tree stops the walk. "+
			"The parent's architect may not cancel an issue that reports itself as a tree root, an issue whose key is its own tree, "+
			"or one whose tree differs from the parent's", key, key, key, key, key, key, key, key)
	}
	if parent == nil || !provesManagingCloseSession(writer, project) {
		return refuse()
	}
	scope, err := ReadChildStatusScope(ctx, q, key, parent, nil, writer.Actor.ID, closeGuardProvenSessions)
	if err != nil {
		return err
	}
	bounds, err := readTreeCloseBounds(ctx, q, key, parent, writer.Actor.ID)
	if err != nil {
		return err
	}
	if (scope.provenParent && !bounds.parentOutside) || bounds.nearest {
		return nil
	}
	return refuse()
}
