//go:build !testhooks

package api

func renderOpenAPIHooks() ([]OpenAPIFile, error) { return nil, nil }

func servedOpenAPIRoutes(routes []apiRoute) []apiRoute { return routes }
