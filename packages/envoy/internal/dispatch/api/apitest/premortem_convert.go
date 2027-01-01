//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

const premortemCapturePath = "packages/dispatch/e2e/fixtures/acme-1098-premortem.json"

type PremortemCapture struct {
	Document struct {
		Markdown string `json:"markdown"`
	} `json:"document"`
	Verdict string `json:"verdict"`
	Risks   []struct {
		Index    int    `json:"index"`
		Title    string `json:"title"`
		Markdown string `json:"markdown"`
	} `json:"risks"`
}

func ReadPremortemCapture(t *testing.T) PremortemCapture {
	t.Helper()
	raw := readRepositoryFile(t, testcheckout.RepositoryRoot(t), premortemCapturePath)
	var capture PremortemCapture
	if err := json.Unmarshal([]byte(raw), &capture); err != nil {
		t.Fatalf("decode the capture: %v", err)
	}
	if capture.Document.Markdown == "" || len(capture.Risks) == 0 {
		t.Fatalf("the capture holds no markdown or no risk: %d bytes, %d risks", len(capture.Document.Markdown), len(capture.Risks))
	}
	return capture
}
