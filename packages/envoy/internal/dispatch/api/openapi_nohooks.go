//go:build !testhooks

package api

func renderOpenAPIHooks() ([]OpenAPIFile, error) { return nil, nil }

func (s *server) servedOpenAPIRoutes(routes []apiRoute) []apiRoute { return routes }
