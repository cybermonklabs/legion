package config

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testopen"
)

func opensOf(t *testing.T, paths ...string) func() (bool, error) {
	t.Helper()
	return testopen.Watch(t, paths...).Opened
}
