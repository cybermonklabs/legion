//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func documentsTestInput(t testing.TB, options apitest.DocumentsTestOptions, origins text.Origins, documentService docs.API) api.DocumentsDepsInput {
	return api.DocumentsDepsInput{SpecForm: specFormOn(t, options.SpecRoots, origins, documentService)}
}
