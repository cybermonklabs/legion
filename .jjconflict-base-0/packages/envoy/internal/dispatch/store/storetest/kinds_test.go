package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/statements/kindstest"
)

func TestAKindLeftInADatabaseOfOpenFailsItsTest(t *testing.T) {
	t.Parallel()
	kindstest.MustCheck(t, func(t testing.TB) string { return Open(t).Pool.Config().ConnString() })
}
