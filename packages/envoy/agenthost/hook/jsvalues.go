package hook

import (
	"math"
	"regexp"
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

var isoDate = regexp.MustCompile(`^([+-][0-9]{6}|[0-9]{4})(?:-([0-9]{2})(?:-([0-9]{2}))?)?(?:[Tt ]([0-9]{2}):([0-9]{2})(?::([0-9]{2})(?:\.([0-9]+))?)?([Zz]|[+-][0-9]{2}:[0-9]{2})?)?$`)

func jsDateParse(value any) float64 {
	parts := isoDate.FindStringSubmatch(jsString(value))
	if parts == nil {
		return math.NaN()
	}
	number := func(text string, fallback int) int {
		if text == "" {
			return fallback
		}
		n, _ := strconv.Atoi(text)
		return n
	}
	year, err := strconv.Atoi(parts[1])
	if err != nil || parts[1] == "-000000" {
		return math.NaN()
	}
	month, day := number(parts[2], 1), number(parts[3], 1)
	hour, minute, second := number(parts[4], 0), number(parts[5], 0), number(parts[6], 0)
	if month < 1 || month > 12 || day < 1 || day > 31 || hour > 24 || minute > 59 || second > 59 {
		return math.NaN()
	}
	if hour == 24 && (minute != 0 || second != 0) {
		return math.NaN()
	}
	milli := 0
	if fraction := parts[7]; fraction != "" {
		fraction = (fraction + "00")[:3]
		milli, _ = strconv.Atoi(fraction)
	}
	location := time.UTC
	switch zone := parts[8]; {
	case zone == "" && parts[4] != "":
		location = time.Local
	case len(zone) == 6:
		offset := (number(zone[1:3], 0)*60 + number(zone[4:6], 0)) * 60
		if zone[0] == '-' {
			offset = -offset
		}
		location = time.FixedZone("", offset)
	}
	at := time.Date(year, time.Month(month), day, hour, minute, second, milli*int(time.Millisecond), location)
	return float64(at.UnixMilli())
}

func jsISOString(ms float64) string {
	return time.UnixMilli(int64(ms)).UTC().Format("2006-01-02T15:04:05.000Z")
}
