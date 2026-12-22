package aws

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A name Python's repr would spell otherwise is the caller's error.
func TestPyReprRefusesWhatReprEscapes(t *testing.T) {
	require.Equal(t, "'a/b'", pyRepr("a/b"))
	require.Panics(t, func() { pyRepr("it's") })
}
