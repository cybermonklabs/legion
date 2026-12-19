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

// historyV2Query is the decoded selection shared by caller answers and reviews.
type historyV2Query struct {
	pageQuery
	Project      []string   `query:"project"`
	Root         string     `query:"root"`
	ThroughToken *bool      `query:"through_token"`
	TokenName    *string    `query:"token_name"`
	From         *time.Time `query:"from"`
	To           *time.Time `query:"to"`
}

const historyV2Description = "project is repeatable and matches any named project, including standalone project documents. " +
	"No project is selected by default. root selects an issue and every descendant, including their documents. " +
	"The returned root is the root of the whole issue tree, even when the filter starts at an intermediate issue. " +
	"A standalone project document has no issue-tree root. Unknown projects, roots and token names match no rows. " +
	"through_token=true selects a recorded act, and false selects no recorded act. " +
	"token_name independently matches the exact recorded token name, including a token named true or false. " +
	"from and to are RFC 3339 bounds on the recorded write time, inclusive below and exclusive above. " +
	"Nanosecond bounds preserve the requested interval over stored microsecond instants. " +
	"A malformed or repeated bound, or from after to, is 400 INVALID_QUERY. Equal bounds select no rows. " +
	"All filters combine before counting and paging. The response is {items, total, limit, offset}, " +
	"with an exact filtered total even beyond the end. limit is 1 to 200, default 50, and offset is non-negative."

type historyFilters struct {
	projects     []string
	root         string
	throughToken *bool
	tokenName    *string
	since, until *time.Time
	before       *time.Time
}

func (query historyV2Query) filters() (historyFilters, error) {
	filters := historyFilters{
		projects: query.Project, root: query.Root, throughToken: query.ThroughToken,
		tokenName: query.TokenName, since: query.From, before: query.To,
	}
	if query.From != nil && query.To != nil && query.From.After(*query.To) {
		return filters, errorf(apicode.InvalidQuery, "from must not be after to")
	}
	return filters, filters.validateProjects()
}

func (filters historyFilters) validateProjects() error {
	for _, project := range filters.projects {
		if strings.TrimSpace(project) == "" {
			return errorf(apicode.InvalidQuery, "project must name a project key")
		}
	}
	return nil
}

func parseHistoryFilters(r *http.Request) (historyFilters, error) {
	query := r.URL.Query()
	filters := historyFilters{projects: query["project"], root: query.Get("root")}
	switch token := query.Get("through_token"); token {
	case "":
	case "yes", "no":
		through := token == "yes"
		filters.throughToken = &through
	default:
		filters.tokenName = &token
	}
	if err := filters.validateProjects(); err != nil {
		return filters, err
	}
	for _, bound := range []struct {
		name   string
		target **time.Time
	}{{"since", &filters.since}, {"until", &filters.until}} {
		name := bound.name
		if value, present := query[name]; present {
			if len(value) != 1 {
				return filters, errorf(apicode.InvalidQuery, "%s must be one RFC 3339 timestamp", name)
			}
			at, err := time.Parse(time.RFC3339Nano, value[0])
			if err != nil {
				return filters, errorf(apicode.InvalidQuery, "%s must be an RFC 3339 timestamp", name)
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
	if filters.throughToken != nil {
		operator := " = "
		if *filters.throughToken {
			operator = " <> "
		}
		predicates = append(predicates, "coalesce("+act+", 'null'::jsonb)"+operator+"'null'::jsonb")
	}
	if filters.tokenName != nil {
		predicates = append(predicates, act+"->>'token_name' = "+bind(*filters.tokenName))
	}
	// Stored instants have microsecond precision. Inclusive lower and exclusive
	// upper bounds both use the ceiling, so pgx cannot truncate away an interval.
	if filters.since != nil {
		predicates = append(predicates, at+" >= "+bind(historyMicrosecondCeiling(*filters.since)))
	}
	if filters.until != nil {
		predicates = append(predicates, at+" <= "+bind(filters.until.Truncate(time.Microsecond)))
	}
	if filters.before != nil {
		predicates = append(predicates, at+" < "+bind(historyMicrosecondCeiling(*filters.before)))
	}
	if len(predicates) == 0 {
		return ""
	}
	return " and " + strings.Join(predicates, " and ")
}

func historyMicrosecondCeiling(at time.Time) time.Time {
	rounded := at.Truncate(time.Microsecond)
	if rounded.Before(at) {
		return rounded.Add(time.Microsecond)
	}
	return rounded
}

// historyRoot reads the authoritative parent links, not Legion's eventual facts.
// It is a select-list expression: only rows of the returned page need this walk.
func historyRoot(issue string) string {
	return `(with recursive ancestors as (
  select key, parent_key from issues where key = ` + issue + `
  union select parent.key, parent.parent_key from issues parent join ancestors child on parent.key = child.parent_key
 ) select key from ancestors where parent_key is null)`
}
