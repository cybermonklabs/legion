package api

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// experimentDuration is the exact decimal number of milliseconds on the wire.
type experimentDuration json.Number

func experimentMilliseconds(milliseconds, remainingNanoseconds uint64) experimentDuration {
	whole := strconv.FormatUint(milliseconds, 10)
	if remainingNanoseconds == 0 {
		return experimentDuration(whole)
	}
	return experimentDuration(whole + strings.TrimRight(fmt.Sprintf(".%06d", remainingNanoseconds), "0"))
}

func (duration experimentDuration) MarshalJSON() ([]byte, error) {
	return json.Marshal(json.Number(duration))
}

func (duration *experimentDuration) UnmarshalJSON(data []byte) error {
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return err
	}
	*duration = experimentDuration(number)
	return nil
}

func (experimentDuration) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"type":"number","minimum":0}`), nil
}

func (experimentDuration) InlineJSONSchema() {}
