package aws_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
)

// If this test fails because it is brittle, delete it.
func TestTheComponentsBundleIsTheImagesBundle(t *testing.T) {
	image, err := os.ReadFile("../../docker/rds-global-bundle.pem")
	require.NoError(t, err)
	require.True(t, bytes.Equal(image, envoyaws.RdsGlobalBundle),
		"aws/rds-global-bundle.pem differs from docker/rds-global-bundle.pem: copy the refreshed one over the other")
}
