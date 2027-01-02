package core

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	v2routes "github.com/sjawhar/envoy/internal/dispatch/routes/v2"
)

// FollowsTheCases reports whether the address that the request called follows the cases that many routes
// meet: a refusal goes out there in the code of its case (apicode.Condition, refusalform.V2Cases). Of
// the addresses that the decoder reads, each one under InternalPrefix does, and each public one that
// has no file in a folder of old routes (v2routes.FollowsTheCases).
func (route ApiRoute) FollowsTheCases() bool {
	method, pattern := route.CalledAddress()
	return route.V2Bound() && (atInternal(pattern) || v2routes.FollowsTheCases(method+" "+pattern))
}

// NamesTheInput reports whether a refusal of the route can name the value that does not fit
// (routing.InputRefusedBody): each where the address follows the cases, and the route's own one where
// it declares InvalidInput.
func (route ApiRoute) NamesTheInput() bool {
	return route.FollowsTheCases() || route.Version == ApiV2 && slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool {
		return refusal.Code.Name() == apicode.InvalidInput.Name()
	})
}

// AsOfDescription is what the document says of as_of at the route (routing.AsOfDescription).
func (route ApiRoute) AsOfDescription() string {
	malformed := apirefusal.CodeIn(route.RefusalFormForAPI(), apicode.InvalidAsOf)
	return routing.AsOfDescription(route.Read, route.AbsentFields, malformed.Name())
}

// MistypedMember is the path of the member that err, a fault of json.Unmarshal, names, and empty where
// it names none.
func MistypedMember(err error) string {
	var mistyped *json.UnmarshalTypeError
	if !errors.As(err, &mistyped) {
		return ""
	}
	return mistyped.Field
}
