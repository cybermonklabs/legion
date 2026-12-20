package api

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// readShape is the form a request to a route that reads in more than one form was read in, which
// the request's access line names as read_shape (accesslog.NoteReadShape). The line holds the
// path and never the query, so without it a reader of the log - the load run's report and the
// production check of dispatch://INFRA-7290 (its plan's decisions P5 and P10) - could not judge
// the forms of one path apart: the Legion daemon's boot read, GET
// /api/v2/issues/{key}?exclude=artifacts, from the reads of that path that load every document of
// the issue beside its row.
//
// A route builds it from its query as the route parsed it, never from the query's text, so no
// text a caller typed reaches the log. One rule spells every shape:
//
//   - each member is name=value, its name the query key, and the members are joined by `;` in the
//     byte order of their names;
//   - a list of an enum's members (include=, exclude=) is its values sorted, each once, joined by
//     `,`: include=children,progress for include=progress,children as for include=children,progress;
//   - a flag that changes what the route reads is name=true (blocks=true, download=true);
//   - a filter is name=set where the request gives it (issue=set, slug=set, unlinked=set), never
//     its value;
//   - a list's page size is limit=<n>, the size its declaration's bounds read, the default where
//     the request names none;
//   - a read at a cut, from as_of or from the cut a read-only token carries, is as_of=set, never
//     the cut (noteReadShape, which every route of kind asOfAnswers reaches through serveAtCut);
//   - a member at its zero value - a flag that is false, an empty list, a filter left out - is
//     left out, and a request with no member left notes nothing, so its line carries no
//     read_shape.
//
// So lines read read_shape="exclude=artifacts", read_shape="exclude=artifacts;include=children"
// and read_shape="include=text;issue=set;limit=20;slug=set": the log's text handler quotes every
// value that holds `=`.
type readShape struct {
	members []readShapeMember
}

// readShapeMember is one member of a readShape: its name, a query key, and its value as
// readShape's rule spells it.
type readShapeMember struct {
	name, value string
}

// list adds the members of an enum list, sorted and each once, where it holds any.
func (shape *readShape) list(name string, values []string) {
	if len(values) == 0 {
		return
	}
	sorted := slices.Compact(slices.Sorted(slices.Values(values)))
	shape.members = append(shape.members, readShapeMember{name, strings.Join(sorted, ",")})
}

// flag adds name=true where the flag name is on.
func (shape *readShape) flag(name string, on bool) {
	if on {
		shape.members = append(shape.members, readShapeMember{name, "true"})
	}
}

// given adds name=set where the request gives the filter name.
func (shape *readShape) given(name string, given bool) {
	if given {
		shape.members = append(shape.members, readShapeMember{name, "set"})
	}
}

// page adds a list's page size.
func (shape *readShape) page(query pageQuery) {
	shape.members = append(shape.members, readShapeMember{"limit", strconv.Itoa(query.Limit)})
}

// noteReadShape names shape on the access line of the request ctx serves, with as_of=set where
// the request reads at a cut (asof.CutFrom), spelled by readShape's rule; a shape with no member
// notes nothing. A route notes its shape once it has parsed its query and before it reads, so a
// read that then fails, or whose client closes it, still names its form. A later noting replaces
// an earlier one: the shape a handler notes replaces the as_of=set alone that serveAtCut noted
// before the handler ran, and holds as_of=set itself.
func noteReadShape(ctx context.Context, shape readShape) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		shape.members = append(shape.members, readShapeMember{asOfParameter, "set"})
	}
	if len(shape.members) == 0 {
		return
	}
	slices.SortFunc(shape.members, func(left, right readShapeMember) int { return strings.Compare(left.name, right.name) })
	var text strings.Builder
	for index, member := range shape.members {
		if index > 0 {
			text.WriteByte(';')
		}
		text.WriteString(member.name)
		text.WriteByte('=')
		text.WriteString(member.value)
	}
	accesslog.NoteReadShape(ctx, text.String())
}
