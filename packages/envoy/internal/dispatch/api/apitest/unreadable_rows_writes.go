//go:build testhooks

package apitest

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

func UnreadableRowKeyed(key string) http.Header {
	header := http.Header{}
	header.Set(contracts.IdempotencyKeyHeader, key)
	return header
}
