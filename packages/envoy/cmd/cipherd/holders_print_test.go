package main

import (
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this command's holders (redacttest.PrintTest): the atomic pointer main
// keeps the airlock's proxy in. It holds the box only behind pointers below its top level, which no
// printer follows, so its row prints it through a pointer and uses the pointer kind's own twins.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	var airlockProxy atomic.Pointer[proxy.Server]
	airlockProxy.Store(&proxy.Server{})
	for _, h := range []redacttest.Holder{
		{Name: "cipherd.atomic.Pointer.proxy.Server", Kind: "pointer", Boxed: &airlockProxy},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
