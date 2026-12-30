package main

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

var idOrdered = map[string]string{
	"GET /api/v2/me/marks": "by kind and then by id, most of them random: the run reads the whole list on each side, compares it row by row by the " +
		"map of the ids, and holds each side to its own order and its page to its own list",
}

const listPage = 200

func (r *runner) wholeList(ctx context.Context, s *sideServers, sent sidebyside.Request) ([]any, error) {
	target, err := url.Parse(sent.Target)
	if err != nil {
		return nil, fmt.Errorf("read the list's target: %w", err)
	}
	items := []any{}
	for {
		query := target.Query()
		query.Set("limit", strconv.Itoa(listPage))
		query.Set("offset", strconv.Itoa(len(items)))
		target.RawQuery = query.Encode()
		sent.Target = target.String()
		proof, err := r.prove(sent)
		if err != nil {
			return nil, err
		}
		got, err := s.send(ctx, r.client, sent, proof)
		if err != nil {
			return nil, err
		}
		page, _, listed := sidebyside.ComparisonListOf(got.comparison())
		if !listed {
			return nil, fmt.Errorf("the list's page at %d answered %d: %s", len(items), got.Status, got.Body)
		}
		items = append(items, page...)
		if len(page) < listPage {
			return items, nil
		}
	}
}

func emptiedLists(recorded, left, right []byte) []string {
	value, err := sidebyside.DecodeComparisonJSON(recorded)
	if err != nil {
		if len(recorded) > 0 && len(left) == 0 && len(right) == 0 {
			return []string{"body"}
		}
		return nil
	}
	filled, served := map[string]bool{}, map[string]bool{}
	filledLists("", value, filled)
	for _, body := range [][]byte{left, right} {
		if value, err := sidebyside.DecodeComparisonJSON(body); err == nil {
			filledLists("", value, served)
		}
	}
	var emptied []string
	for _, list := range slices.Sorted(maps.Keys(filled)) {
		inside := slices.ContainsFunc(emptied, func(outer string) bool { return strings.HasPrefix(list, outer+"/") })
		if !served[list] && !inside {
			emptied = append(emptied, list)
		}
	}
	return emptied
}

func filledLists(pointer string, value any, filled map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		for name, member := range v {
			filledLists(pointer+sidebyside.ComparisonPointerStep(sidebyside.Generated.ReplaceAllString(name, "*")), member, filled)
		}
	case []any:
		if len(v) > 0 {
			filled[pointer] = true
		}
		for _, item := range v {
			filledLists(pointer+"/*", item, filled)
		}
	}
}
