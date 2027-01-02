//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func init() { addTourSteps("run-reports", runReportTourSteps) }

func runReportTourSteps() []testserver.TourStep {
	const run = "/issues/{key}/runs/{run}"
	const launches = run + "/launches/{number}"
	const submission = apitest.RunReportSubmissionPattern
	var steps []testserver.TourStep
	for _, operation := range []struct {
		method, pattern string
		bound, reported bool
		internal        bool
	}{
		{http.MethodPut, launches, false, false, false},
		{http.MethodDelete, launches, true, false, false},
		{http.MethodPut, submission, true, false, false},
		{http.MethodGet, run + "/report", true, true, false},
		{http.MethodGet, run + "/reports/{receipt}", true, true, false},
		{http.MethodGet, run + "/reports/{receipt}", true, true, true},
		{http.MethodPut, run + "/report-returns/{receipt}", true, true, false},
		{http.MethodPut, run + "/report-applications/{receipt}", true, true, false},
	} {
		steps = append(steps, testserver.TourStep{
			Method: operation.method, Pattern: operation.pattern, Internal: operation.internal, Status: http.StatusOK,
			Missing: []testserver.TourMissing{{Param: "run", Value: uuid.NewString(), Code: apicode.RunReportMissing}},
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				project := core.LegionProjectOfForTest(issue.Key)
				runID := uuid.NewString()
				tour.WriteStep(t, issue, runID, apitest.ImplementerStart(apitest.DaemonSessionOf(project)))
				daemon := testserver.OutageByItsDaemon(t, tour, project, nil).As
				caller := testserver.NewBrokerCaller(t)
				token := "run-report-tour-" + issue.Key
				answer := apitest.LiveNamedToken(caller.Jkt)
				answer.Projects, answer.Session = []string{project}, token
				tour.BrokerSays(token, answer)
				worker := testserver.TourCaller{Token: token, Broker: caller}
				binding := report.Binding{Session: answer.Session, Start: 1, BindingID: uuid.NewString()}
				names := map[string]string{"key": issue.Key, "run": runID, "number": "1"}
				bind := testserver.TourRequest{Path: names, As: daemon, Body: binding, Query: url.Values{"report_write_route": {"reports"}}}
				if operation.bound {
					apitest.WantStatus(t, "bind the toured run", tour.Send(t, tour.RequireMounted(t, http.MethodPut, launches), bind, ""), http.StatusOK)
				}
				facts := report.Facts{Summary: "report for the route tour", Commit: "0123456789abcdef0123456789abcdef01234567", Body: "{}"}
				submit := testserver.TourRequest{Path: names, As: worker, Key: uuid.NewString(),
					Body: report.Submission{Launch: 1, BindingID: binding.BindingID, Facts: facts}}
				if operation.reported {
					accepted := apitest.WantStatus(t, "record a report for the tour", tour.Send(t, tour.RequireMounted(t, http.MethodPut, submission), submit, ""), http.StatusOK)
					names["receipt"] = apitest.DecodeBody[report.Receipt](t, accepted).ID
				}
				switch {
				case operation.method == http.MethodPut && operation.pattern == launches:
					return bind
				case operation.method == http.MethodPut && operation.pattern == submission:
					return submit
				case operation.method == http.MethodGet:
					return testserver.TourRequest{Path: names, As: worker}
				case operation.pattern == run+"/report-returns/{receipt}":
					return testserver.TourRequest{Path: names, As: daemon, Body: issues.RunReportReturnInputForTest{Reason: "The supplied head is no longer current"}}
				default:
					return testserver.TourRequest{Path: names, As: daemon}
				}
			},
		})
	}
	return steps
}
