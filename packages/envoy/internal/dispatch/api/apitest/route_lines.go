//go:build testhooks

package apitest

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// LineFor is the line of lines that says how to ask for route, where a text stands in its answer or
// who may call it: the one under its TableName. An entry that answers in another form than the old
// route of its name, and has no line of its own, takes the line of that route. What excuses an answer
// is looked up under the TableName alone, since an excuse of the old answer covers no other form.
func LineFor[Line any](lines map[string]Line, route core.ApiRoute) (Line, bool) {
	line, held := lines[LineName(lines, route)]
	return line, held
}

// LineName is the name under which LineFor looks for the line of route.
func LineName[Line any](lines map[string]Line, route core.ApiRoute) string {
	name := route.TableName()
	if _, held := lines[name]; !held && route.OtherForm {
		return route.Method + " " + route.Pattern
	}
	return name
}

// HoldOnce keeps value under name. It fails the walk where held has the name already, since a walk
// that keeps two rows under one name judges one of them.
func HoldOnce[Value any](t testing.TB, held map[string]Value, name string, value Value) {
	t.Helper()
	if _, twice := held[name]; twice {
		t.Fatalf("two rows come under the name %s, and the walk would judge one of them: name each by its TableName", name)
	}
	held[name] = value
}

// RightsRows are the rows of core.RoutesAndEntries without each entry that answers in another form
// than the old route of its name. They are for a check of who may call a route and what it reaches:
// the server does not start where such an entry differs from that route in one of these. A check that
// reads an answer, or the parameters of a read, takes core.RoutesAndEntries.
func RightsRows(routes []core.ApiRoute) []core.ApiRoute {
	return slices.DeleteFunc(core.RoutesAndEntries(routes), func(route core.ApiRoute) bool { return route.OtherForm })
}

// WithOtherForms is lines, of which a route may have several, and for each entry of rows that answers
// in another form than the old route of its name and has no line of its own the lines of that route
// again, under the entry's TableName. The function name gives where a line states its route.
func WithOtherForms[Line any](rows []core.ApiRoute, lines []Line, name func(*Line) *string) []Line {
	stated := map[string]bool{}
	for index := range lines {
		stated[*name(&lines[index])] = true
	}
	all := slices.Clone(lines)
	for _, route := range rows {
		if !route.OtherForm || stated[route.TableName()] {
			continue
		}
		for _, line := range lines {
			if at := name(&line); *at == route.Method+" "+route.Pattern {
				*at = route.TableName()
				all = append(all, line)
			}
		}
	}
	return all
}
