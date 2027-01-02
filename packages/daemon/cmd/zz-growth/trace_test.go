//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"
)

// traceTargets are the variables, fields and parameters whose unknowns make the values of the
// os/exec call at internal/capabilities/image.go:487 at PR 1s's head.
var traceTargets = []struct{ file, name string }{
	{"internal/capabilities/image.go", "Launch"},
	{"internal/capabilities/image.go", "env"},
	{"internal/capabilities/image.go", "path"},
	{"internal/capabilities/image.go", "name"},
	{"internal/capabilities/image.go", "args"},
	{"internal/capabilities/image.go", "WorkDir"},
	{"internal/lookpath/lookpath.go", "name"},
	{"internal/lookpath/lookpath.go", "dir"},
	{"internal/omplaunch/omplaunch.go", "prefix"},
	{"internal/omplaunch/omplaunch.go", "invocation"},
}

// traceName names a node: its kind, what it is and its place.
func traceName(flow *goFlow, n flowNode) string {
	name := fmt.Sprintf("%T", n.key)
	switch k := n.key.(type) {
	case *types.Var:
		name = k.Name()
	case *ast.FuncDecl:
		name = k.Name.Name
	case *types.Func:
		name = k.Name()
	}
	at := "-"
	if n.pos.IsValid() {
		at = flow.program.position(n.pos)
		if i := strings.Index(at, "packages/daemon/"); i >= 0 {
			at = at[i+len("packages/daemon/"):]
		}
	}
	return fmt.Sprintf("w%d:%s@%s[%d]", n.what, name, at, n.index)
}

// traceUnknowns prints, for each hard unknown a target node holds, a path back through the nodes
// each computation read, each node on it holding the same value, to the node where no read holds
// it: the node whose own computation made it (TRACE lines).
func traceUnknowns(flow *goFlow) {
	var targets []flowNode
	for k := range flow.memo {
		v, ok := k.key.(*types.Var)
		if !ok {
			continue
		}
		at := flow.program.position(v.Pos())
		for _, t := range traceTargets {
			if strings.Contains(at, t.file) && v.Name() == t.name {
				targets = append(targets, k)
			}
		}
	}
	slices.SortFunc(targets, func(a, b flowNode) int { return strings.Compare(traceName(flow, a), traceName(flow, b)) })
	births := map[string]int{}
	for _, target := range targets {
		var values []origin
		for o := range flow.memo[target].all() {
			if o.kind == unknownOrigin && !o.loose {
				values = append(values, o)
			}
		}
		slices.SortFunc(values, func(a, b origin) int {
			if c := strings.Compare(a.text, b.text); c != 0 {
				return c
			}
			return int(a.pos) - int(b.pos)
		})
		fmt.Printf("TRACE target=%s values=%d hardUnknowns=%d\n", traceName(flow, target), len(flow.memo[target]), len(values))
		for i, o := range values {
			if i == 40 {
				break
			}
			h := one(o)
			path := []flowNode{target}
			seen := map[flowNode]bool{target: true}
			cur := target
			for range 400 {
				var next []flowNode
				for r := range flow.reads[cur].nodes {
					if seen[r] {
						continue
					}
					held := false
					for k := range h {
						_, held = flow.memo[r][k]
					}
					if held {
						next = append(next, r)
					}
				}
				if len(next) == 0 {
					break
				}
				slices.SortFunc(next, func(a, b flowNode) int { return strings.Compare(traceName(flow, a), traceName(flow, b)) })
				cur = next[0]
				seen[cur] = true
				path = append(path, cur)
			}
			var parts []string
			for j, n := range path {
				if j >= 12 && j < len(path)-12 {
					if j == 12 {
						parts = append(parts, fmt.Sprintf("...%d more...", len(path)-24))
					}
					continue
				}
				parts = append(parts, traceName(flow, n))
			}
			birth := traceName(flow, path[len(path)-1])
			births[o.text+" | born "+birth]++
			fmt.Printf("TRACE u=%q@%s len=%d path=%s\n", o.text, flow.program.position(o.pos), len(path), strings.Join(parts, " <- "))
		}
	}
	keys := make([]string, 0, len(births))
	for k := range births {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return births[b] - births[a] })
	for _, k := range keys {
		fmt.Printf("TRACEBIRTH n=%d %s\n", births[k], k)
	}
	called := make([]string, 0, len(debugCalled))
	for k := range debugCalled {
		called = append(called, k)
	}
	slices.SortFunc(called, func(a, b string) int { return debugCalled[b] - debugCalled[a] })
	for i, k := range called {
		if i == 80 {
			break
		}
		fmt.Printf("CALLED n=%d %s\n", debugCalled[k], k)
	}
	fmt.Printf("TRACE_DONE targets=%d called=%d\n", len(targets), len(debugCalled))
}
