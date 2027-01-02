//go:build !(editorengine && cgo && linux)

package editorengine

import (
	"errors"
	"testing"
)

func TestABuildWithoutTheEditorsCodeSaysSo(t *testing.T) {
	if engine, err := New(Config{}); engine != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("New answers %v, %v", engine, err)
	}
}
