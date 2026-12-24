package pmdoc

import (
	"maps"
	"math"
	"slices"

	"github.com/reearth/ygo/crdt"
)

func nonfiniteAttrNumber(n float64) bool { return math.IsNaN(n) || math.IsInf(n, 0) }

func jsonSafeAttrs(attrs map[string]any) map[string]any {
	for key, value := range attrs {
		if replacement, changed := jsonAttrValue(value); changed {
			attrs[key] = replacement
		}
	}
	return attrs
}

func jsonAttrValue(value any) (replacement any, changed bool) {
	switch v := value.(type) {
	case float64:
		return nil, nonfiniteAttrNumber(v)
	case float32:
		return nil, nonfiniteAttrNumber(float64(v))
	case []float64:
		for _, n := range v {
			if nonfiniteAttrNumber(n) {
				out := make([]any, len(v))
				for i, n := range v {
					if !nonfiniteAttrNumber(n) {
						out[i] = n
					}
				}
				return out, true
			}
		}
	case []any:
		var out []any
		for i, item := range v {
			if replacement, changed := jsonAttrValue(item); changed {
				if out == nil {
					out = slices.Clone(v)
				}
				out[i] = replacement
			}
		}
		if out != nil {
			return out, true
		}
	case map[string]any:
		if out := jsonAttrObject(v); out != nil {
			return out, true
		}
	case crdt.Attributes:
		if out := jsonAttrObject(v); out != nil {
			return out, true
		}
	case BlockValues:
		if out := jsonAttrObject(v); out != nil {
			return out, true
		}
	}
	return nil, false
}

func jsonAttrObject[M ~map[string]any](attrs M) M {
	var out M
	for key, value := range attrs {
		if replacement, changed := jsonAttrValue(value); changed {
			if out == nil {
				out = maps.Clone(attrs)
			}
			out[key] = replacement
		}
	}
	return out
}
