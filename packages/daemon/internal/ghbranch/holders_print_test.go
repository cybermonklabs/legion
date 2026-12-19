package ghbranch

import (
	"testing"

	"github.com/sjawhar/envoy/oauth2call"
	"github.com/sjawhar/envoy/oauth2call/oauth2calltest"
)

// The box print test of this package's holders (oauth2calltest.PrintTest): the refusal pullRefusal
// decodes and each of its errors, holding the probe in the box, and each twin the same shape with
// the probe as a string there.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	type refusedError = struct {
		Message oauth2call.RemoteText `json:"message"`
	}
	type errorTwin = struct {
		Message string `json:"message"`
	}
	type refusedTwin = struct {
		Errors []errorTwin `json:"errors"`
	}
	entry := refusedError{Message: oauth2calltest.Said(oauth2calltest.Words)}
	entryT := errorTwin{Message: oauth2calltest.Words}
	for _, h := range []oauth2calltest.Holder{
		{Name: "ghbranch.pullRefusal.refused.error", Kind: "fields", Boxed: entry, Same: entryT, Exported: entryT},
		{
			Name: "ghbranch.pullRefusal.refused",
			Kind: "fields",
			Boxed: struct {
				Errors []refusedError `json:"errors"`
			}{Errors: []refusedError{entry}},
			Same:     refusedTwin{Errors: []errorTwin{entryT}},
			Exported: refusedTwin{Errors: []errorTwin{entryT}},
		},
	} {
		t.Run(h.Name, func(t *testing.T) { oauth2calltest.PrintTest(t, h) })
	}
}
