//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func CodeAnsweredOn(api string, code apicode.Code) (int, string) {
	if api == "/api/v1" {
		return code.V1Status(), code.V1Name()
	}
	return code.Status(), code.Name()
}
