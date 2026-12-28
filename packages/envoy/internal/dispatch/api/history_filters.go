package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type myHistoryQuery struct {
	Limit        int      `query:"limit"`
	Offset       int      `query:"offset"`
	Project      []string `query:"project"`
	Root         string   `query:"root"`
	ThroughToken string   `query:"through_token"`
	Since        string   `query:"since"`
	Until        string   `query:"until"`
}

type historyFilters struct {
	projects     []string
	root, token  string
	since, until *time.Time
}

func parseHistoryFilters(r *http.Request) (historyFilters, error) {
	query := r.URL.Query()
	filters := historyFilters{projects: query["project"], root: query.Get("root"), token: query.Get("through_token")}
	for _, project := range filters.projects {
		if strings.TrimSpace(project) == "" {
			return filters, errorf(apicode.InvalidQuery, "project must name a project key")
		}
	}
	for _, bound := range []struct {
		name   string
		target **time.Time
	}{{"since", &filters.since}, {"until", &filters.until}} {
		if value, present := query[bound.name]; present {
			if len(value) != 1 {
				return filters, errorf(apicode.InvalidQuery, "%s must be one RFC 3339 timestamp", bound.name)
			}
			at, err := time.Parse(time.RFC3339Nano, value[0])
			if err != nil {
				return filters, errorf(apicode.InvalidQuery, "%s must be an RFC 3339 timestamp", bound.name)
			}
			*bound.target = &at
		}
	}
	if filters.since != nil && filters.until != nil && filters.since.After(*filters.until) {
		return filters, errorf(apicode.InvalidQuery, "since must not be after until")
	}
	return filters, nil
}

// where is the history reads' filters, for the viewer bound at viewer: root= descends only
// through issues the viewer sees, so an issue under one it may not see is no descendant of it, as
// historyRoot reads a parent it may not see as none.
func (filters historyFilters) where(args *[]any, project, issue, act, at, viewer string) string {
	var predicates []string
	bind := func(value any) string { *args = append(*args, value); return fmt.Sprintf("$%d", len(*args)) }
	if len(filters.projects) != 0 {
		predicates = append(predicates, project+" = any("+bind(filters.projects)+"::text[])")
	}
	if filters.root != "" {
		predicates = append(predicates, issue+` in (with recursive subtree as (
   select seen_root.key from issues seen_root where seen_root.key = `+bind(filters.root)+` and `+access.ProjectClause("seen_root.project_key", viewer)+`
   union select child.key from issues child join subtree parent on child.parent_key = parent.key
    where `+access.ProjectClause("child.project_key", viewer)+`
  ) select key from subtree)`)
	}
	switch filters.token {
	case "":
	case "yes":
		predicates = append(predicates, "coalesce("+act+", 'null'::jsonb) <> 'null'::jsonb")
	case "no":
		predicates = append(predicates, "coalesce("+act+", 'null'::jsonb) = 'null'::jsonb")
	default:
		predicates = append(predicates, act+"->>'token_name' = "+bind(filters.token))
	}
	if filters.since != nil {
		lower := filters.since.Truncate(time.Microsecond)
		if lower.Before(*filters.since) {
			lower = lower.Add(time.Microsecond)
		}
		predicates = append(predicates, at+" >= "+bind(lower))
	}
	if filters.until != nil {
		predicates = append(predicates, at+" <= "+bind(filters.until.Truncate(time.Microsecond)))
	}
	if len(predicates) == 0 {
		return ""
	}
	return " and " + strings.Join(predicates, " and ")
}

// historyViewer binds the viewer of a person's history reads: the visibility argument resolved,
// in the read's own snapshot, from the request's credential bound at parameter
// (access.ResolveArgumentSQL); inboxViewer reads it.
func historyViewer(parameter string) string {
	return `ask_visibility as materialized (select ` + access.ResolveArgumentSQL(parameter) + ` as arg)`
}

// historyRoot is the root of issue's tree as the viewer bound at viewer reads it: the walk climbs
// only to parents the viewer sees, so a parent it may not see reads as no parent, as roots=true
// reads it on GET /api/v2/issues, and the root is the top of the chain the viewer sees. An issue
// the viewer may not see, and a loop of parents, have no root.
func historyRoot(issue, viewer string) string {
	return `(with recursive ancestors as (
  select seen_issue.key, seen_issue.parent_key from issues seen_issue
   where seen_issue.key = ` + issue + ` and ` + access.ProjectClause("seen_issue.project_key", viewer) + `
  union select parent.key, parent.parent_key from issues parent join ancestors child on parent.key = child.parent_key
   where ` + access.ProjectClause("parent.project_key", viewer) + `
 ) select key from ancestors where parent_key is null or parent_key not in (select key from ancestors))`
}
