package access

import (
	"maps"

	"net/url"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/nuljson"
)

func UnstorableQuery(raw string) *apicode.Refused {
	if strings.IndexByte(raw, '%') < 0 && text.Storable(raw) {
		return nil
	}
	query, _ := url.ParseQuery(raw)
	for _, name := range slices.Sorted(maps.Keys(query)) {
		field := "query parameter " + nuljson.NulEscaped(name)
		if refusal := core.UnstorableText(field, name); refusal != nil {
			return refusal
		}
		for _, value := range query[name] {
			if refusal := core.UnstorableText(field, value); refusal != nil {
				return refusal
			}
		}
	}
	return nil
}
