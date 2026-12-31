package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

var HandlerJSONBodyRefusals = []apicode.Refusal{
	{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
	{Condition: apicode.JSONBodyInvalid, Code: apicode.InvalidJSON},
	{Condition: apicode.JSONBodyTooLarge, Code: apicode.RequestTooLarge},
	{Condition: apicode.JSONBodyHoldsNUL, Code: apicode.NULCharacter},
}
