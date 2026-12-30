//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func DeclaredAbsent(name string) []asof.AbsentField {
	return Declared(name).AbsentFields
}
