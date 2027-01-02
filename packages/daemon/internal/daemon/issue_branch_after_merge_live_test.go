//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
)

type clientOutcome struct {
	OK      bool              `json:"ok"`
	Answer  json.RawMessage   `json:"answer"`
	Error   string            `json:"error"`
	Status  int               `json:"status"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Methods []string          `json:"methods"`
	Told    []json.RawMessage `json:"told"`
}

func (o clientOutcome) String() string {
	if o.OK {
		return "answered " + string(o.Answer)
	}
	return fmt.Sprintf("threw %s %d %s: %s", o.Error, o.Status, o.Code, o.Message)
}
