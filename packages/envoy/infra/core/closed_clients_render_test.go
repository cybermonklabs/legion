package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func TestFinalGeneratedHubTextIsAcceptedOnEveryRenderPath(t *testing.T) {
	const serviceKey = "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN"
	base := Authorization{
		Users: []User{{
			Name: "example-auth", NKey: serviceKey, HasSeed: true, Kind: KindPermissions,
			Publish:   &Rules{Allow: []string{"$SYS._INBOX.>"}},
			Subscribe: &Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		}},
		Callout: &AuthCallout{
			Issuer:      "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
			XKey:        "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL",
			ServiceUser: "example-auth",
		},
	}
	for _, held := range []bool{false, true} {
		for _, callout := range []bool{false, true} {
			for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold} {
				if !callout && step != natslayout.StepNone {
					continue
				}
				a := base
				a.Held, a.Layout = held, step
				if !callout {
					a.Callout = nil
				}
				for _, limit := range []string{"10000", "9999"} {
					generated := "max_closed_clients: " + limit + "\n"
					flat := func(Authorization, []string) string { return generated }
					layout := func(Authorization, natslayout.Inputs) (string, error) { return generated, nil }
					text, err := a.renderUsing(nil, natslayout.TopologyInputs, flat, layout)
					checkGeneratedClosedLimit(t, text, err, limit)
					if step == natslayout.StepNone {
						for _, private := range []bool{false, true} {
							if private && !callout {
								continue
							}
							s := a
							s.PrivateProjects = private
							script, err := s.startScriptUsing(nil, nil, "/tmp/nats.conf", flat)
							checkGeneratedClosedLimit(t, script, err, limit)
						}
					}
				}
			}
		}
	}
}

func checkGeneratedClosedLimit(t *testing.T, text string, err error, limit string) {
	t.Helper()
	if limit == "10000" {
		if err != nil || !strings.Contains(text, "max_closed_clients: 10000") {
			t.Errorf("safe generated configuration = %q, %v", text, err)
		}
		return
	}
	var fault *RenderedHubConfigError
	if text != "" || !errors.As(err, &fault) || fault.Value != limit || fault.Unreadable != nil {
		t.Errorf("unsafe generated configuration = %q, %v; want the closed-limit fault naming %s and no text", text, err, limit)
	}
}
