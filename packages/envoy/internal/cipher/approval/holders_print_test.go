package approval

import (
	"testing"

	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders (redacttest.PrintTest). The page's settings and the
// page hold the box only behind a pointer below their top level, which no printer follows, so each
// row prints one through a pointer and uses the pointer kind's own twins.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	for _, h := range []redacttest.Holder{
		{Name: "approval.Config", Kind: "pointer", Boxed: &Config{}},
		{Name: "approval.Page", Kind: "pointer", Boxed: &Page{}},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
