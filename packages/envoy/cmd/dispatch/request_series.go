package main

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// mountedMethods are the methods the router mounts a route under (api.DeclaredRoutes), with HEAD
// beside GET, which net/http serves on every GET pattern: every other method is the request
// series' accesslog.OtherMethod.
func mountedMethods() []string {
	var methods []string
	for _, route := range api.DeclaredRoutes() {
		if route.Method != "" && !slices.Contains(methods, route.Method) {
			methods = append(methods, route.Method)
		}
	}
	if slices.Contains(methods, http.MethodGet) && !slices.Contains(methods, http.MethodHead) {
		methods = append(methods, http.MethodHead)
	}
	slices.Sort(methods)
	return methods
}
