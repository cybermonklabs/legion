package core

import (
	"encoding/json"
	"strings"
)

func DecodeTriState[T any](raw json.RawMessage, null func() *T, parse func(json.RawMessage) (*T, error)) (*T, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		if null == nil {
			return nil, true, nil
		}
		return null(), true, nil
	}
	value, err := parse(raw)
	if err != nil {
		return nil, true, err
	}
	return value, true, nil
}
