package api

func LauncherRoutes() [][2]string {
	var rows [][2]string
	for _, route := range routes() {
		if route.Handler.auth == authLauncher {
			rows = append(rows, [2]string{route.Method, route.Pattern})
		}
	}
	return rows
}
