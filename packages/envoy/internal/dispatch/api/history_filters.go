package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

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

// historyRoot is the top of an issue's climb. For a reader who may not see every issue it is the
// last issue of the climb that the reader sees, since an empty root would show a hidden parent.
func historyRoot(issue string, hidesRows bool) string {
	top := `select key from ancestors where parent_key is null`
	if hidesRows {
		top = `select top.key from ancestors top where not exists (select 1 from ancestors above where above.key = top.parent_key)`
	}
	return `(with recursive ancestors as (
  select named.key, named.parent_key from (select ` + issue + ` as key offset 0) asked
   cross join lateral (select i.key, i.parent_key from issues i where i.key = asked.key limit 1) named
  union select parent.key, parent.parent_key from ancestors child
   cross join lateral (select i.key, i.parent_key from issues i where i.key = child.parent_key limit 1) parent
 ) ` + top + `)`
}
