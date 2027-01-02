package cipherclient

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func brokerCorpusDescription(t *testing.T, needle string) string {
	t.Helper()
	raw, err := os.ReadFile("../cipher/oauth/testdata/refusal-descriptions.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus []string
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, description := range corpus {
		if strings.Contains(description, needle) {
			found = append(found, description)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the broker's refusal corpus holds %d descriptions with %q, want one", len(found), needle)
	}
	return found[0]
}
