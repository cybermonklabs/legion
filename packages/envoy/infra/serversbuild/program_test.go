//go:build natslive

package serversbuild_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLiveAccountsServersBuildIsComparedWithTheFile(t *testing.T) {
	t.Parallel()
	program := os.Getenv(programVariable)
	require.True(t, filepath.IsAbs(program), "%s is %q: it has to be the absolute path of a nats-server", programVariable, program)
	requireComparedWithTheFile(t, program)
}
