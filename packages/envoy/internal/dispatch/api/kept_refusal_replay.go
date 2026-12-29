package api

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func replayedBody(form apirefusal.Form, status int, stored []byte) []byte {
	if status/100 == 2 || form != apirefusal.V2Problem {
		return stored
	}
	var parsed apirefusal.ErrorBody
	if json.Unmarshal(stored, &parsed) != nil || parsed.Code == "" {
		return stored
	}
	code, _ := apicode.ByName(parsed.Code)
	problem, err := apirefusal.ProblemOf(parsed.Code, apirefusal.Title(code, status), status, stored)
	if err != nil {
		return stored
	}
	return problem
}
