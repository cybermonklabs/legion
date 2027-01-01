//go:build testhooks

package issues

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// This name goes when its last user names it in platform/routing.
const DefaultListLimitForTest = routing.DefaultListLimit
