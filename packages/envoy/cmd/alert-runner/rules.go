package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
)

// storedRule is one row of events.alert_rules as the runner reads it, by column name.
type storedRule struct {
	Name     string   `json:"name"`
	Owner    string   `json:"owner"`
	Version  uint32   `json:"version"`
	Schedule string   `json:"schedule"`
	Query    string   `json:"query"`
	Route    string   `json:"route"`
	Sources  []string `json:"sources"`
}

// The route words a rule's route column takes; any other value is a fixed role token.
const (
	// routeTreeArchitect sends each item to the architect role of the item's tree, the role
	// legion-<project token>-<tree root>-architect. It is the column's default.
	routeTreeArchitect = "tree-architect"
	// routeShadow runs the rule and records its items, and sends nothing: a new rule runs so
	// until its replay validates it.
	routeShadow = "shadow"
	// routeProjectController names the controller of the row's project. This runner does not
	// serve it, and refuses such a rule at load rather than read the word as a role's token.
	routeProjectController = "project-controller"
)

// The columns a rule's query returns, read by name; a query may return others, which the runner
// ignores.
const (
	columnItem     = "item"
	columnIssueKey = "issue_key"
	columnDetail   = "detail"
	columnTreeRoot = "tree_root"
)

// routeKind is how a loaded rule's items reach a recipient.
type routeKind int

const (
	toTreeArchitect routeKind = iota
	toShadow
	toFixedRole
)

// rule is a stored rule the runner loaded: its schedule read as a duration and its route as the
// kind of recipient, with the fixed role's project and token for a fixed route.
type rule struct {
	storedRule
	every       time.Duration
	route       routeKind
	roleProject string
	role        string
}

// columns are the columns a rule's query must return for its route: every rule names an item, the
// issue it is about and the message's text, and a tree-architect rule the tree root it goes to.
func (r rule) columns() []string {
	columns := []string{columnItem, columnIssueKey, columnDetail}
	if r.route == toTreeArchitect {
		columns = append(columns, columnTreeRoot)
	}
	return columns
}

// parseRule reads stored as a rule the runner can run, or says why it refuses it. The refusals
// it gives here need nothing but the row; checkColumns gives the one that needs the query's
// columns.
func parseRule(stored storedRule) (rule, error) {
	if stored.Owner == "" || !strings.HasPrefix(stored.Name, stored.Owner+".") || len(stored.Name) == len(stored.Owner)+1 {
		return rule{}, fmt.Errorf("its name %q does not begin with its owner %q and a dot", stored.Name, stored.Owner)
	}
	if len(stored.Sources) == 0 && !broken(brokenAnySource) {
		return rule{}, fmt.Errorf("it names no source: each rule names the sources it reads in its sources column")
	}
	if slices.Contains(stored.Sources, "") {
		return rule{}, fmt.Errorf("one of its sources is empty")
	}
	every, err := time.ParseDuration(stored.Schedule)
	if err != nil || every <= 0 {
		return rule{}, fmt.Errorf("its schedule %q is not a positive Go duration such as 1h", stored.Schedule)
	}
	if strings.TrimSpace(stored.Query) == "" {
		return rule{}, fmt.Errorf("its query is empty")
	}
	loaded := rule{storedRule: stored, every: every}
	switch stored.Route {
	case "", routeTreeArchitect:
		loaded.route = toTreeArchitect
	case routeShadow:
		loaded.route = toShadow
		if broken(brokenShadowSends) {
			loaded.route = toTreeArchitect
		}
	case routeProjectController:
		return rule{}, fmt.Errorf("its route %s is not served by this runner", routeProjectController)
	default:
		project, name, _ := contracts.CanonicalRole(stored.Route)
		if !roles.Valid(name) {
			return rule{}, fmt.Errorf("its route %q is neither %s, %s nor a role token (%s)", stored.Route, routeTreeArchitect, routeShadow, roles.PatternString)
		}
		loaded.route, loaded.roleProject, loaded.role = toFixedRole, project, name
		if broken(brokenFixedToArchitect) {
			loaded.route = toTreeArchitect
		}
	}
	return loaded, nil
}

// checkColumns refuses a rule whose query does not return a column its route reads, naming each
// such column; returned lists the query's columns.
func (r rule) checkColumns(returned []string) error {
	if broken(brokenAnyColumns) {
		return nil
	}
	var missing []string
	for _, column := range r.columns() {
		if !slices.Contains(returned, column) {
			missing = append(missing, column)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("its query returns no %s column, which its route reads (it returns %s)", strings.Join(missing, ", no "), strings.Join(returned, ", "))
	}
	return nil
}
