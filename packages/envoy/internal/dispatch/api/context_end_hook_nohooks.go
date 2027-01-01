//go:build !testhooks

package api

import "net/http"

func (*server) routeOwnHandler(handler http.HandlerFunc) http.HandlerFunc { return handler }
