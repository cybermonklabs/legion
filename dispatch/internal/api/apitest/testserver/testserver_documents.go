//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/documents"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
)

func documentsTestInput(t testing.TB, options apitest.DocumentsTestOptions, origins text.Origins, documentService docs.API) documents.DocumentsDepsInput {
	return documents.DocumentsDepsInput{SpecForm: SpecFormOn(t, options.SpecRoots, origins, documentService)}
}
