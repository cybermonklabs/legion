package admit_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAFactSavedAtDispatchReadsTheOrderBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	for _, row := range []struct {
		name  string
		fact  intake.Fact
		reads []string
	}{
		{"an issue", intake.DispatchIssue{Key: issue}, []string{issue}},
		{"a stop of an issue above", intake.StopReached{Issue: issue}, []string{issue}},
		{"an issue that leaves its tree", intake.TreeLeave{Issue: intake.DispatchIssue{Key: issue}}, []string{issue}},
		{"a view that carries its event", intake.DispatchIssue{Key: issue, Observed: true, Delivered: &intake.DispatchIssue{Key: issue}}, []string{issue}},
		{"an issue that was only observed", intake.DispatchIssue{Key: issue, Observed: true}, nil},
		{"an issue of another project", intake.ForeignIssue{Key: "OTHER-1"}, nil},
		{"a pass", intake.OwedPass{}, nil},
		{"the order itself", intake.RankOrder{Project: "LEGION"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			records, log := record.NewStore(), slog.New(slog.DiscardHandler)
			engine := workflow.New(records, workflow.Config{Project: "LEGION"}, log, workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", log)
			var read []string
			admission.UseOrderRead(func(_ context.Context, issues ...string) { read = append(read, issues...) })
			intake.ReadFirst(t.Context(), nil, row.fact, admit.Handlers(records, "LEGION", engine, admission)...)
			if !slices.Equal(read, row.reads) {
				t.Errorf("before the transaction the order was read for %v, want %v", read, row.reads)
			}
		})
	}
}
