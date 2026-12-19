package agentloop

import (
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders (redacttest.PrintTest): the model transport, which
// holds the filter's words behind an atomic pointer, and that pointer itself. Each holds the probe
// only behind a pointer below its top level, which no printer follows, so each row prints one
// through a pointer and uses the pointer kind's own twins.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	words := redact.NewRemoteText(redacttest.Words)
	var filterWords atomic.Pointer[redact.RemoteText]
	filterWords.Store(&words)
	transport := &modelTransport{endpoint: "https://model.example"}
	transport.filterWords.Store(&words)
	for _, h := range []redacttest.Holder{
		{Name: "agentloop.modelTransport", Kind: "pointer", Boxed: transport},
		{Name: "agentloop.atomic.Pointer.RemoteText", Kind: "pointer", Boxed: &filterWords},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
