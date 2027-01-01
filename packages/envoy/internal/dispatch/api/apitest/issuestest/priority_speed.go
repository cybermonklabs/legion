//go:build testhooks

package issuestest

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

func SpeedLiterals(t *testing.T, arguments []any) string {
	t.Helper()
	if len(arguments) == 0 {
		return ""
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	literals := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		if raw, ok := argument.(json.RawMessage); ok {
			argument = []byte(raw)
		}
		switch value := argument.(type) {
		case string:
			literals = append(literals, quote(value))
		case bool:
			literals = append(literals, strconv.FormatBool(value))
		case int:
			literals = append(literals, strconv.Itoa(value))
		case []string:
			if value == nil {
				literals = append(literals, "null")
				continue
			}
			if len(value) == 0 {
				literals = append(literals, "'{}'")
				continue
			}
			elements := make([]string, 0, len(value))
			for _, element := range value {
				elements = append(elements, quote(element))
			}
			literals = append(literals, "array["+strings.Join(elements, ", ")+"]")
		case []int16:
			elements := make([]string, 0, len(value))
			for _, element := range value {
				elements = append(elements, strconv.Itoa(int(element)))
			}
			literals = append(literals, "'{"+strings.Join(elements, ",")+"}'")
		case *string:
			if value == nil {
				literals = append(literals, "null")
				continue
			}
			literals = append(literals, quote(*value))
		case []byte:
			if value == nil {
				literals = append(literals, "null")
				continue
			}
			if !json.Valid(value) {
				t.Fatalf("write %q as a literal: only a JSON document is written", value)
			}
			literals = append(literals, quote(string(value)))
		case *time.Time:
			if value == nil {
				literals = append(literals, "null")
				continue
			}
			literals = append(literals, quote(value.Format(time.RFC3339Nano)))
		case time.Time:
			literals = append(literals, quote(value.Format(time.RFC3339Nano)))
		default:
			t.Fatalf("write a %T as a literal: no literal is written for it", argument)
		}
	}
	return "(" + strings.Join(literals, ", ") + ")"
}
