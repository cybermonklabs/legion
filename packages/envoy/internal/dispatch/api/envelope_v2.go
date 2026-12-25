package api

import (
	"fmt"
	"strings"
)

type page[T any] struct {
	Items  []T    `json:"items"`
	Total  int    `json:"total"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
	After  string `json:"after,omitempty"`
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

const includedPageMax = 20

func includedPageDefault(bounds listBounds) int {
	_, fallback, _ := bounds.limits()
	if fallback == 0 || fallback > includedPageMax {
		return includedPageMax
	}
	return fallback
}

func includeMembersText(members []string, conjunction string) string {
	words := make([]string, len(members))
	for index, member := range members {
		words[index] = "include=" + member
	}
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " " + conjunction + " " + words[len(words)-1]
}

func rendersEachRowText(members []string) string {
	if len(members) > 1 {
		return ", which render each listed row"
	}
	return ", which renders each listed row"
}

func includedPageText(bounds listBounds, members []string) string {
	return fmt.Sprintf("1 to %d (default %d) with %s", includedPageMax, includedPageDefault(bounds), includeMembersText(members, "or"))
}

func includedPageLimitText(bounds listBounds, query any) string {
	schema, err := compileV2Query(query)
	if err != nil {
		panic(fmt.Sprintf("includedPageLimitText(%T): %v", query, err))
	}
	if schema.rendering == nil {
		panic(fmt.Sprintf("includedPageLimitText(%T): its query names no include member that renders each listed row (renders)", query))
	}
	least, fallback, most := bounds.limits()
	return fmt.Sprintf("limit %d to %d (default %d), and %s, and offset;", least, most, fallback,
		includedPageText(bounds, schema.rendering.renders))
}
