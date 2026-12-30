package api

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type goingAPICall struct {
	Method string            `json:"method"`
	Path   string            `json:"path"`
	Query  map[string]string `json:"query,omitempty"`
	Body   json.RawMessage   `json:"body,omitempty"`
}

func (a *AgentListener) dispatchToolCall(
	ctx context.Context,
	request agentwire.CallRequest,
	caller resolvedCaller,
) (agentwire.CallAnswer, *agentwire.Error) {
	var none agentwire.CallAnswer
	call, refusal := goingAPIRead(request.Arguments)
	if refusal != nil {
		return none, refusal
	}
	operation, _, held := a.s.goingAPI.Match(call.Method, call.Path, nil)
	switch {
	case !held:
		return none, goingAgentRefusal(agentwire.CodeCallRefused,
			"%s %s is no operation of this Dispatch", call.Method, call.Path)
	case operation.Writes():
		return none, goingAgentRefusal(agentwire.CodeWriteNotApproved,
			"a change waits for the person: propose %s as a row of a plan", operation.Name)
	}
	return a.serveRead(ctx, caller, call.Path+goingAPIQueryString(operation, call.Query)), nil
}

func goingAPIRead(arguments json.RawMessage) (goingAPICall, *agentwire.Error) {
	var call goingAPICall
	if len(arguments) != 0 && json.Unmarshal(arguments, &call) != nil {
		return call, goingAgentRefusal(agentwire.CodeBadRequest, "a dispatch call's arguments must be a JSON object")
	}
	if call.Method == "" || !strings.HasPrefix(call.Path, "/") {
		return call, goingAgentRefusal(agentwire.CodeBadRequest, "a dispatch call names a method and a path of this Dispatch")
	}
	if strings.ContainsAny(call.Path, "?#") {
		return call, goingAgentRefusal(agentwire.CodeBadRequest, "a dispatch call's path carries no query: send the query of its own")
	}
	return call, nil
}

func goingAPIQueryString(operation goingapi.Operation, given map[string]string) string {
	values := url.Values{}
	takes := func(key string) bool {
		return slices.ContainsFunc(operation.Query, func(parameter goingapi.Parameter) bool {
			return parameter.Name == key
		})
	}
	for key, value := range operation.QueryDefaults {
		if takes(key) {
			values.Set(key, value)
		}
	}
	for key, value := range given {
		if takes(key) {
			values.Set(key, value)
		}
	}
	if len(values) == 0 {
		return ""
	}
	return "?" + values.Encode()
}
