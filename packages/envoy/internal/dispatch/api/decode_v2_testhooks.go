//go:build testhooks

package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func decodeV2Request(r *http.Request, route core.ApiRoute) (*http.Request, error) {
	decoder, err := newV2Decoder(route)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", route.Method, route.Pattern, err)
	}
	r, err = decoder.readQuery(r)
	if err != nil {
		return r, err
	}
	return decoder.readBody(r)
}
