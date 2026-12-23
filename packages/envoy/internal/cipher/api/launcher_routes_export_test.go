package api

// LauncherRoutes is the method and pattern of every row of routes() that launcherAuth serves, in
// the table's order.
func LauncherRoutes() [][2]string {
	var rows [][2]string
	for _, route := range routes() {
		if route.Handler.auth == authLauncher {
			rows = append(rows, [2]string{route.Method, route.Pattern})
		}
	}
	return rows
}
