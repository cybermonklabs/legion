package join

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
)

// RoutesWithoutCaller lists the HTTP and WebSocket routes that a production program serves and
// that no call in the rows reaches, grouped by serving program and route prefix, so a person can
// name the callers that live outside the rows (probes, browsers, GitHub, a person with the CLI).
type RoutesWithoutCaller struct {
	Format string `json:"format"`
	Commit string `json:"commit"`
	Rule   string `json:"rule"`
	Counts struct {
		Served        int `json:"served"`
		WithCaller    int `json:"with_caller"`
		WithoutCaller int `json:"without_caller"`
		WithHeldCalls int `json:"without_caller_with_held_calls"`
		CatchAlls     int `json:"not_found_catch_alls"`
	} `json:"counts"`
	Groups []RouteGroup `json:"groups"`
}

// RouteGroup is one serving program's routes under one prefix.
type RouteGroup struct {
	Program     string          `json:"program"`
	ProgramName string          `json:"program_name"`
	Prefix      string          `json:"prefix"`
	Routes      []UncalledRoute `json:"routes"`
}

// UncalledRoute is one route (program, method, path) that no row's call reaches. Handler is null
// when the handler is not resolved; File and Line are then where the route is registered.
type UncalledRoute struct {
	Medium    string     `json:"medium"`
	Method    string     `json:"method"`
	Route     string     `json:"route"`
	Handler   *string    `json:"handler"`
	Program   string     `json:"program"`
	File      string     `json:"file"`
	Line      int        `json:"line"`
	Why       string     `json:"why"`
	Rows      []string   `json:"rows"`
	HeldCalls []HeldCall `json:"held_calls"`
}

// HeldCall is one held call that names a route.
type HeldCall struct {
	Row      string `json:"row"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Category string `json:"category"`
	Why      string `json:"why"`
}

const uncalledRule = "a route is served when a production program runs its handler (or the route names that program); " +
	"it has a caller only when one of its rows is in a line. The calls that name it and are held are listed with it, each with its reason. " +
	"Routes are counted once per serving program, method and path; test-only routes, routes served only with a setting (only_when), " +
	"in-process muxes and catch-alls that answer not found to every request are not served."

type routeKey struct{ program, medium, method, route string }

func splitRoute(name string) (method, route string) {
	if m, r, ok := strings.Cut(name, " "); ok && m != "" && (m == "*" || strings.Trim(m, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "") {
		return m, strings.TrimSpace(r)
	}
	return "*", name
}

func routePrefix(route string) string {
	if route == "" {
		return "(no pattern)"
	}
	var kept []string
	for _, seg := range strings.Split(strings.TrimPrefix(route, "/"), "/") {
		if seg == "" || strings.HasPrefix(seg, "{") || strings.HasPrefix(seg, ":") || len(kept) == 3 {
			break
		}
		kept = append(kept, seg)
	}
	return "/" + strings.Join(kept, "/")
}

func buildUncalled(commit string, served []*item, status map[*Row]*RowStatus) *RoutesWithoutCaller {
	out := &RoutesWithoutCaller{Format: "legion-routes-without-caller/1", Commit: commit, Rule: uncalledRule}
	called := map[routeKey]bool{}
	first := map[routeKey]*UncalledRoute{}
	for _, it := range served {
		if it.via.Answers == "not found" {
			out.Counts.CatchAlls++
			continue
		}
		s := status[it.row]
		hasCaller := len(s.Lines) > 0
		method, route := splitRoute(it.via.Name)
		for _, p := range it.placed.programs {
			k := routeKey{p, it.via.Medium, method, route}
			if hasCaller {
				called[k] = true
				continue
			}
			u := first[k]
			if u == nil {
				u = &UncalledRoute{Medium: it.via.Medium, Method: method, Route: route, Program: p, File: it.end.File, Line: it.end.Line, Why: s.Why, HeldCalls: []HeldCall{}}
				if it.unresolved == "" {
					u.Handler = new(ShortSymbol(it.end.Symbol))
				}
				first[k] = u
			} else if cmp.Or(cmp.Compare(it.end.File, u.File), cmp.Compare(it.end.Line, u.Line)) < 0 {
				u.File, u.Line, u.Why = it.end.File, it.end.Line, s.Why
				u.Handler = nil
				if it.unresolved == "" {
					u.Handler = new(ShortSymbol(it.end.Symbol))
				}
			}
			u.Rows = append(u.Rows, it.row.ID)
			for _, c := range it.callers {
				if cs := status[c.row]; len(cs.Lines) == 0 && !slices.ContainsFunc(u.HeldCalls, func(h HeldCall) bool { return h.Row == c.row.ID }) {
					u.HeldCalls = append(u.HeldCalls, HeldCall{Row: c.row.ID, File: c.end.File, Line: c.end.Line, Category: cs.Category, Why: cs.Why})
				}
			}
		}
	}
	keys := map[routeKey]bool{}
	for k := range called {
		keys[k] = true
	}
	for k := range first {
		keys[k] = true
	}
	out.Counts.Served = len(keys)
	out.Counts.WithCaller = len(called)
	groups := map[[2]string]*RouteGroup{}
	for k, u := range first {
		if called[k] {
			continue
		}
		out.Counts.WithoutCaller++
		if len(u.HeldCalls) > 0 {
			out.Counts.WithHeldCalls++
		}
		slices.Sort(u.Rows)
		u.Rows = slices.Compact(u.Rows)
		slices.SortFunc(u.HeldCalls, func(a, b HeldCall) int {
			return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Row, b.Row))
		})
		gk := [2]string{k.program, routePrefix(k.route)}
		g := groups[gk]
		if g == nil {
			g = &RouteGroup{Program: k.program, ProgramName: ProgramName(k.program), Prefix: gk[1]}
			groups[gk] = g
		}
		g.Routes = append(g.Routes, *u)
	}
	for _, g := range groups {
		slices.SortFunc(g.Routes, func(a, b UncalledRoute) int {
			return cmp.Or(cmp.Compare(a.Route, b.Route), cmp.Compare(a.Method, b.Method), cmp.Compare(a.Medium, b.Medium))
		})
		out.Groups = append(out.Groups, *g)
	}
	slices.SortFunc(out.Groups, func(a, b RouteGroup) int {
		return cmp.Or(cmp.Compare(a.Program, b.Program), cmp.Compare(a.Prefix, b.Prefix))
	})
	return out
}

// Print writes the counts and the groups, largest first.
func (r *RoutesWithoutCaller) Print(w io.Writer) {
	fmt.Fprintf(w, "served routes %d = with a caller %d + without a caller %d (%d of them named by held calls); not-found catch-alls left out %d\n",
		r.Counts.Served, r.Counts.WithCaller, r.Counts.WithoutCaller, r.Counts.WithHeldCalls, r.Counts.CatchAlls)
	gs := slices.Clone(r.Groups)
	slices.SortStableFunc(gs, func(a, b RouteGroup) int { return cmp.Compare(len(b.Routes), len(a.Routes)) })
	for _, g := range gs {
		fmt.Fprintf(w, "  %4d  %-40s %s\n", len(g.Routes), g.ProgramName, g.Prefix)
	}
}
