//go:build editorengine && cgo && linux

package editorengine

import (
	"strings"
	"testing"
)

func TestV8Starts(t *testing.T) {
	got, err := Started()
	if err != nil || !strings.HasSuffix(got, ": V8 RUNS") {
		t.Fatalf("Started answers %q, %v", got, err)
	}
	t.Log(got)
}
