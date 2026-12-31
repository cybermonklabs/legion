package api

import (
	"encoding/json"
	"fmt"
	"math/big"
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

// nanoseconds is the duration's exact whole nanoseconds, read from its decimal text with no float
// step, or nil where the text is not experimentMilliseconds's form: whole milliseconds and at most
// six decimals.
func (duration experimentDuration) nanoseconds() *big.Int {
	whole, fraction, _ := strings.Cut(string(duration), ".")
	if whole == "" || len(fraction) > 6 || strings.Trim(whole+fraction, "0123456789") != "" {
		return nil
	}
	nanoseconds, _ := new(big.Int).SetString(whole+fraction+strings.Repeat("0", 6-len(fraction)), 10)
	return nanoseconds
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
