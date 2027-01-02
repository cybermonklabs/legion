package wirekit

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// JSONFaultText is routing.JSONFaultText.
func JSONFaultText(err error) string { return routing.JSONFaultText(err) }
