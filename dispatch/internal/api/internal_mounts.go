package api

import (
	"net/http"
	"slices"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/refusalform"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
)

// InternalMount is a call under core.InternalPrefix whose handler package routes mounts itself, so no
// row states its facts. The document of the internal calls describes it from these.
type InternalMount struct {
	Programs    []core.Program
	Caller      routing.Caller
	Method      string
	Pattern     string
	Description string
	// Query is the one key of the query, which the call requires.
	Query, QueryDescription string
	Body, Answer, Redirect  string
	// Refusals are the codes of the handler and of its look at the caller.
	Refusals []apicode.Code
}

// RUMForward is the page's way to the RUM intake. It is a mount and no row, since it answers an
// agent's token as it answers nobody, with NO_IDENTITY, and no caller rule of a row does.
var RUMForward = InternalMount{
	Programs:         []core.Program{core.WebPage},
	Caller:           routing.Caller{Kind: routing.CallerBrowserSignIn},
	Method:           http.MethodPost,
	Pattern:          core.InternalPrefix + "/rum/forward",
	Description:      "Forwards a signed-in browser's RUM batch to the configured RUM intake.",
	Query:            "ddforward",
	QueryDescription: "The path and the query that the browser's RUM library sends to its intake: /api/v2/rum with the library's own keys, with no origin and no fragment.",
	Body:             "The batch as the library wrote it. Dispatch sends it on unread, with the request's Content-Type.",
	Answer:           "The intake took the batch. The answer has the intake's own status and no body.",
	Redirect:         "The intake answered with a redirect. The answer has the intake's own status, no Location and no body. Dispatch does not follow it.",
	Refusals: []apicode.Code{
		apicode.NoIdentity, apicode.SigninUnavailable, apicode.IdentityError,
		apicode.RUMDisabled, apicode.InvalidQuery, apicode.RequestTooLarge, apicode.RequestBodyUnreadable,
		apicode.RUMIntakeRefused, apicode.RUMIntakeUnavailable,
	},
}

func internalMounts() []InternalMount { return []InternalMount{RUMForward} }

func (mount InternalMount) operation(e *openAPIEmitter) (*openapi31.Operation, error) {
	var problem dispatchwire.Problem
	refusal, err := e.schema(problem)
	if err != nil {
		return nil, err
	}
	codes := map[string]any{}
	for _, code := range mount.Refusals {
		codes[code.Name()] = CodeStatus(code)
	}
	operation := &openapi31.Operation{}
	operation.WithID(OperationID(mount.Method, mount.Pattern))
	operation.WithDescription(mount.Description)
	operation.WithMapOfAnything(map[string]any{
		"x-auth": requestkit.CallerRuleAuth(mount.Caller), "x-programs": slices.Clone(mount.Programs), "x-refusal-codes": codes,
	})
	query := (&openapi31.Parameter{Name: mount.Query, In: openapi31.ParameterInQuery, Schema: map[string]any{"type": "string"}}).
		WithRequired(true).WithDescription(mount.QueryDescription)
	operation.Parameters = []openapi31.ParameterOrReference{{Parameter: query}}
	body := (&openapi31.RequestBody{Content: map[string]openapi31.MediaType{"*/*": {}}}).WithRequired(true).WithDescription(mount.Body)
	operation.RequestBody = &openapi31.RequestBodyOrReference{RequestBody: body}
	responses := &openapi31.Responses{}
	responses.WithMapOfResponseOrReferenceValuesItem("2XX", openapi31.ResponseOrReference{
		Response: (&openapi31.Response{Headers: openAPIAnswerHeaders()}).WithDescription(mount.Answer)})
	if mount.Redirect != "" {
		responses.WithMapOfResponseOrReferenceValuesItem("3XX", openapi31.ResponseOrReference{
			Response: (&openapi31.Response{Headers: openAPIAnswerHeaders()}).WithDescription(mount.Redirect)})
	}
	responses.WithDefault(refusalResponse(refusalform.ProblemContentType, refusal, problemRefusalDescription))
	operation.Responses = responses
	return operation, nil
}
