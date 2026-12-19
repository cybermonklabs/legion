package oauth

import (
	"testing"

	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders (redacttest.PrintTest). The provider's settings and
// the provider hold the box only behind a pointer below their top level, which no printer follows,
// so each row prints one through a pointer and uses the pointer kind's own twins.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	for _, h := range []redacttest.Holder{
		{Name: "oauth.ExchangeConfig", Kind: "pointer", Boxed: &ExchangeConfig{}},
		{Name: "oauth.exchangeTypes", Kind: "pointer", Boxed: &exchangeTypes{}},
		{Name: "oauth.Config", Kind: "pointer", Boxed: &Config{}},
		{Name: "oauth.Provider", Kind: "pointer", Boxed: &Provider{}},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
