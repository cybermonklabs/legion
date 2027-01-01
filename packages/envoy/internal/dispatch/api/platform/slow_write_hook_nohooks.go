//go:build !testhooks

package platform

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"net/http"
)

func (s *Server) Slowed(handler http.HandlerFunc) http.HandlerFunc { return handler }

func SlowWriteLayerCodes() []apicode.Code { return nil }
