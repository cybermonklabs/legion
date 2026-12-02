//go:build testhooks

package api

import (
	"strings"
	"testing"
)

// A test hook is a route a deployment may leave out, so each document marks each one and nothing
// else: a client generated from it keeps the hooks out of the API it offers, and a hook that lost
// its mark would be offered as an ordinary route. Each version serves each hook baseHookRoutes
// names, /api/v2 at /api/v2/_test/....
func TestOpenAPIDocumentMarksEveryTestHookAndNothingElse(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		_, document := readOpenAPI(t, version)
		marked := map[string]bool{}
		for pattern, item := range document.Paths {
			for method, operation := range item {
				if operation.TestHook {
					marked[strings.ToUpper(method)+" "+pattern] = true
				}
			}
		}
		hooks := openAPIHookRoutes(version)
		requireRouteNames(t, "the test hooks the table mounts with Deps.TestHooks.Enabled and not without", hooks, testHookNamesAt(version))
		for name := range hooks {
			if !marked[name] {
				t.Errorf("%s is a test hook and its operation carries no x-test-hook", name)
			}
		}
		for name := range marked {
			if !hooks[name] {
				t.Errorf("%s carries x-test-hook and is no test hook", name)
			}
		}
	})
}
