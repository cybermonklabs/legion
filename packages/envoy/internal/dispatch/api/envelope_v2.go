package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type page[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

type logPage[T any] struct {
	Items  []T  `json:"items"`
	Total  *int `json:"total"`
	Limit  int  `json:"limit"`
	Offset int  `json:"offset"`
}

func newPage[T any](items []T, total int, query pageQuery) page[T] {
	if items == nil {
		items = []T{}
	}
	return page[T]{Items: items, Total: total, Limit: query.Limit, Offset: query.Offset}
}

func pageOf[T any](items []T, query pageQuery) page[T] {
	total := len(items)
	limit := query.Limit
	if limit == 0 {
		limit = total
	}
	start := min(query.Offset, total)
	end := start + min(limit, total-start)
	return newPage(items[start:end:end], total, pageQuery{Limit: limit, Offset: query.Offset})
}

// IncludedPageMax is routing.IncludedPageMax: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const IncludedPageMax = routing.IncludedPageMax

// RendersEachRowText is routing.RendersEachRowText: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
func RendersEachRowText(members []string) string {
	return routing.RendersEachRowText(members)
}

// IncludedPageText is routing.IncludedPageText: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
func IncludedPageText(bounds ListBounds, members []string) string {
	return routing.IncludedPageText(bounds, members)
}

func includedPageLimitText(bounds listBounds, query any) string {
	schema, err := compileV2Query(query)
	if err != nil {
		panic(fmt.Sprintf("includedPageLimitText(%T): %v", query, err))
	}
	if schema.Rendering == nil {
		panic(fmt.Sprintf("includedPageLimitText(%T): its query names no include member that renders each listed row (renders)", query))
	}
	least, fallback, most := bounds.Limits()
	return fmt.Sprintf("limit %d to %d (default %d), and %s, and offset;", least, most, fallback,
		IncludedPageText(bounds, schema.Rendering.Renders))
}
