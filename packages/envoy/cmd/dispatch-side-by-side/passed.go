package main

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

// passedField is a field that a rule of the comparison let pass where it was not equal, or that is left
// out of it, with the routes at which it did.
type passedField struct {
	Rule    string   `json:"rule,omitempty"`
	Why     string   `json:"why"`
	LeftOut bool     `json:"left_out,omitempty"`
	Place   string   `json:"place"`
	Routes  []string `json:"routes"`
	Count   int      `json:"count"`
}

// passedFields answers the fields within the scope: of its tables, and of what its routes answered and published.
func passedFields(passed []comparison.Passed, of scope) []passedField {
	var fields []passedField
	for _, at := range slices.SortedFunc(slices.Values(passed), comparison.Passed.Order) {
		if at.Table != "" && !of.table(at.Table) || at.Table == "" && !of.route(at.Route) {
			continue
		}
		last := len(fields) - 1
		if last < 0 || fields[last].Rule != at.Rule || fields[last].Why != at.Why || fields[last].Place != at.Place {
			fields = append(fields, passedField{Rule: at.Rule, Why: at.Why, LeftOut: at.LeftOut, Place: at.Place})
			last++
		}
		fields[last].Routes = append(fields[last].Routes, at.Route)
		fields[last].Count += at.Count
	}
	return fields
}

func (r report) passedSections(line func(format string, args ...any)) {
	for _, part := range []struct {
		title   string
		leftOut bool
	}{
		{"Values left out of the comparison (but for a trace header and a table, whether each side holds one, how many times and as which JSON kind is compared)", true},
		{"Values matched rather than held equal", false},
	} {
		fields := slices.DeleteFunc(slices.Clone(r.Passed), func(field passedField) bool { return field.LeftOut != part.leftOut })
		line("")
		line("## %s (%d)", part.title, len(fields))
		line("")
		if len(fields) == 0 {
			line("None: no request of the run met one.")
		}
		said := ""
		for _, field := range fields {
			rule := field.Why
			if field.Rule != "" {
				rule = field.Rule + ": " + field.Why
			}
			if rule != said {
				line("- %s.", rule)
				said = rule
			}
			line("  - %s, %s: %s", field.Place, timesSaid(field.Count), routesSaid(field.Routes))
		}
	}
}

func timesSaid(count int) string {
	return fmt.Sprintf("%d %s", count, cmp.Or(map[int]string{1: "time"}[count], "times"))
}
