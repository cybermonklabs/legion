package dispatch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestACallThatDispatchLacksFailsAndNamesNoMissingRow(t *testing.T) {
	t.Parallel()
	const issue, run = "LEGION-1", "00000000-0000-4000-8000-000000000001"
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

func TestAnAddressThatDispatchLacksSaysNothingOfADocument(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func(context.Context, *HTTPClient) error{
		"the artifacts of an issue": func(ctx context.Context, c *HTTPClient) error { _, err := c.Artifacts(ctx, "LEGION-1"); return err },
		"the artifact at a slug": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.ArtifactAt(ctx, "LEGION-1", "plan-md", false)
			return err
		},
		"an upload": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.UploadArtifact(ctx, "LEGION-1", "plan.md", "# Plan", "key")
			return err
		},
		"a version of a plan": func(ctx context.Context, c *HTTPClient) error {
			_, err := c.PlanDocument(ctx, "plan-1", 1)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for code, missing := range map[string]bool{"NO_ROUTE": false, IssueNotFound: true} {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"code":"`+code+`","error":"`+r.Method+" "+r.URL.Path+`"}`)
				}))
				defer server.Close()
				if err := call(t.Context(), New(server.URL, dispatchtest.Contract, nil)); Missing(err) != missing || NoRoute(err) == missing {
					t.Errorf("%s answered 404 %s = %v, and Missing is %t", name, code, err, Missing(err))
				}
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
