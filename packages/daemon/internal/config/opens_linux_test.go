package config

import (
	"testing"

	"github.com/sjawhar/envoy/testopen"
)

// opensOf is the open-watch of paths (testopen.Watch): whether any was opened since the last
// answer, or the error that says the watch went blind.
func opensOf(t *testing.T, paths ...string) func() (bool, error) {
	t.Helper()
	return testopen.Watch(t, paths...).Opened
}
