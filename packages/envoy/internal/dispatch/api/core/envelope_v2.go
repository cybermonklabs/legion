package core

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type Page[T any] = dispatchwire.Page[T]

type LogPage[T any] struct {
	Items  []T  `json:"items"`
	Total  *int `json:"total"`
	Limit  int  `json:"limit"`
	Offset int  `json:"offset"`
}

func NewPage[T any](items []T, total int, query PageQuery) Page[T] {
	return routing.NewPage(items, total, query)
}

func PageOf[T any](items []T, query PageQuery) Page[T] {
	return routing.PageOf(items, query)
}

const IncludedPageMax = 20

func IncludedPageLimitText(bounds routing.ListBounds, query any) string {
	schema, err := CompileV2Query(query)
	if err != nil {
		panic(fmt.Sprintf("includedPageLimitText(%T): %v", query, err))
	}
	if schema.Rendering == nil {
		panic(fmt.Sprintf("includedPageLimitText(%T): its query names no include member that renders each listed row (renders)", query))
	}
	least, fallback, most := bounds.Limits()
	return fmt.Sprintf("limit %d to %d (default %d), and %s, and offset;", least, most, fallback,
		routing.IncludedPageText(bounds, schema.Rendering.Renders))
}
