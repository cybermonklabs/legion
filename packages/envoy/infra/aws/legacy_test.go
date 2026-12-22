package aws_test

import (
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/stretchr/testify/require"
)

// hashLegacyValue keeps each secret marked while comparing its exact bytes by digest.
func hashLegacyValue(t *testing.T, value resource.PropertyValue) resource.PropertyValue {
	t.Helper()
	switch {
	case value.IsSecret():
		plain := value.SecretValue().Element
		require.True(t, plain.IsString(), "legacy fixture secret is a string")
		digest := sha256.Sum256([]byte(plain.StringValue()))
		return resource.MakeSecret(resource.NewStringProperty(fmt.Sprintf("sha256:%x", digest)))
	case value.IsArray():
		items := make([]resource.PropertyValue, len(value.ArrayValue()))
		for i, item := range value.ArrayValue() {
			items[i] = hashLegacyValue(t, item)
		}
		return resource.NewArrayProperty(items)
	case value.IsObject():
		items := make(resource.PropertyMap, len(value.ObjectValue()))
		for key, item := range value.ObjectValue() {
			items[key] = hashLegacyValue(t, item)
		}
		return resource.NewObjectProperty(items)
	default:
		return value
	}
}

func TestLegacySecretDigestTracksExactBytes(t *testing.T) {
	first := hashLegacyValue(t, resource.MakeSecret(resource.NewStringProperty("abc")))
	require.True(t, first.IsSecret())
	require.Equal(t, "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		first.SecretValue().Element.StringValue())
	second := hashLegacyValue(t, resource.MakeSecret(resource.NewStringProperty("abd")))
	require.NotEqual(t, first.SecretValue().Element.StringValue(), second.SecretValue().Element.StringValue())
}
