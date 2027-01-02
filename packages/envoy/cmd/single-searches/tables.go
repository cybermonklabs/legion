//go:build testhooks

package main

import (
	"cmp"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
)

type weighted struct{ value, weight float64 }

// percentile answers the smallest value that at least the share p of the weight does not exceed.
func percentile(of []weighted, p float64) float64 {
	slices.SortFunc(of, func(a, b weighted) int { return cmp.Compare(a.value, b.value) })
	whole, sum := 0.0, 0.0
	for _, one := range of {
		whole += one.weight
	}
	for _, one := range of {
		if sum += one.weight; sum >= p*whole-1e-9 {
			return one.value
		}
	}
	return math.NaN()
}

func row(what string, of []weighted, fields ...any) {
	if len(of) == 0 {
		return
	}
	mean, whole, within := 0.0, 0.0, 0.0
	for _, one := range of {
		mean, whole = mean+one.value*one.weight, whole+one.weight
		if one.value <= 1000 {
			within += one.weight
		}
	}
	say(what, append(fields, "values", len(of), "mean", mean/whole, "p50", percentile(of, .5), "p95", percentile(of, .95), "p99", percentile(of, .99), "within_1s", strconv.FormatFloat(100*within/whole, 'f', 1, 64))...)
}

func shares() map[string]float64 {
	parts := strings.Split(cmp.Or(os.Getenv("SINGLE_SHARES"), "68,31,1"), ",")
	out := map[string]float64{}
	for i, kind := range kinds {
		if i < len(parts) {
			out[kind], _ = strconv.ParseFloat(parts[i], 64)
		}
	}
	return out
}

// tables says the percentiles of every part. A search that was stopped counts with its time until the stop. Each timed round counts a search once.
func tables(all []*took, run []string, proc bool) {
	parts := []struct {
		name, step string
		of         func(*took) float64
	}{
		{"whole", "", func(it *took) float64 { return it.whole }},
		{"words", "bm25_read", func(it *took) float64 { return it.words }},
		{"embed", "embed", func(it *took) float64 { return it.embed }},
		{"walks", "statement_round_1", func(it *took) float64 { return it.walks }},
		{"second", "statement_round_2", func(it *took) float64 { return it.second }},
		{"page", "statement_page", func(it *took) float64 { return it.page }},
		{"busy_less_io", "", func(it *took) float64 { return it.busy - it.io }},
		{"io", "", func(it *took) float64 { return it.io }},
		{"slowest_walk", "statement_slowest_walk", func(it *took) float64 { return it.slowest }},
	}
	if proc {
		parts = append(parts, struct {
			name, step string
			of         func(*took) float64
		}{"cpu", "", func(it *took) float64 { return it.cpu }})
	}
	pick := func(when func(*took) bool, step string, of func(*took) float64) (out []weighted) {
		for _, it := range all {
			if when(it) && (step == "" || it.partNames[step]) {
				out = append(out, weighted{of(it), 1})
			}
		}
		return out
	}
	share := shares()
	for _, form := range run {
		for _, kind := range kinds {
			for _, part := range parts {
				row("table", pick(func(it *took) bool { return it.form == form && it.search.kind == kind && it.round > 0 }, part.step, part.of), "form", form, "kind", kind, "round", "timed", "way", "all", "part", part.name)
			}
			var ways []string
			for _, it := range all {
				if it.form == form && it.search.kind == kind && !slices.Contains(ways, it.way) {
					ways = append(ways, it.way)
				}
			}
			for _, way := range slices.Sorted(slices.Values(ways)) {
				row("table", pick(func(it *took) bool { return it.form == form && it.search.kind == kind && it.round > 0 && it.way == way }, "bm25_read", func(it *took) float64 { return it.words }), "form", form, "kind", kind, "round", "timed", "way", way, "part", "words")
			}
			row("table", pick(func(it *took) bool { return it.form == form && it.search.kind == kind && it.round == 0 }, "", func(it *took) float64 { return it.whole }), "form", form, "kind", kind, "round", "first", "way", "all", "part", "whole")
		}
		for _, part := range []int{0, 1, 6} {
			var mixed []weighted
			for _, kind := range kinds {
				of := pick(func(it *took) bool { return it.form == form && it.search.kind == kind && it.round > 0 }, parts[part].step, parts[part].of)
				for _, one := range of {
					mixed = append(mixed, weighted{one.value, share[kind] / float64(len(of))})
				}
			}
			row("table", mixed, "form", form, "kind", "mixed", "round", "timed", "way", "all", "part", parts[part].name)
		}
	}
}
