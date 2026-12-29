package core

import (
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type Page[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

type LogPage[T any] struct {
	Items  []T  `json:"items"`
	Total  *int `json:"total"`
	Limit  int  `json:"limit"`
	Offset int  `json:"offset"`
}

func NewPage[T any](items []T, total int, query PageQuery) Page[T] {
	if items == nil {
		items = []T{}
	}
	return Page[T]{Items: items, Total: total, Limit: query.Limit, Offset: query.Offset}
}

func PageOf[T any](items []T, query PageQuery) Page[T] {
	total := len(items)
	limit := query.Limit
	if limit == 0 {
		limit = total
	}
	start := min(query.Offset, total)
	end := start + min(limit, total-start)
	return NewPage(items[start:end:end], total, PageQuery{Limit: limit, Offset: query.Offset})
}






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
