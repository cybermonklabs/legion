package core

import (
	"context"
	"errors"
	"fmt"

	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/legion"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// would put an issue deeper is refused (RefuseParentTooDeep), so it bounds every recursive issue
const ParentDepthCap = refs.IssueDepthCap

var ParentDepthCapSQL = strconv.Itoa(ParentDepthCap)

var LegionManagedStatusSQL = legionWalkSQL(`select i.key, i.parent_key, i.labels, i.project_key, 0 as depth from issues i where i.key = $1`)

var LegionManagedStatusOfRowSQL = legionWalkSQL(`select null::text as key, $1::text as parent_key, $2::text[] as labels, $3::text as project_key, 0 as depth`)

func IssueChainSQL(start string) string {
	return `chain as (
		select s.key, s.parent_key, s.labels collate "C" as labels, s.project_key, s.depth from (
			` + start + `
		) s
		union
		select p.key, p.parent_key, p.labels collate "C", c.project_key, c.depth + 1
		from issues p join chain c on p.key = c.parent_key and p.project_key = c.project_key
		where c.depth < ` + ParentDepthCapSQL + `
	)`
}

func legionWalkSQL(start string) string {
	return `with recursive ` + IssueChainSQL(start) + ` select ` + legionOnChainSQL
}

const legionOnChainSQL = `exists (
		select 1 from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
	)`

func LegionManagedStatus(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	return LegionManagedStatusBy(ctx, tx, LegionManagedStatusSQL, key)
}

func LegionManagedStatusBy(ctx context.Context, tx pgx.Tx, walk, key string) (bool, error) {
	var managed bool
	if err := tx.QueryRow(ctx, walk, key).Scan(&managed); err != nil {
		return false, fmt.Errorf("resolve whether Legion manages the status of %s: %w", key, err)
	}
	return managed, nil
}

type dependencyKey struct {
	Key, project string `json:"-" dispatch:"private"`
	private      bool
}

// DependencySight says of an issue that ReadDependencyKeys read whether the request's viewer sees it and
// caller covers it. A request that holds no viewer gets an error.
func DependencySight(ctx context.Context, caller ProjectTie) (func(named dependencyKey) bool, error) {
	if _, held := ViewerFrom(ctx); !held {
		return nil, errors.New("api: issues were looked up by key on a request that holds no viewer")
	}
	seen, credential := ReferenceSeen(ctx), ListedCredential(ctx, caller)
	return func(named dependencyKey) bool {
		return seen(named.project) &&
			(!caller.Tied() || named.project != "" && access.CredentialCovers(credential, named.project, named.private))
	}, nil
}

func ReadDependencyKeys(ctx context.Context, q Queryer, keys []string) ([]dependencyKey, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, `
		select named.key, coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from unnest($1::text[]) with ordinality as named(key, position)
		left join issues i on i.key = named.key
		left join projects p on p.key = i.project_key
		order by named.position
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the parent and the targets: %w", err)
	}
	named, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dependencyKey, error) {
		var target dependencyKey
		return target, row.Scan(&target.Key, &target.project, &target.private)
	})
	if err != nil {
		return nil, fmt.Errorf("read the projects of the parent and the targets: %w", err)
	}
	return named, nil
}

func VisibleBlockers(ctx context.Context, q Queryer, caller ProjectTie, keys []string) ([]string, error) {
	viewer, held := ViewerFrom(ctx)
	if len(keys) == 0 || held && access.SeesEveryRow(viewer) {
		return keys, nil
	}
	visible, err := IssuesVisibleTo(ctx, q, caller, keys)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !visible[key] }), nil
}

func ParentSeen(ctx context.Context, parent *string) bool {
	return parent == nil || IssueKeySeen(ctx)(*parent)
}

// IssuesVisibleTo says of each issue that keys names whether it exists, the caller of the request sees it and
// their token reaches it. A write whose body names issues calls it with its own transaction as q, and with the
// caller that Server.CallerProject answers. What the caller sees was read earlier in the request: where nobody
// has read it, as on a route of SightOwn or SightDeployment, IssuesVisibleTo returns an error.
func IssuesVisibleTo(ctx context.Context, q Queryer, caller ProjectTie, keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	sees, err := DependencySight(ctx, caller)
	if err != nil {
		return nil, err
	}
	named, err := ReadDependencyKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	visible := make(map[string]bool, len(named))
	for _, issue := range named {
		visible[issue.Key] = issue.project != "" && sees(issue)
	}
	return visible, nil
}

const ParentNotFoundText = "parent issue %s not found"

type ForeignChildOpen struct {
	Key     string `json:"key"`
	Project string `json:"project"`
	Status  string `json:"status" closedset:"issue_status"`
	Private bool   `json:"-" dispatch:"private"`
}

// /api/v2/issues/{key} answer an acceptance write that RefuseOpenForeignChildren refuses, naming
type ForeignChildOpenError struct {
	Code   string             `json:"code"`
	Error  string             `json:"error"`
	Issues []ForeignChildOpen `json:"issues"`
}

// OpenForeignChildrenError is RefuseOpenForeignChildren's refusal, which the route answers with
type OpenForeignChildrenError struct {
	Issue    string             `json:"-" dispatch:"private"`
	Children []ForeignChildOpen `json:"-" dispatch:"private"`
}

func (e OpenForeignChildrenError) Error() string {
	named := ""
	if len(e.Children) > 0 {
		children := make([]string, len(e.Children))
		for index, child := range e.Children {
			children[index] = fmt.Sprintf("%s (%s, %s)", child.Key, child.Project, child.Status)
		}
		named = ": " + strings.Join(children, ", ")
	}
	return fmt.Sprintf("%s has an open child of another project%s; it is accepted only once each is done or in icebox, and closed only once each is done",
		e.Issue, named)
}

func (e OpenForeignChildrenError) body(name string) ForeignChildOpenError {
	return ForeignChildOpenError{Code: name, Error: e.Error(), Issues: e.Children}
}

type IssueNeedsChange struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

func (change IssueNeedsChange) Moved() bool {
	return len(change.Added) > 0 || len(change.Removed) > 0
}

func RemoveBlockers(ctx context.Context, tx pgx.Tx, issue string, removed []string) error {
	if len(removed) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		delete from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = any($2::text[])
	`, issue, removed)
	return err
}

func StringPointersEqual(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
