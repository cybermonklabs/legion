//go:build testhooks

package apitest

import (
	"encoding/json"
)

const (
	HiddenAncestorsProject = "HIDE"
	ParkedBelowTheHidden   = "Cobalt anchor parked"
)

func JsonOf(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}
