package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// acceptedOrder is a difference that a subject's owner accepts. At a place, which is the route a request
// goes to, or that route within one step, the rows of a table that one transaction wrote may lie in
// another order where they are of different groups: rows that differ in a column of Groups. The rows of
// one group keep their order, and each row's values are compared.
type acceptedOrder struct {
	Route  string   `json:"route"`
	Step   string   `json:"step,omitempty"`
	Table  string   `json:"table"`
	Groups []string `json:"groups"`
	// By links to where it was accepted.
	By string `json:"by"`
}

func (a acceptedOrder) check(mounts []sidebyside.Mount) error {
	switch {
	case !slices.ContainsFunc(mounts, func(mount sidebyside.Mount) bool { return mount.Name() == a.Route }):
		return fmt.Errorf("the accepted order at %q names no mount of the base's route table", a.Route)
	case a.Table == "" || len(a.Groups) == 0 || a.By == "":
		return fmt.Errorf("the accepted order at %q names no table, no column that tells its groups apart, or not where it was accepted", a.Route)
	}
	return nil
}

func (a acceptedOrder) holdsAt(request sidebyside.Request) bool {
	if !request.Sent() || a.Step != "" && a.Step != request.Step {
		return false
	}
	method, pattern, _ := strings.Cut(a.Route, " ")
	path, _, _ := strings.Cut(request.Target, "?")
	return method == request.Method && slices.EqualFunc(strings.Split(pattern, "/"), strings.Split(path, "/"), func(want, got string) bool {
		return want == got || strings.HasPrefix(want, "{") && got != ""
	})
}

func (a acceptedOrder) String() string {
	place := a.Route
	if a.Step != "" {
		place += " step " + a.Step
	}
	return fmt.Sprintf("the order of the rows of %s that differ in %s, at %s", a.Table, strings.Join(a.Groups, ", "), place)
}

// acceptedCount is an accepted order and how many rows it let lie elsewhere.
type acceptedCount struct {
	acceptedOrder
	Count int `json:"count"`
}

// accepts answers which accepted order of those that hold at the request lets two rows of a table change
// places, or -1.
func (c *comparer) accepts(table string, one, other map[string]any) int {
	for _, k := range c.here {
		if c.accepted[k].Table == table && slices.ContainsFunc(c.accepted[k].Groups, func(column string) bool { return render(one[column]) != render(other[column]) }) {
			return k
		}
	}
	return -1
}
