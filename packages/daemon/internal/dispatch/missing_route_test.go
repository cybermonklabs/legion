package dispatch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestACallThatDispatchLacksFailsAndNamesNoMissingRow(t *testing.T) {
	t.Parallel()
	const issue, run = "LEGION-1", "00000000-0000-4000-8000-000000000001"
	launch := claim.TaskLaunch{Issue: issue, Task: "implement", Attempt: run, Launch: 1}
	for name, call := range map[string]func(context.Context, *HTTPClient) error{
		"the workflow": func(ctx context.Context, c *HTTPClient) error { _, err := c.WorkflowSnapshot(ctx, issue); return err },
		"the order of the line": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.DeliveryRank(ctx, "LEGION", nil, nil, nil, nil)
			return err
		},
		"the board's ranks": func(ctx context.Context, c *HTTPClient) error { _, err := c.RankOrder(ctx, "LEGION"); return err },
		"the held tasks": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.OutsideTaskGrants(ctx, "LEGION")
			return err
		},
		"a run's latest report": func(ctx context.Context, c *HTTPClient) error { _, err := c.RunReport(ctx, issue, run); return err },
		"a report by its receipt": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.RunReportReceipt(ctx, issue, run, run)
			return err
		},
		"the retirement of a launch": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.RetireReportLaunch(ctx, issue, run, 1)
			return err
		},
		"the cancel of a launch": func(ctx context.Context, c *HTTPClient) error { return c.CancelReportLaunch(ctx, issue, run, 1) },
		"the seal of a launch": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.SealReportLaunch(ctx, issue, run, 1)
			return err
		},
		"the end of a task's launch": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.EndTaskCheckoutMismatch(ctx, launch, claim.TaskLaunchProof{BindingID: run})
			return err
		},
		"the end of a wait": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.EndTaskWait(ctx, issue, run, report.TaskWaitEnd{})
			return err
		},
		"the take of a task": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.TakeTask(ctx, issue, "implement", TaskTake{})
			return err
		},
		"the release of a task": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.CloseTaskRelease(ctx, issue, "implement", TaskReleaseClose{})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, internalPrefix+"/") {
					t.Errorf("request = %s %s, want a call under %s", r.Method, r.URL.Path, internalPrefix)
				}
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"status":404,"code":"NO_ROUTE","error":"no route for `+r.Method+" "+r.URL.Path+`"}`)
			}))
			defer server.Close()
			err := call(t.Context(), New(server.URL, dispatchtest.Contract, nil))
			if !NoRoute(err) || Missing(err) || ReportMissing(err) || ReportConflict(err) {
				t.Fatalf("%s = %v, want Dispatch's NO_ROUTE, which no reader may take for a missing row", name, err)
			}
		})
	}
}
