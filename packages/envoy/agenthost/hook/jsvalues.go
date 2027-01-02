package hook

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func jsGet(value any, key string) any {
	if object, ok := value.(hookkit.Object); ok {
		if got, present := object.Get(key); present {
			return got
		}
	}
	return hookkit.Undefined
}

func jsNullish(value any) bool {
	return value == nil || value == hookkit.Undefined
}

func jsString(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return v
	case float64:
		return hookkit.FormatJSNumber(v)
	case bool:
		return strconv.FormatBool(v)
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			if !jsNullish(item) {
				parts[i] = jsString(item)
			}
		}
		return strings.Join(parts, ",")
	case hookkit.Object:
		return "[object Object]"
	}
	return "undefined"
}

func jsNumber(value any) float64 {
	switch v := value.(type) {
	case nil:
		return 0
	case float64:
		return v
	case bool:
		if v {
			return 1
		}
		return 0
	case string:
		return hookkit.StringToNumber(v)
	case []any, hookkit.Object:
		return hookkit.StringToNumber(jsString(v))
	}
	return math.NaN()
}

func jsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	case []any, hookkit.Object:
		return true
	}
	return false
}

func jsStrictEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	}
	return a == hookkit.Undefined && b == hookkit.Undefined
}

func jsLess(a, b any) bool {
	x, xString := a.(string)
	y, yString := b.(string)
	if xString && yString {
		return hookkit.LessUTF16(x, y)
	}
	return jsNumber(a) < jsNumber(b)
}

func jsDateParse(value any) float64 {
	ms, _ := hookkit.ParseJSDate(jsString(value))
	return ms
}

func jsISOString(ms float64) string {
	return time.UnixMilli(int64(ms)).UTC().Format("2006-01-02T15:04:05.000Z")
}
