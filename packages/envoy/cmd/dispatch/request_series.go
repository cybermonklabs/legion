package main

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/app"
)

func mountedMethods() []string {
	var methods []string
	for _, route := range app.DeclaredRoutes() {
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
