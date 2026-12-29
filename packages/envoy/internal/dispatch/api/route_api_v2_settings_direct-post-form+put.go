package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/settings/direct-post-form", Caller: callerRule{Kind: callerSettings},
		Sight: sightOpenOnly,
		Description: "Set the form in which Dispatch sends an agent session a direct post: message or comment. " +
			"Every process follows it at its next send, with no restart; an attempt first tried before the change keeps the form it had. " +
			"Setting the form that stands changes nothing. A personal token that names no actor records its owner; " +
			"a bearer whose credential proves neither names its acting session in actor.",
		Handler:     s.putDirectPostForm,
		GoingExempt: goingWriteNoToolYet,
		Body:        requestBody{Kind: bodyJSON, Type: putDirectPostFormInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: directPostFormSettings{}},
		Scope:       scopeDeployment,
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, {Condition: apicode.SettingValueInvalid, Code: apicode.InvalidBody}},
	}
})
