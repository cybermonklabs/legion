package tools

import "slices"

var declarations = []func() Declaration{}

// All returns the declaration of each tool spec, in the order of the tool names. Each call returns
// new values, so a caller may change what it gets.
func All() []Declaration {
	all := make([]Declaration, 0, len(declarations))
	for _, declare := range declarations {
		all = append(all, declare())
	}
	slices.SortFunc(all, func(a, b Declaration) int {
		switch {
		case a.Tool < b.Tool:
			return -1
		case a.Tool > b.Tool:
			return 1
		}
		return 0
	})
	return all
}

// Lookup returns the declaration of the tool spec named tool.
func Lookup(tool string) (Declaration, bool) {
	for _, declare := range declarations {
		if decl := declare(); decl.Tool == tool {
			return decl, true
		}
	}
	return Declaration{}, false
}
