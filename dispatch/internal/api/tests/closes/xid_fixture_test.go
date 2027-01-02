//go:build testhooks

package closes_test

import (
	"github.com/cybermonklabs/legion/dispatch/internal/xidwindowtest"
)

const xidProject = "XID"

func xidSpec(seed uint64) (string, []string) { return xidwindowtest.XidSpec(xidProject, seed) }
