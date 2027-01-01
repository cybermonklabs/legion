//go:build testhooks

package issues

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"

// This name goes when its last user names it in platform/routing.
const DefaultListLimitForTest = routing.DefaultListLimit
