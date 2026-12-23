package aws

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPyReprRefusesWhatReprEscapes(t *testing.T) {
	require.Equal(t, "'a/b'", pyRepr("a/b"))
	require.Panics(t, func() { pyRepr("it's") })
}
