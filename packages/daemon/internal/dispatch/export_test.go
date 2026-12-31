package dispatch

import (
	"context"
	"net/http"
)

func ObserveWire(c *HTTPClient, encode func(any) ([]byte, error), decode func([]byte, any) error) {
	c.encode, c.decode = encode, decode
}

func ReadPath[T any](ctx context.Context, c *HTTPClient, path string) (T, error) {
	var answer T
	err := c.request(ctx, http.MethodGet, path, nil, &answer)
	return answer, err
}
