package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders (redacttest.PrintTest). The routes' dependencies and
// their server hold the box only behind a pointer below their top level, which no printer follows,
// so each row prints one through a pointer and uses the pointer kind's own twins.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	for _, h := range []redacttest.Holder{
		{Name: "api.Deps", Kind: "pointer", Boxed: &Deps{}},
		{Name: "api.server", Kind: "pointer", Boxed: &server{}},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
