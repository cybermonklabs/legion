package wirekit

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var JSONBodyHoldsNULRefusal = apicode.Refusal{Condition: apicode.JSONBodyHoldsNUL, Code: apicode.NULCharacter}

var HandlerJSONBodyRefusals = []apicode.Refusal{
	{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
	apicode.JSONBodyInvalidRefusal,
	{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
	JSONBodyHoldsNULRefusal,
	{Condition: apicode.JSONBodyUnreadable, Code: apicode.RequestBodyUnreadable},
}
