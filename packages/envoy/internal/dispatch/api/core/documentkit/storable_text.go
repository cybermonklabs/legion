package documentkit

import (
	"maps"

	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func UnstorableForm(values map[string][]string) *apicode.Refused {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		for _, value := range values[name] {
			if refusal := core.UnstorableText(name, value); refusal != nil {
				return refusal
			}
		}
	}
	return nil
}
