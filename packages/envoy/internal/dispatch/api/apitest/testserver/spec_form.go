//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func SpecFormOn(t testing.TB, specRoots string, origins text.Origins, documents docs.API) *core.SpecForm {
	t.Helper()
	form, err := apiMoveDocuments.NewSpecForm(specRoots, origins, documents)
	if err != nil {
		t.Fatalf("build the form of The Spec from %q: %v", specRoots, err)
	}
	return &form
}
