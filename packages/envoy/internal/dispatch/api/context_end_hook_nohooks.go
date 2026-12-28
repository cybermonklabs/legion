//go:build !testhooks

package api

import "net/http"

func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc { return route.Handler }
