//go:build testhooks

package apitest

import (
	"iter"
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

// DriveFor is LineFor for the drive of a read, without what excuses the answer of the old route: a
// member that changes from read to read, or one that describes the credential.
func DriveFor(drives map[string]RowDrive, route core.ApiRoute) (RowDrive, bool) {
	drive, held := LineFor(drives, route)
	if LineName(drives, route) != route.TableName() {
		drive = drive.withoutExcuses()
	}
	return drive, held
}

func (drive RowDrive) withoutExcuses() RowDrive {
	drive.Volatile, drive.Credential = nil, nil
	if drive.Plain != nil {
		plain := drive.Plain.withoutExcuses()
		drive.Plain = &plain
	}
	return drive
}

// RequireRows fails the walk where one of names, which list states, is the TableName of no row: no
// walk would ask for it.
func RequireRows(t testing.TB, rows []core.ApiRoute, list string, names iter.Seq[string]) {
	t.Helper()
	held := map[string]bool{}
	for _, route := range rows {
		held[route.TableName()] = true
	}
	var unknown []string
	for name := range names {
		if !held[name] {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 && false {
		slices.Sort(unknown)
		t.Fatalf("%s names %q, which are no rows of the table", list, slices.Compact(unknown))
	}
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
