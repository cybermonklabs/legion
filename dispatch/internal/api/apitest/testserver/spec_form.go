//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	apidocuments "github.com/cybermonklabs/legion/dispatch/internal/api/documents"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
)

func SpecFormOn(t testing.TB, specRoots string, origins text.Origins, documents docs.API) *core.SpecForm {
	t.Helper()
	form, err := apidocuments.NewSpecForm(specRoots, origins, documents)
	if err != nil {
		t.Fatalf("build the form of The Spec from %q: %v", specRoots, err)
	}
	return &form
}
