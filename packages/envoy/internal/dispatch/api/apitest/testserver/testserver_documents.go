//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func documentsTestInput(t testing.TB, options apitest.DocumentsTestOptions, origins text.Origins, documentService docs.API) documents.DocumentsDepsInput {
	return documents.DocumentsDepsInput{
		SpecForm:           SpecFormOn(t, options.SpecRoots, origins, documentService),
		DocumentDeleteFile: options.DocumentDeleteFile,
	}
}
