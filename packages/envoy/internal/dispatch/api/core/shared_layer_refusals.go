package core

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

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

// UnknownName is the code with which the route refuses a name in its address that no thing has. named is
// false where wildcard is no such name: the write that carries it makes the thing, or the route declares
// no refusal of an unknown one. It is false at an old address too, which keeps the codes of before.
func (route ApiRoute) UnknownName(wildcard string) (code apicode.Code, named bool) {
	if !route.FollowsTheCases() {
		return code, false
	}
	switch {
	case wildcard == "id" && route.IDs != nil:
		code = route.IDs.NotFound
	case wildcard == "block_id" && route.IDs != nil:
		code = route.IDs.BlockNotFound
	case wildcard == "key" && strings.Contains(route.Pattern, "/issues/{key}"):
		code = apicode.IssueNotFound
	case wildcard == "key" && strings.Contains(route.Pattern, "/projects/{key}"):
		code = apicode.ProjectNotFound
	case wildcard == "run", wildcard == "task", wildcard == "receipt":
		code = apicode.RunReportMissing
	case wildcard == "event_id":
		code = apicode.UnsubscribeRequestNotFound
	}
	return code, route.Declares(code)
}

// Declares reports whether code is among the refusals that the row states.
func (route ApiRoute) Declares(code apicode.Code) bool {
	return slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == code })
}

func undecodedJSONBody(body []byte, into any, err error) error {
	refusal := InvalidJSONBody(err)
	if refused, ok := errors.AsType[*apicode.Refused](refusal); ok && refused.Input == "" {
		refused.Input = routing.RefusedMember(body, reflect.TypeOf(into).Elem())
	}
	return refusal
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
