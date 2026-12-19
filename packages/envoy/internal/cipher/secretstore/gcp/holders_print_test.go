package gcp

import (
	"testing"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders (redacttest.PrintTest): Google's userinfo answer,
// holding the probe in its box, and its twin the same shape with the probe as a string there.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	type userinfoTwin = struct {
		Email string `json:"email"`
	}
	twin := userinfoTwin{Email: redacttest.Words}
	for _, h := range []redacttest.Holder{
		{
			Name:     "gcp.googleUserinfo",
			Kind:     "fields",
			Boxed:    googleUserinfo{Email: redact.NewRemoteText(redacttest.Words)},
			Same:     twin,
			Exported: twin,
		},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
