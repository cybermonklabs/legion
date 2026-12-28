package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// acceptance is a row more than the base's that a subject's owner lets the head write at a place, which is the
// route a request goes to, or that route within one step.
type acceptance struct {
	Route string `json:"route"`
	Step  string `json:"step,omitempty"`
	Table string `json:"table"`
	// Row is what the row holds. A column that it does not name must hold a time within the request.
	Row map[string]any `json:"row"`
	// By links to where it was accepted.
	By string `json:"by"`
}

func (a acceptance) check(mounts []sidebyside.Mount) error {
	switch {
	case !slices.ContainsFunc(mounts, func(mount sidebyside.Mount) bool { return mount.Name() == a.Route }):
		return fmt.Errorf("the accepted difference at %q names no mount of the base's route table", a.Route)
	case a.Table == "" || a.By == "":
		return fmt.Errorf("the accepted difference at %q names no table, or not where it was accepted", a.Route)
	case len(a.Row) == 0:
		return fmt.Errorf("the accepted difference at %q gives no row", a.Route)
	}
	return nil
}

func (a acceptance) holdsAt(request sidebyside.Request) bool {
	if !request.Sent() || a.Step != "" && a.Step != request.Step {
		return false
	}
	method, pattern, _ := strings.Cut(a.Route, " ")
	path, _, _ := strings.Cut(request.Target, "?")
	return method == request.Method && slices.EqualFunc(strings.Split(pattern, "/"), strings.Split(path, "/"), func(want, got string) bool {
		return want == got || strings.HasPrefix(want, "{") && got != ""
	})
}

func (a acceptance) String() string {
	place := a.Route
	if a.Step != "" {
		place += " step " + a.Step
	}
	return fmt.Sprintf("one more row of %s, %s, on the head at %s", a.Table, render(a.Row), place)
}

// acceptedCount is an accepted difference and how many rows it let pass.
type acceptedCount struct {
	acceptance
	Count int `json:"count"`
}

// acceptsRow answers whether an accepted difference lets the head write a row the base did not, and
// counts it. One entry lets one row pass at a request.
func (c *comparer) acceptsRow(table string, written change) bool {
	at := slices.IndexFunc(c.here, func(k int) bool {
		return c.accepted[k].Table == table && written.Op == "INSERT" && c.holdsValues(written.New, c.accepted[k].Row)
	})
	if at < 0 {
		return false
	}
	c.counted[c.here[at]]++
	c.here = slices.Delete(slices.Clone(c.here), at, at+1)
	return true
}

func (c *comparer) holdsValues(row, given map[string]any) bool {
	for column := range given {
		if _, held := row[column]; !held {
			return false
		}
	}
	for column, value := range row {
		want, named := given[column]
		if !named {
			text, _ := value.(string)
			made, ok := parseTime(text)
			if during := c.windows[head][c.request]; !ok || made.Before(during.start.Add(-windowSlack)) || made.After(during.end.Add(windowSlack)) {
				return false
			}
			continue
		}
		if text, ok := value.(string); ok && render(want) != render(value) {
			if held, bytes := decodedBytes(text); bytes {
				value, _ = decodeJSON(held)
			}
		}
		if render(want) != render(value) {
			return false
		}
	}
	return true
}
