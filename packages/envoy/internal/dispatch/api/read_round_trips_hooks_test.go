//go:build testhooks

package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	newStatementArguments = func(testing.TB) statementArguments { return storetest.NewLargeArguments() }
	forgetDisplayTrees = func(testing.TB) { pmdoc.ForgetDisplayTreesForTest() }
	largeArgumentBytes = store.LargeArgumentBytesForTest
}
