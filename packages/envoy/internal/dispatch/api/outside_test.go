// Package api_test holds no test. It imports what the tests inside package api need in their program
// and cannot import themselves, because it imports api.
package api_test

import (
	// The server that package app composes, for composedServer.
	_ "github.com/sjawhar/envoy/internal/dispatch/api/composedtest/register"
)
