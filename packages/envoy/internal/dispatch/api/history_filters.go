package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	projects         []string
	root, token      string
	session, tokenID *string
	since, until     *time.Time
}

func parseHistoryFilters(r *http.Request) (historyFilters, error) {
	query := r.URL.Query()
	filters := historyFilters{projects: query["project"], root: query.Get("root"), token: query.Get("through_token")}
	for _, project := range filters.projects {
		if strings.TrimSpace(project) == "" {
			return filters, core.Errorf(apicode.InvalidQuery, "project must name a project key")
		}
	}
	for _, bound := range []struct {
		name   string
		target **time.Time
	}{{"since", &filters.since}, {"until", &filters.until}} {
		if value, present := query[bound.name]; present {
			if len(value) != 1 {
				return filters, core.Errorf(apicode.InvalidQuery, "%s must be one RFC 3339 timestamp", bound.name)
			}
			at, err := time.Parse(time.RFC3339Nano, value[0])
			if err != nil {
				return filters, core.Errorf(apicode.InvalidQuery, "%s must be an RFC 3339 timestamp", bound.name)
			}
			*bound.target = &at
		}
	}
	if filters.since != nil && filters.until != nil && filters.since.After(*filters.until) {
		return filters, core.Errorf(apicode.InvalidQuery, "since must not be after until")
	}
	return filters, nil
}

type historyColumns struct {
	project, issue, actRecorded, tokenName, at string
	act                                        string
}

func (filters historyFilters) where(args *[]any, columns historyColumns) string {
	var predicates []string
	bind := func(value any) string { *args = append(*args, value); return fmt.Sprintf("$%d", len(*args)) }
	if len(filters.projects) != 0 {
		predicates = append(predicates, columns.project+" = any("+bind(filters.projects)+"::text[])")
	}
	if filters.root != "" {
		predicates = append(predicates, columns.issue+` in (with recursive subtree as (
   select key from issues where key = `+bind(filters.root)+`
   union select child.key from issues child join subtree parent on child.parent_key = parent.key
  ) select key from subtree)`)
	}
	switch filters.token {
	case "":
	case "yes":
		predicates = append(predicates, columns.actRecorded)
	case "no":
		predicates = append(predicates, "not ("+columns.actRecorded+")")
	default:
		predicates = append(predicates, columns.tokenName+" = "+bind(filters.token))
	}
	if filters.session != nil {
		predicates = append(predicates, columns.act+"->>'session' = "+bind(*filters.session))
	}
	if filters.tokenID != nil {
		predicates = append(predicates, columns.act+"->>'token_id' = "+bind(*filters.tokenID))
	}
	if filters.since != nil {
		lower := filters.since.Truncate(time.Microsecond)
		if lower.Before(*filters.since) {
			lower = lower.Add(time.Microsecond)
		}
		predicates = append(predicates, columns.at+" >= "+bind(lower))
	}
	if filters.until != nil {
		predicates = append(predicates, columns.at+" <= "+bind(filters.until.Truncate(time.Microsecond)))
	}
	if len(predicates) == 0 {
		return ""
	}
	return " and " + strings.Join(predicates, " and ")
}

func historyRoot(issue string) string {
	return `(with recursive ancestors as (
  select key, parent_key from issues where key = ` + issue + `
  union select parent.key, parent.parent_key from issues parent join ancestors child on parent.key = child.parent_key
 ) select key from ancestors where parent_key is null)`
}
