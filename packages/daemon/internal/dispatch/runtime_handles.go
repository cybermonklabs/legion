package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/engineevent"
)

func (c *HTTPClient) RuntimeHandle(ctx context.Context, handle string) (engineevent.EngineRuntimeHandle, error) {
	var work engineevent.EngineRuntimeHandle
	if err := c.request(ctx, http.MethodGet, "/api/v2/runtime-handles/"+url.PathEscape(handle), nil, &work); err != nil {
		return engineevent.EngineRuntimeHandle{}, fmt.Errorf("read runtime handle %s: %w", handle, err)
	}
	return work, nil
}
