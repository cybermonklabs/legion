package main

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
)

type passedField struct {
	Rule     string   `json:"rule,omitempty"`
	Why      string   `json:"why"`
	LeftOut  bool     `json:"left_out,omitempty"`
	Place    string   `json:"place"`
	Routes   []string `json:"routes"`
	Requests []int    `json:"requests,omitempty"`
	Count    int      `json:"count"`
}

func passedFields(passed []comparison.Passed, of scope) []passedField {
	var fields []passedField
	for _, at := range slices.SortedFunc(slices.Values(passed), comparison.Passed.Order) {
		if !at.ByRequest && (at.Table != "" && !of.table(at.Table) || at.Table == "" && !of.route(at.Route)) {
			continue
		}
		last := len(fields) - 1
		if last < 0 || fields[last].Rule != at.Rule || fields[last].Why != at.Why || fields[last].Place != at.Place {
			fields = append(fields, passedField{Rule: at.Rule, Why: at.Why, LeftOut: at.LeftOut, Place: at.Place})
			last++
		}
		field := &fields[last]
		if len(field.Routes) == 0 || field.Routes[len(field.Routes)-1] != at.Route {
			field.Routes = append(field.Routes, at.Route)
		}
		if at.ByRequest {
			field.Requests = append(field.Requests, at.Request)
		}
		field.Count += at.Count
	}
	for _, field := range fields {
		slices.Sort(field.Requests)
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
			line("  - %s, %s: %s%s", field.Place, timesSaid(field.Count), routesSaid(field.Routes), requestsSaid(field.Requests))
		}
	}
}

func timesSaid(count int) string {
	return fmt.Sprintf("%d %s", count, cmp.Or(map[int]string{1: "time"}[count], "times"))
}

func requestsSaid(requests []int) string {
	if len(requests) == 0 {
		return ""
	}
	numbers := make([]string, len(requests))
	for k, request := range requests {
		numbers[k] = strconv.Itoa(request)
	}
	return "; at the requests " + strings.Join(numbers, ", ")
}
