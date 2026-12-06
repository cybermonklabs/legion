package api

import "strings"

// RequestMetricRoutes is every real API route's method, pattern and caller class when no
// credential is presented. The external metrics test uses the existing full broker rig.
func RequestMetricRoutes() [][3]string {
	var rows [][3]string
	for _, route := range routes() {
		class := "unauthenticated"
		if route.Handler.auth == authNone && route.Pattern != "/v1/launcher-credentials/token" {
			class = "public"
		}
		rows = append(rows, [3]string{route.Method, route.Pattern, class})
	}
	return rows
}

// EdgeMetricRoutes is every method and pattern RegisterEdge mounts, from its own inventory.
func EdgeMetricRoutes() [][2]string {
	var rows [][2]string
	for pattern := range edgeRoutes {
		method, path, _ := strings.Cut(pattern, " ")
		rows = append(rows, [2]string{method, path})
	}
	return rows
}
