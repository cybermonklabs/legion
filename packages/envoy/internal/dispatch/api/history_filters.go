package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// myHistoryQuery is the v1 answer and direct-review query. It is separate from
// myAnswersQuery: the person's nodes read still takes only a page.
type myHistoryQuery struct {
	// Limit is the page size, 1 to 200, default 50.
	Limit int `query:"limit"`
	// Offset is where the page starts.
	Offset int `query:"offset"`
	// Project is a repeatable project key; any named project matches.
	Project []string `query:"project"`
	// Root is an issue key; that issue and its descendants match, including their documents.
	Root string `query:"root"`
	// ThroughToken is yes for an agent act, no for the person directly, or a recorded token name.
	ThroughToken string `query:"through_token"`
	// Since is an inclusive RFC 3339 lower bound on the recorded write's time.
	Since string `query:"since"`
	// Until is an inclusive RFC 3339 upper bound on the recorded write's time.
	Until string `query:"until"`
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

// historyWhere binds values, never SQL supplied by a caller. The expressions are
// the columns of the two history statements; filtering precedes counting/paging.
func (filters historyFilters) where(args *[]any, project, issue, act, at string) string {
	var predicates []string
	bind := func(value any) string { *args = append(*args, value); return fmt.Sprintf("$%d", len(*args)) }
	if len(filters.projects) != 0 {
		predicates = append(predicates, project+" = any("+bind(filters.projects)+"::text[])")
	}
	if filters.root != "" {
		predicates = append(predicates, issue+` in (with recursive subtree as (
   select key from issues where key = `+bind(filters.root)+`
   union select child.key from issues child join subtree parent on child.parent_key = parent.key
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
	// Postgres stores microseconds. Round an inclusive lower bound up and an
	// upper bound down, rather than let the driver truncate a lower bound.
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

// historyRoot reads the authoritative parent links, not Legion's eventual facts.
// It is a select-list expression: only rows of the returned page need this walk.
// The walk reads issues under the request's row security, so it reads no issue the
// viewer does not see, and the root is the ancestor whose parent is none or one the
// viewer does not see: the root as it would be if that issue did not exist, as every
// field that names an issue reads (issue_sight.go). With every issue in sight that is
// the ancestor with no parent.
func historyRoot(issue string) string {
	return `(with recursive ancestors as (
  select key, parent_key from issues where key = ` + issue + `
  union select parent.key, parent.parent_key from issues parent join ancestors child on parent.key = child.parent_key
 ) select reached.key from ancestors reached
   where reached.parent_key is null or not exists (select from ancestors seen where seen.key = reached.parent_key))`
}
