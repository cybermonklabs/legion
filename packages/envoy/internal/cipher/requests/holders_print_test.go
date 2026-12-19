package requests

import (
	"testing"

	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders (redacttest.PrintTest). A Sweeper and the machines
// it sweeps hold the box only behind a pointer below their top level, which no printer follows, so
// each row prints one through a pointer and uses the pointer kind's own twins.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	for _, h := range []redacttest.Holder{
		{Name: "requests.Sweeper", Kind: "pointer", Boxed: &Sweeper{}},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
