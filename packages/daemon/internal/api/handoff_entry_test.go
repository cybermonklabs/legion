package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func newEntryHarness(t *testing.T) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	return newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
}
