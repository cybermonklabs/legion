// Package credentialrequests declares the operations on a person's credential requests: what the
// secrets broker holds for that person to decide.
package credentialrequests

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("credential-requests", routing.Policy{
	Resource: "credential-requests", Versions: routing.OnlyV2,
})
