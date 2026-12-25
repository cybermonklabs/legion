package gcp_test

import (
	"maps"
	"os"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

func TestZZProductionRenderWithMigrateStep(t *testing.T) {
	shapes := prodRenderShapes()
	for i := range shapes {
		if shapes[i].typ == "envoy-infra:gcp:Dispatch" {
			in := maps.Clone(shapes[i].inputs)
			in["migrateStep"] = property.New(true)
			shapes[i].inputs = in
		}
	}
	require.NoError(t, os.WriteFile(os.Getenv("ZZ_OUT_ON"), prodRenderDocument(t, shapes), 0o644))
	require.NoError(t, os.WriteFile(os.Getenv("ZZ_OUT_OFF"), prodRenderDocument(t, prodRenderShapes()), 0o644))
}
