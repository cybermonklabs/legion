package claudebridge

import (
	"testing"

	"github.com/sjawhar/envoy/oauth2call"
	"github.com/sjawhar/envoy/oauth2call/oauth2calltest"
)

// The box print test of this package's holders (oauth2calltest.PrintTest): the daemon's 409 refusal
// decodeTurnOutcome decodes, holding the probe in each box, and its twin the same shape with the
// probe as a string there.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	type refusalTwin = struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	said := oauth2calltest.Said(oauth2calltest.Words)
	twin := refusalTwin{Code: oauth2calltest.Words, Error: oauth2calltest.Words}
	for _, h := range []oauth2calltest.Holder{
		{
			Name: "claudebridge.decodeTurnOutcome.refusal",
			Kind: "fields",
			Boxed: struct {
				Code  oauth2call.RemoteText `json:"code"`
				Error oauth2call.RemoteText `json:"error"`
			}{Code: said, Error: said},
			Same:     twin,
			Exported: twin,
		},
	} {
		t.Run(h.Name, func(t *testing.T) { oauth2calltest.PrintTest(t, h) })
	}
}
