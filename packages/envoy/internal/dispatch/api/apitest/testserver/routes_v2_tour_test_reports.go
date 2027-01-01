//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("test-reports", testReportsTourSteps) }

func testReportsTourSteps() []TourStep {
	return []TourStep{
		{
			Method: http.MethodPost, Pattern: "/results", Status: http.StatusCreated,
			Setup:             TestReportByItsPublisher,
			RefusesUndeclared: true, UndeclaredCode: apicode.InvalidInput,
		},
	}
}

// TestReportByItsPublisher is a complete report of kind test_report with no declaration, of a push
// to the default branch of a new project's default repository, naming that project in its body and
// sent with its publisher job's results token. The tour's server holds apitest.TestReportSettings.
func TestReportByItsPublisher(t *testing.T, tour *RouteTour) TourRequest {
	t.Helper()
	project := tour.Project(t)
	SetDefaultRepository(t, tour.Handler, project, apitest.SpecResultsRepository)
	caller := NewBrokerCaller(t)
	token := "a-tour-test-report-token-" + project
	tour.BrokerSays(token, apitest.TestReportToken(caller.Jkt, project, apitest.SpecResultsCommit))
	body := apitest.TestReportBody(apitest.SpecResultsCommit, "main", "push", nil)
	body["project"] = project
	return TourRequest{
		Body: body,
		As:   TourCaller{Token: token, Broker: caller},
	}
}
