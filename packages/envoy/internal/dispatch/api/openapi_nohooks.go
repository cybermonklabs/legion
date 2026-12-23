//go:build !testhooks

package api

// renderOpenAPIHooks answers no document: the production build mounts no test hook, so it renders
// no test hooks' document, and RenderOpenAPI answers the two public ones alone.
func renderOpenAPIHooks() ([]OpenAPIFile, error) { return nil, nil }

// servedOpenAPIRoutes answers routes as they are: the production build mounts no test hook, so
// every mounted /api/v2 route is one the served document describes.
func servedOpenAPIRoutes(routes []apiRoute) []apiRoute { return routes }
