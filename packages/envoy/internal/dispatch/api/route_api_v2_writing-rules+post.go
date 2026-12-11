package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/writing-rules", Auth: authAny,
		AuthBeforeDecode: true,
		Description:      "The written rules for the proposed write {route, body}: reader is the person the target route's Writing.Reader selects, and text is the frozen plain-words skill and its references, followed by configured extra rules. Applies the target write's access checks before returning its reader or rules. Writes no text, record or event and calls no model. Authentication precedes body decoding.",
		Handler:          s.postWritingRules,
		Resource:         "writing-rules", Kind: kindComputation,
		// The computation has no addressed owner of its own. It authorizes the target before reading its rules.
		Scope:     scopeNoWrite,
		Body:      requestBody{Kind: bodyJSON, Type: writingRulesInput{}},
		BodyLimit: routeBodyLimit{writingRulesLimit, errWritingRulesTooLarge},
		Shape:     routeShape{Status: http.StatusOK, Response: writingRulesResponse{}},
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal},
	}
})
