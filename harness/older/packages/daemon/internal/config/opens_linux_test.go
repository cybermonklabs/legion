package config

import (
	"testing"

	"github.com/sjawhar/envoy/testopen"
)

func opensOf(t *testing.T, paths ...string) func() (bool, error) {
	t.Helper()
	return testopen.Watch(t, paths...).Opened
}
