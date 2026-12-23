//go:build !race

package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
)

// firstJSONDifference is the first path, in document order with an object's keys in byte order,
// at which the JSON answers got and want hold different values, with the two values there.
func firstJSONDifference(got, want []byte) string {
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		return fmt.Sprintf("none: the answer is no JSON (%v)", err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		return fmt.Sprintf("none: the read below this change's answer is no JSON (%v)", err)
	}
	path, at, wanted := jsonDifference("$", a, b)
	if path == "" {
		return "none: the two answers hold the same values in other bytes"
	}
	describe := func(value any) string {
		encoded, _ := json.Marshal(value)
		return fmt.Sprintf("%.200s", encoded)
	}
	return fmt.Sprintf("%s (the server answers %s, the read below this change %s)", path, describe(at), describe(wanted))
}

// jsonDifference walks a and b together from path and answers the first path at which they
// differ, with the two values there, or "" where they hold the same values.
func jsonDifference(path string, a, b any) (string, any, any) {
	switch wanted := b.(type) {
	case map[string]any:
		got, isObject := a.(map[string]any)
		if !isObject {
			return path, a, b
		}
		keys := make([]string, 0, len(wanted)+len(got))
		for key := range wanted {
			keys = append(keys, key)
		}
		for key := range got {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			if differs, at, want := jsonDifference(path+"."+key, got[key], wanted[key]); differs != "" {
				return differs, at, want
			}
		}
		return "", nil, nil
	case []any:
		got, isList := a.([]any)
		if !isList {
			return path, a, b
		}
		for index := range min(len(got), len(wanted)) {
			if differs, at, want := jsonDifference(fmt.Sprintf("%s[%d]", path, index), got[index], wanted[index]); differs != "" {
				return differs, at, want
			}
		}
		if len(got) != len(wanted) {
			return fmt.Sprintf("%s[%d]", path, min(len(got), len(wanted))), len(got), len(wanted)
		}
		return "", nil, nil
	default:
		if !reflect.DeepEqual(a, b) {
			return path, a, b
		}
		return "", nil, nil
	}
}
