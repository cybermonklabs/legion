//go:build !testhooks

package api

// renderOpenAPIHooks answers no document: the production build mounts no test hook, so it renders
// no test hooks' document, and RenderOpenAPI answers the two public ones alone.
func renderOpenAPIHooks() ([]OpenAPIFile, error) { return nil, nil }
