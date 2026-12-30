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
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

var idOrdered = map[string]string{
	"GET /api/v2/me/marks": "by kind and then by id, most of them random: the run reads the whole list on each side, compares it row by row by the " +
		"map of the ids, and holds each side to its own order and its page to its own list",
}

const listPage = 200

// wholeList reads a side's whole list, a page at a time. A page that is none, or that repeats an item, as a
// server that reads no offset answers, ends it there and says so.
func (r *runner) wholeList(ctx context.Context, s *sideServers, sent sidebyside.Request) (comparison.List, error) {
	target, err := url.Parse(sent.Target)
	if err != nil {
		return comparison.List{}, fmt.Errorf("read the list's target: %w", err)
	}
	list, held := comparison.List{}, map[string]bool{}
	list.Offset, _ = strconv.Atoi(target.Query().Get("offset"))
	for {
		query := target.Query()
		query.Set("limit", strconv.Itoa(listPage))
		query.Set("offset", strconv.Itoa(len(list.Items)))
		target.RawQuery = query.Encode()
		sent.Target = target.String()
		proof, err := r.prove(sent)
		if err != nil {
			return comparison.List{}, err
		}
		got, err := s.send(ctx, r.client, sent, proof)
		if err != nil {
			return comparison.List{}, err
		}
		page, listed := comparison.ItemsOf(got)
		if !listed {
			list.Broken = fmt.Sprintf("its page at %d answered %d: %s", len(list.Items), got.Status, got.Body)
			return list, nil
		}
		for _, item := range page {
			if held[string(item)] {
				list.Broken = fmt.Sprintf("its page at %d repeats an item: %s", len(list.Items)-len(list.Items)%listPage, item)
				return list, nil
			}
			held[string(item)] = true
			list.Items = append(list.Items, item)
		}
		if len(page) < listPage {
			return list, nil
		}
	}
}

func emptiedLists(recorded, left, right []byte) []string {
	value, err := comparison.DecodeJSON(recorded)
	if err != nil {
		if len(recorded) > 0 && len(left) == 0 && len(right) == 0 {
			return []string{"body"}
		}
		return nil
	}
	filled, served := map[string]bool{}, map[string]bool{}
	filledLists("", value, filled)
	for _, body := range [][]byte{left, right} {
		if value, err := comparison.DecodeJSON(body); err == nil {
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
			filledLists(pointer+comparison.PointerStep(sidebyside.Generated.ReplaceAllString(name, "*")), member, filled)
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
