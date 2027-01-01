package requestkit

import (
	"encoding/json"

	"fmt"

	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func RouteUsesControllerRule(route core.ApiRoute) bool {
	return RouteWrites(route) && CallerRuleAlternative(route.Caller) == routing.ControllerRule
}

// DecodeFileUpload reads the members of a step whose call sends them as the fields of a multipart
// form, beside its file.
func DecodeFileUpload(route *core.ApiRoute, data []byte) (*core.V2Request, error) {
	decoded := &core.V2Request{BodyRead: true}
	if err := json.Unmarshal(data, &decoded.Members); err != nil {
		return nil, fmt.Errorf("read the members of an upload: %w", err)
	}
	fields := make(map[string][]string, len(decoded.Members))
	for name, value := range decoded.Members {
		text := string(value)
		_ = json.Unmarshal(value, &text)
		fields[name] = []string{text}
	}
	var err error
	decoded.Body, err = DecodeUploadForm(reflect.TypeOf(route.Body.Type), fields)
	return decoded, err
}
