//go:build testhooks

package apitest

import (
	"os"
	"strings"
	"testing"
)

func WriteFlagForDocumentTest(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
		t.Fatalf("set the document delete flag to %q: %v", value, err)
	}
}

func CheckDocumentFlagInRefusal(t *testing.T, step, text, excludedProject string) {
	t.Helper()
	hasFlag := strings.Contains(text, "document_delete")
	switch {
	case excludedProject == "":
		if hasFlag {
			t.Errorf("%s: error = %q, want no document_delete hint", step, text)
		}
	case !hasFlag || !strings.Contains(text, "off for project "+excludedProject):
		t.Errorf("%s: error = %q, want document_delete off for project %s", step, text, excludedProject)
	}
}
