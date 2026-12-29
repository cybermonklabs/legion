package testbin

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
)

func OMPDirForChild(t testing.TB) string {
	t.Helper()
	return testtmp.Without(t, "", "?\\")
}

func OMPDir(t testing.TB) string {
	t.Helper()
	dir := OMPDirForChild(t)
	t.Setenv("TMPDIR", dir)
	return dir
}
