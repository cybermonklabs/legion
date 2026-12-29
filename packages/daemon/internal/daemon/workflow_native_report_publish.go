package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (w *workflowRuntime) publishNativeReportReturn(ctx context.Context, issue string, notice record.ReturnedReport) error {
	r := w.outboxWake.Load()
	if r == nil {
		return fmt.Errorf("report read has no Envoy executor")
	}
	return r.sendNativeReportReturn(ctx, issue, notice, true)
}
