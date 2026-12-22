package pulumitest

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/stretchr/testify/require"
)

func TestPlain(t *testing.T) {
	v, secret := Plain(resource.MakeSecret(resource.NewProperty("example-secret")))
	require.True(t, secret)
	require.Equal(t, resource.NewProperty("example-secret"), v)
	v, secret = Plain(resource.NewProperty("a"))
	require.False(t, secret)
	require.Equal(t, resource.NewProperty("a"), v)
}
