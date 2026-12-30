// Package toolargs decodes built-in tool arguments without a dependency on the harness.
package toolargs

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Required reports the first required argument that is missing, or an empty string.
type Required interface{ Missing() string }

// Decode refuses arguments that do not fit T or leave a required field unset.
func Decode[T Required](args json.RawMessage) (T, error) {
	var v T
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, fmt.Errorf("the arguments do not fit the tool: %w", err)
	}
	if name := v.Missing(); name != "" {
		return v, fmt.Errorf("the arguments miss %s", name)
	}
	return v, nil
}
