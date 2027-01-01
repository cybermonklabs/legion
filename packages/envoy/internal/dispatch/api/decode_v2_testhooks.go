//go:build testhooks

package api

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
)

func decodeV2Request(r *http.Request, route core.ApiRoute) (*http.Request, error) {
	decoder, err := usecases.NewV2Decoder(route)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", route.Method, route.Pattern, err)
	}
	r, err = decoder.ReadQuery(r)
	if err != nil {
		return r, err
	}
	return decoder.ReadBody(r)
}
