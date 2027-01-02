package clikit_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/clikit/compat"
)

func TestTheWholeCatalogueCarriesTheProgramsToolsInsideItsDigest(t *testing.T) {
	plain := newTool([]string{"item", "send"}, done, declaration())
	doc, digest := catalogue(t, plain)
	if _, present := doc["tools"]; present {
		t.Fatalf("a program with no tools printed a tools member: %s", doc["tools"])
	}
	withTools := newTool([]string{"item", "send"}, done, declaration())
	withTools.program.Tools = []map[string]string{{"tool": "tool_send", "right": "none"}}
	doc, other := catalogue(t, withTools)
	var tools []map[string]string
	if err := json.Unmarshal(doc["tools"], &tools); err != nil || len(tools) != 1 || tools[0]["tool"] != "tool_send" {
		t.Fatalf("the catalogue printed tools %s (%v), want the program's one tool", doc["tools"], err)
	}
	if other == digest {
		t.Fatal("the tools member is outside contract_digest")
	}
	if _, err := compat.Decode(withTools.stdout.Bytes()); err != nil {
		t.Fatalf("the compatibility diff cannot read the catalogue with tools: %v", err)
	}
	if exit := withTools.run("help", "item", "--json"); exit != 0 {
		t.Fatalf("help item --json: exit %d, stderr %q", exit, withTools.stderr.String())
	}
	if bytes.Contains(withTools.stdout.Bytes(), []byte(`"tools"`)) {
		t.Fatalf("the catalogue of one group printed the whole program's tools: %s", withTools.stdout.Bytes())
	}
}
