//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func documentsTestInput(t testing.TB, options apitest.DocumentsTestOptions, origins text.Origins, documentService docs.API) documents.DocumentsDepsInput {
	return documents.DocumentsDepsInput{SpecForm: SpecFormOn(t, options.SpecRoots, origins, documentService)}
}
