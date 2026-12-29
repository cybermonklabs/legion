package api

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

type readShape struct {
	members []readShapeMember
}

type readShapeMember struct {
	name, value string
}

func (shape *readShape) list(name string, values []string) {
	if len(values) == 0 {
		return
	}
	sorted := slices.Compact(slices.Sorted(slices.Values(values)))
	shape.members = append(shape.members, readShapeMember{name, strings.Join(sorted, ",")})
}

func (shape *readShape) flag(name string, on bool) {
	if on {
		shape.members = append(shape.members, readShapeMember{name, "true"})
	}
}

func (shape *readShape) given(name string, given bool) {
	if given {
		shape.members = append(shape.members, readShapeMember{name, "set"})
	}
}

func (shape *readShape) page(query pageQuery) {
	shape.members = append(shape.members, readShapeMember{"limit", strconv.Itoa(query.Limit)})
}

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
