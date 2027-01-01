package wirekit

import (
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type Page[T any] = dispatchwire.Page[T]

type LogPage[T any] struct {
	Items  []T  `json:"items"`
	Total  *int `json:"total"`
	Limit  int  `json:"limit"`
	Offset int  `json:"offset"`
}

// NextPage is one page of a list, and the address of the page behind it.
type NextPage[T any] struct {
	Page[T] `dispatch:"private"`
	Next    *string `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page and with limit=0."`
}

func NewPage[T any](items []T, total int, query PageQuery) Page[T] {
	return routing.NewPage(items, total, query)
}

// NewNextPage is the page that NewPage answers, with the address of the page behind it or nil on the last one.
func NewNextPage[T any](items []T, total int, query PageQuery, next *string) NextPage[T] {
	return NextPage[T]{Page: NewPage(items, total, query), Next: next}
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
