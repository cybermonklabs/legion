package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	v2routes "github.com/sjawhar/envoy/internal/dispatch/routes/v2"
)

// FollowsTheCases reports whether the layers that every route shares refuse the route's requests in
// the codes of the cases that many routes meet (apicode.Condition). Each /api/v2 route that they
// decode does once it stands in its final form (v2routes.FollowsTheCases). The internal address of a
// route answers as its public one, and the entry of a case as the route with cases does.
func (route ApiRoute) FollowsTheCases() bool {
	method, pattern := route.KeyedAddress()
	if route.CaseOf != (RowAddress{}) {
		method, pattern = route.CaseOf.Method, route.CaseOf.Pattern
	}
	return route.V2Bound() && strings.HasPrefix(pattern, VersionPrefix(ApiV2)) && v2routes.FollowsTheCases(method+" "+pattern)
}

// NamesTheInput reports whether a refusal of the route can name the value that does not fit
// (routing.InputRefusedBody): each where the layers of the route follow the cases, and the route's own one
// where it declares InvalidInput.
func (route ApiRoute) NamesTheInput() bool {
	return route.FollowsTheCases() || route.Version == ApiV2 && slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool {
		return refusal.Code.Name() == apicode.InvalidInput.Name()
	})
}

// AsOfDescription is what the document says of as_of at the route (routing.AsOfDescription).
func (route ApiRoute) AsOfDescription() string {
	malformed := apicode.InvalidAsOf
	if route.FollowsTheCases() {
		malformed = apicode.SharedLayerCode(malformed)
	}
	return routing.AsOfDescription(route.Read, route.AbsentFields, malformed.Name())
}

// CalledRoute is the route whose address the request called, and nil where no route is mounted.
func CalledRoute(ctx context.Context) *ApiRoute {
	route, _ := MountedRoute(ctx)
	return route
}

// SharedLayerRefusal is err as a layer that every route shares answers it at the route called. One that
// follows the cases answers the code of the case (apicode.SharedLayerCode), with err's words and its
// Input. Every other route, and a request of no route, is answered err.
func SharedLayerRefusal(called *ApiRoute, err error) error {
	var refusal *apicode.Refused
	if called == nil || !called.FollowsTheCases() || !errors.As(err, &refusal) {
		return err
	}
	followed := *refusal
	if followed.Code = apicode.SharedLayerCode(refusal.Code); followed.Code == refusal.Code {
		return err
	}
	return &followed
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
