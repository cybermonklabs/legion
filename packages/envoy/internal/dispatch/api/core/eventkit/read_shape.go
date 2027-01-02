package eventkit

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type ReadShape struct {
	Members []ReadShapeMember `json:"-" dispatch:"private"`
}

type ReadShapeMember struct {
	Name, Value string `json:"-" dispatch:"private"`
}

func (shape *ReadShape) List(name string, values []string) {
	if len(values) == 0 {
		return
	}
	sorted := slices.Compact(slices.Sorted(slices.Values(values)))
	shape.Members = append(shape.Members, ReadShapeMember{name, strings.Join(sorted, ",")})
}

func (shape *ReadShape) Flag(name string, on bool) {
	if on {
		shape.Members = append(shape.Members, ReadShapeMember{name, "true"})
	}
}

func (shape *ReadShape) Given(name string, given bool) {
	if given {
		shape.Members = append(shape.Members, ReadShapeMember{name, "set"})
	}
}

func (shape *ReadShape) Page(query wirekit.PageQuery) {
	shape.Members = append(shape.Members, ReadShapeMember{"limit", strconv.Itoa(query.Limit)})
}

func NoteReadShape(ctx context.Context, shape ReadShape) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		shape.Members = append(shape.Members, ReadShapeMember{AsOfParameter, "set"})
	}
	if len(shape.Members) == 0 {
		return
	}
	slices.SortFunc(shape.Members, func(left, right ReadShapeMember) int { return strings.Compare(left.Name, right.Name) })
	var text strings.Builder
	for index, member := range shape.Members {
		if index > 0 {
			text.WriteByte(';')
		}
		text.WriteString(member.Name)
		text.WriteByte('=')
		text.WriteString(member.Value)
	}
	accesslog.NoteReadShape(ctx, text.String())
}
