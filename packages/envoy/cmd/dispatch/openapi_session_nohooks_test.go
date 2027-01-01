//go:build !testhooks

package main

import "testing"

func routesTakingNoSession(t *testing.T) map[string]bool {
	t.Helper()
	t.Fatal("the tests were built without -tags testhooks, so the route table that says which /api/v2 routes take no session is not in the build")
	return nil
}
