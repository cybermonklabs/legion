//go:build !testhooks

package api

// openAPIHookDocuments is how many test hooks' documents RenderOpenAPI renders in this build:
// none, since the production build mounts no hook (renderOpenAPIHooks).
const openAPIHookDocuments = 0
