package aws_test

//ci:reads packages/envoy/docker/rds-global-bundle.pem TestTheComponentsBundleIsTheImagesBundle compares the bundle the components embed with the one the Envoy image ships

import (
	"bytes"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

// The components embed a copy of the RDS CA bundle, since go:embed reads only inside this module,
// and the Envoy image ships packages/envoy/docker/rds-global-bundle.pem. Both bootstraps write
// roots from the first and the broker's service verifies with the second, so a refresh of one copy
// alone fails verify-full on the other's path: the two are the same file, byte for byte.
func TestTheComponentsBundleIsTheImagesBundle(t *testing.T) {
	image, err := os.ReadFile("../../docker/rds-global-bundle.pem")
	require.NoError(t, err)
	require.True(t, bytes.Equal(image, envoyaws.RdsGlobalBundle),
		"aws/rds-global-bundle.pem differs from docker/rds-global-bundle.pem: copy the refreshed one over the other")
}
