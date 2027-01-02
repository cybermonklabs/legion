package dispatch

import (
	"context"
	"errors"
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
	proof := claim.TaskLaunchProof{TeamRun: run, BindingID: run}
	for name, call := range map[string]func(context.Context, *HTTPClient) error{
		"the workflow":          func(ctx context.Context, c *HTTPClient) error { _, err := c.WorkflowSnapshot(ctx, issue); return err },
		"a run's latest report": func(ctx context.Context, c *HTTPClient) error { _, err := c.RunReport(ctx, issue, run); return err },
		"a report by its receipt": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.RunReportReceipt(ctx, issue, run, run)
			return err
		},
		"a report": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.SubmitRunReport(ctx, issue, run, report.Submission{})
			return err
		},
		"the take of a task": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.TakeTask(ctx, issue, "implement", TaskTake{})
			return err
		},
		"a wait": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.DeclareTaskWait(ctx, issue, run, report.TaskWaitDeclaration{})
			return err
		},
		"the end of a wait": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.EndTaskWait(ctx, issue, run, report.TaskWaitEnd{})
			return err
		},
		"the close of a task": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.CloseTaskRelease(ctx, issue, "implement", TaskReleaseClose{})
			return err
		},
		"the open of a task": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.OpenTaskRelease(ctx, issue, "implement", TaskReleaseOpen{})
			return err
		},
		"the hand-back of a task": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.HandBackTaskRelease(ctx, issue, "implement", TaskReleaseHandback{})
			if HandbackMismatch(err) {
				return errors.New("the hand-back is read as refused for its state")
			}
			return err
		},
		"an applied report": func(ctx context.Context, c *HTTPClient) error { return c.ApplyRunReport(ctx, issue, run, run) },
		"a returned report": func(ctx context.Context, c *HTTPClient) error { return c.ReturnRunReport(ctx, issue, run, run, "why") },
		"a retired launch": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.RetireReportLaunch(ctx, issue, run, 1)
			return err
		},
		"a sealed launch": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.SealReportLaunch(ctx, issue, run, 1)
			return err
		},
		"a cancelled launch": func(ctx context.Context, c *HTTPClient) error { return c.CancelReportLaunch(ctx, issue, run, 1) },
		"a launch that found another checkout": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.EndTaskCheckoutMismatch(ctx, launch, proof)
			return err
		},
		"the text and the right to work of a launch": func(ctx context.Context, c *HTTPClient) error {
			word, err := c.TaskLaunchText(ctx, launch, run, proof)
			if word.Eligible || word.TaskText != nil {
				return errors.New("the launch has a word without an answer")
			}
			return err
		},
		"what a launch ran": func(ctx context.Context, c *HTTPClient) error {
			return c.PutTaskLaunchExecution(ctx, issue, run, 1, report.LaunchExecution{})
		},
		"the plan of a run": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.PutTaskPlan(ctx, issue, run, TaskPlanWrite{})
			return err
		},
		"a notice": func(ctx context.Context, c *HTTPClient) error {
			return c.PostNoticeComment(ctx, issue, "The workspace was kept.", "key", nil)
		},
		"a verdict": func(ctx context.Context, c *HTTPClient) error {
			return c.PutAttestation(ctx, issue, AttestationKey{Generation: 1, Task: "a", Attester: "b"}, report.AttestationWrite{})
		},
		"the role holders": func(ctx context.Context, c *HTTPClient) error { return c.PutRoleHolders(ctx, issue, nil) },
		"a role's failure": func(ctx context.Context, c *HTTPClient) error { return c.PostRoleFailure(ctx, issue, RoleFailure{}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, internalPrefix+"/") {
					t.Errorf("request = %s %s, want a call under %s", r.Method, r.URL.Path, internalPrefix)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"code":"NO_ROUTE","error":"no route for `+r.Method+" "+r.URL.Path+`"}`)
			}))
			defer server.Close()
			err := call(t.Context(), New(server.URL, dispatchtest.Contract, nil))
			if !NoRoute(err) || Missing(err) || ReportMissing(err) || ReportConflict(err) {
				t.Fatalf("%s = %v, want Dispatch's NO_ROUTE, which no reader may take for a missing row", name, err)
			}
		})
	}
}

func TestAForwardedReportKeepsTheKeyItHadAtItsFirstAddress(t *testing.T) {
	t.Parallel()
	const first = "forward-report-5c8aba065d541ae242b1bfa240bfcd53a9312a486c6d0b82c3ea94eb9a873671"
	key, err := ForwardReportKey("LEGION-1", "00000000-0000-4000-8000-000000000001", report.Submission{})
	if err != nil {
		t.Fatal(err)
	}
	if key != first {
		t.Fatalf("the key is %s, want %s: under another key Dispatch takes a repeated report for a new one", key, first)
	}
}
