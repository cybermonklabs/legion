//go:build testhooks

package api

import "github.com/swaggest/openapi-go/openapi31"

// openAPIHookRefusalLayer is what the /api/v2 document's description said of the test hooks among
// the layers whose refusal codes no operation lists (beside the router's guards and a server built
// with no store). The public documents hold no hook, so these words left them; they are the hooks'
// own document's to say.
const openAPIHookRefusalLayer = "the test hooks (SLOW_WRITE_CUT_OFF)"

// openAPIHookRoutes names every route of version the table mounts only with
// Deps.TestHooks.Enabled, read as the difference between the two tables rather than listed, so a
// hook added to routes() is named without this file being touched.
func openAPIHookRoutes(version apiVersion) map[string]bool {
	served := map[string]bool{}
	for _, route := range openAPIRoutes(version) {
		served[route.Method+" "+route.Pattern] = true
	}
	hooks := map[string]bool{}
	for _, route := range servedAt(version, (&server{deps: Deps{TestHooks: TestHooks{Enabled: true}}}).routes()) {
		name := route.Method + " " + route.Pattern
		if !served[name] {
			hooks[name] = true
		}
	}
	return hooks
}

// markTestHook marks a hook's operation x-test-hook, so a reader of a document that describes the
// hooks can tell a hook's operation from a route's.
func markTestHook(operation *openapi31.Operation) {
	operation.WithMapOfAnythingItem("x-test-hook", true)
}
