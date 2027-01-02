package wirekit

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// JSONFaultText is apicode.JSONFaultText.
func JSONFaultText(err error) string { return apicode.JSONFaultText(err) }
