package api

// The lists and helpers of this package's tests that its external test package walks over the
// composed routes.

// GoingMutatingRoutesWithNoTool is the writes no dispatch tool performs, by
// "<method> <pattern>" (goingMutatingRoutesWithNoTool), read at each call: the module files add
// to the list as the package initializes, after a package variable here would have copied it.
func GoingMutatingRoutesWithNoTool() []string { return goingMutatingRoutesWithNoTool }

// GoingToolsLeftOut is each dispatch tool the catalogue leaves out on purpose (goingToolsLeftOut).
func GoingToolsLeftOut() []string {
	tools := make([]string, len(goingToolsLeftOut))
	for index, left := range goingToolsLeftOut {
		tools[index] = left.Tool
	}
	return tools
}

// GoingBoundWrites is the tool each row of the going table of version (1 or 2) binds, by the
// "<method> <pattern>" of the route of routes the row names at that version, and each tool whose
// row names no route of routes there.
func GoingBoundWrites(routes []Route, version int) (bound map[string]string, unresolved []string) {
	served := map[RouteRef]apiRoute{}
	for _, route := range routes {
		if route.route.Version == apiVersion(version) {
			served[route.route.ref] = route.route
		}
	}
	bound = map[string]string{}
	for tool, rows := range goingToolTables[apiVersion(version)] {
		for _, row := range rows {
			route, held := served[row.Route]
			if !held {
				unresolved = append(unresolved, tool)
				continue
			}
			bound[route.Method+" "+route.Pattern] = tool
		}
	}
	return bound, unresolved
}
