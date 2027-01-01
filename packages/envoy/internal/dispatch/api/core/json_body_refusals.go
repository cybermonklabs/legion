package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

var (
	JSONBodyInvalidRefusal  = apicode.Refusal{Condition: apicode.JSONBodyInvalid, Code: apicode.InvalidJSON}
	JSONBodyHoldsNULRefusal = apicode.Refusal{Condition: apicode.JSONBodyHoldsNUL, Code: apicode.NULCharacter}
)

var HandlerJSONBodyRefusals = []apicode.Refusal{
	{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
	JSONBodyInvalidRefusal,
	{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
	JSONBodyHoldsNULRefusal,
	{Condition: apicode.JSONBodyUnreadable, Code: apicode.RequestBodyUnreadable},
}
