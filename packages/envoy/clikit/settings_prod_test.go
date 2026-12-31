//go:build !testhooks

package clikit_test

import (
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

func TestLookupInAReleaseBuildNeverPanics(t *testing.T) {
	settings := clikit.NewSettings(func(name string) (string, bool) { return name, true })
	if value, ok := settings.Lookup("TOOL_URL"); value != "TOOL_URL" || !ok {
		t.Fatalf("lookup = %q, %t", value, ok)
	}
}
