package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func RenderR27RetainedWorkflowTask(issue record.Issue, at phase.Phase, state string) string {
	return task(issue, Standing{phase: at, lines: state}, record.PhaseRow{}, "")
}
