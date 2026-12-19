package ciphertest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders (redacttest.PrintTest). The rig and its settings
// hold the box only behind a pointer below their top level, which no printer follows, so each row
// prints one through a pointer and uses the pointer kind's own twins.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	for _, h := range []redacttest.Holder{
		{Name: "ciphertest.Rig", Kind: "pointer", Boxed: &Rig{}},
		{Name: "ciphertest.rigConfig", Kind: "pointer", Boxed: &rigConfig{}},
		{Name: "ciphertest.providerConfig", Kind: "pointer", Boxed: &providerConfig{}},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
