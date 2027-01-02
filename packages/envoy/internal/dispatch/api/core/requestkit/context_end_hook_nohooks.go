//go:build !testhooks

package requestkit

import (
	"net/http"
)

func (*Server) RouteOwnHandler(handler http.HandlerFunc) http.HandlerFunc { return handler }
