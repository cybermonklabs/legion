package core

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func replayedAnswer(form apirefusal.Form, status int, stored []byte, kept *apirefusal.ProblemRepresentation) (body []byte, problem bool, err error) {
	if kept != nil {
		restored, err := kept.Restore(status, stored)
		if err != nil {
			return nil, false, fmt.Errorf("restore a kept problem: %w", err)
		}
		return restored, true, nil
	}
	if status/100 == 2 || form != apirefusal.V2Problem {
		return stored, false, nil
	}
	var parsed apirefusal.ErrorBody
	if json.Unmarshal(stored, &parsed) != nil || parsed.Code == "" {
		return stored, false, nil
	}
	code, _ := apicode.ByName(parsed.Code)
	restated, err := apirefusal.ProblemOf(parsed.Code, apirefusal.Title(code, status), status, stored)
	if err != nil {
		return stored, false, nil
	}
	return restated, true, nil
}
