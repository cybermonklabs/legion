package copyrules

import (
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestThePackageLinksNoNATSModule(t *testing.T) {
	t.Parallel()
	info, ok := debug.ReadBuildInfo()
	require.True(t, ok, "UNKNOWN: this test binary carries no build information, so it cannot say which modules the package links")
	var modules []string
	for _, module := range info.Deps {
		modules = append(modules, module.Path)
	}
	require.Contains(t, modules, "github.com/stretchr/testify", "UNKNOWN: the build information lists %q and not testify, which this test links, so it does not list each module the binary links", modules)
	nats := slices.DeleteFunc(slices.Clone(modules), func(path string) bool { return !strings.HasPrefix(path, "github.com/nats-io/") })
	require.Empty(t, nats, "the package or a package it imports links a NATS module")
}
