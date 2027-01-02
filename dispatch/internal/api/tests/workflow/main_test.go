//go:build testhooks

package workflow_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	pmdoc.CreateStagedForTest()
	testserver.UseTaskWorkflowFixtureCopies()
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
}
