package core

import (
	"fmt"
	"strings"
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

const IncludedPageMax = 20

func includedPageDefault(bounds ListBounds) int {
	_, fallback, _ := bounds.Limits()
	if fallback == 0 || fallback > IncludedPageMax {
		return IncludedPageMax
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

func RendersEachRowText(members []string) string {
	if len(members) > 1 {
		return ", which render each listed row"
	}
	return ", which renders each listed row"
}

func IncludedPageText(bounds ListBounds, members []string) string {
	return fmt.Sprintf("1 to %d (default %d) with %s", IncludedPageMax, includedPageDefault(bounds), includeMembersText(members, "or"))
}

func IncludedPageLimitText(bounds ListBoundsForAPI, query any) string {
	schema, err := CompileV2Query(query)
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
