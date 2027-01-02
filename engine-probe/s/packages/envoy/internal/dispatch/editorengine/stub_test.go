//go:build !(editorengine && cgo && linux)

package editorengine

import (
	"errors"
	"testing"
)

func TestABuildWithoutTheEditorsCodeSaysSo(t *testing.T) {
	if got, err := Started(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Started answers %q, %v", got, err)
	}
}
