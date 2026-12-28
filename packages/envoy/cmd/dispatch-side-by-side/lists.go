package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// idOrdered are the routes that list rows by ids the server makes at random, each with its order.
// Each side's page of such a list holds other rows, so the run reads the whole list on both sides,
// pairs its rows by the map of the ids and compares each pair.
var idOrdered = map[string]string{
	"GET /api/v2/me/marks": "by kind and then by id, most of them random: the run reads the whole list on each side, compares it row by row by the " +
		"map of the ids, and holds each side to its own order and its page to its own list",
}

const (
	listMember = "items"
	listPage   = 200
)

// wholeList reads every page of the list sent asks a page of.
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
		page, _, listed := listOf(got)
		if !listed {
			return nil, fmt.Errorf("the list's page at %d answered %d: %s", len(items), got.Status, got.Body)
		}
		items = append(items, page...)
		if len(page) < listPage {
			return items, nil
		}
	}
}

// listOf answers the rows an answer lists, and its other members.
func listOf(got answer) (items []any, rest map[string]any, listed bool) {
	if got.Status != http.StatusOK {
		return nil, nil, false
	}
	body, err := decodeJSON(got.Body)
	if err != nil {
		return nil, nil, false
	}
	members, _ := body.(map[string]any)
	if items, listed = members[listMember].([]any); !listed {
		return nil, nil, false
	}
	rest = maps.Clone(members)
	delete(rest, listMember)
	return items, rest, true
}

// lists compares two answers of a route of idOrdered by the whole list each side read.
func (c *comparer) lists(at int, left, right served) []difference {
	lpage, lrest, lok := listOf(left.answer)
	rpage, rrest, rok := listOf(right.answer)
	if !lok || !rok {
		return c.answers(at, left.answer, right.answer)
	}
	found := c.heads(at, left.answer, right.answer)
	differ := func(where, l, r string) {
		found = append(found, difference{Request: at, Where: where, Base: l, Head: r})
	}
	c.readFrom(left.answer.asked, right.answer.asked, lrest, rrest)
	c.values("body ", "", lrest, rrest, leftOutAnswerMembers, differ)
	if l, r := orderOf(left.list), orderOf(right.list); l != r {
		differ("body /items (their order by id)", l, r)
	}
	if l, r := startsWith(left.list, lpage), startsWith(right.list, rpage); l != r {
		differ("body /items (the page of the whole list)", strconv.FormatBool(l), strconv.FormatBool(r))
	}
	others := map[string]any{}
	for _, item := range right.list {
		others[rowName(item, nil)] = item
	}
	for k, item := range left.list {
		pointer, name := "/"+listMember+"/"+strconv.Itoa(k), rowName(item, c.ids)
		other, held := others[name]
		if !held {
			differ("body "+pointer, render(item), absent)
			continue
		}
		delete(others, name)
		c.values("body ", pointer, item, other, leftOutAnswerMembers, differ)
	}
	for _, name := range slices.Sorted(maps.Keys(others)) {
		differ("body /"+listMember, absent, render(others[name]))
	}
	return found
}

func startsWith(list, page []any) bool {
	return len(page) <= len(list) && render(page) == render(list[:len(page)])
}

func kindAndID(item any) (kind, id string) {
	members, _ := item.(map[string]any)
	return plain(members["kind"]), plain(members["id"])
}

// rowName names a listed row by its kind and its id, or the id ids holds for it.
func rowName(item any, ids map[string]string) string {
	kind, id := kindAndID(item)
	if own, known := ids[id]; known {
		id = own
	}
	return kind + " " + id
}

// orderOf says in which order a list holds its kinds, and whether the ids of each ascend.
func orderOf(list []any) string {
	var kinds []string
	last := ""
	for _, item := range list {
		kind, id := kindAndID(item)
		if len(kinds) == 0 || strings.Fields(kinds[len(kinds)-1])[0] != kind {
			kinds = append(kinds, kind+" ascending")
		} else if id < last {
			kinds[len(kinds)-1] = kind + " unordered"
		}
		last = id
	}
	return strings.Join(kinds, ", ")
}

// emptiedLists answers each list, by its JSON pointer with each array index and generated id written
// *, that held an item in the recorder's answer and holds none in either side's, but for one inside
// another it answers; and "body" where the recorder answered a body that is no JSON, and neither side
// answered any.
func emptiedLists(recorded, left, right []byte) []string {
	value, err := decodeJSON(recorded)
	if err != nil {
		if len(recorded) > 0 && len(left) == 0 && len(right) == 0 {
			return []string{"body"}
		}
		return nil
	}
	filled, served := map[string]bool{}, map[string]bool{}
	filledLists("", value, filled)
	for _, body := range [][]byte{left, right} {
		if value, err := decodeJSON(body); err == nil {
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
			filledLists(pointer+pointerStep(sidebyside.Generated.ReplaceAllString(name, "*")), member, filled)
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
