//go:build testhooks

package statekit

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

// RefuseUndeclaredMembers is DecodeJSONTestHook's refusal on its own, for a test hook that reads
// its body itself and decodes it after: it answers the error naming the top-level members of body
// that value's type does not declare, and nil when it declares them all.
func RefuseUndeclaredMembers(value any, body []byte) error {
	if undeclared := wirekit.UndeclaredMembers(value, body); len(undeclared) > 0 {
		return wirekit.Errorf(apicode.InvalidJSON, "the hook does not take: %s", strings.Join(undeclared, ", "))
	}
	return nil
}
