package requestkit

import (
	"encoding/json"
	"errors"

	"reflect"
)

type CapabilityCheckRequest struct {
	Command string                     `json:"command" required:"true"`
	Targets map[string]string          `json:"targets,omitempty" nullable:"false"`
	Policy  map[string]json.RawMessage `json:"policy,omitempty" nullable:"false"`
}

func (request *CapabilityCheckRequest) UnmarshalJSON(data []byte) error {
	type plain CapabilityCheckRequest
	err := json.Unmarshal(data, (*plain)(request))
	var mistyped *json.UnmarshalTypeError
	if errors.As(err, &mistyped) && mistyped.Type == reflect.TypeFor[map[string]json.RawMessage]() {
		mistyped.Type = reflect.MapOf(reflect.TypeFor[string](), reflect.TypeFor[any]())
	}
	return err
}
