//go:build !linux

package launcher

import "testing"

func requireNamespaceParents(t *testing.T) { t.Helper() }
