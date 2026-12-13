package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) projectMetadataPool(r *http.Request, key string) (*store.Pool, string, error) {
	system := s.deps.System
	if system == nil || system.Pool == nil {
		return nil, "", errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	return system.Pool, key, nil
}

func isProjectMetadataRoute(route *apiRoute) bool {
	return strings.Contains(route.Pattern, "/projects/{key}/privacy")
}
