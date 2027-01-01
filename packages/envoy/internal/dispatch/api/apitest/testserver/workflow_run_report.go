//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type stepReportRead struct {
	report.Receipt
	Worker TourCaller
}

func SignedRunReport(t *testing.T, caller *BrokerCaller, token, path string, body any, key string) *http.Request {
	t.Helper()
	request := caller.Presenting(t, http.MethodPut, path, token, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	request.Header.Set("Prefer", routing.RecipientPreference)
	return request
}

func NewReportReadWorker(t *testing.T, rig *BrokerTokenRig, project, person string) TourCaller {
	t.Helper()
	caller := NewBrokerCaller(t)
	session := "ses-report-read-" + uuid.NewString()
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Session, token.Person, token.Projects = session, person, []string{project}
	rig.Broker.Says(session, token)
	return TourCaller{Token: session, Broker: caller}
}

// NewPersonsAgent is a session of person whose token names the person and lists projects, as the broker answers for the
// agents that people run. A token of ProjectScopeNamed is refused by many routes before they read anything.
func NewPersonsAgent(t *testing.T, rig *BrokerTokenRig, person string, projects ...string) TourCaller {
	t.Helper()
	caller, session := NewBrokerCaller(t), "ses-persons-agent-"+uuid.NewString()
	token := apitest.PersonScopedTokenAnswer(caller.Jkt)
	token.Session, token.Person, token.Projects = session, person, projects
	rig.Broker.Says(session, token)
	return TourCaller{Token: session, Broker: caller}
}

func SeedStepReportRead(t *testing.T, rig *BrokerTokenRig, issue, person, body string) stepReportRead {
	t.Helper()
	worker := NewReportReadWorker(t, rig, core.LegionProjectOfForTest(issue), person)
	return seedStepReportForWorker(t, rig, issue, body, worker.Token, worker)
}

func seedStepReportForWorker(t *testing.T, rig *BrokerTokenRig, issue, body, session string, worker TourCaller) stepReportRead {
	t.Helper()
	project := core.LegionProjectOfForTest(issue)
	daemon := NewBrokerCaller(t)
	daemonToken := "report-read-daemon-" + daemon.Jkt
	rig.Broker.Says(daemonToken, LiveDaemonTokenOf(daemon.Jkt, project))
	run, binding := uuid.NewString(), uuid.NewString()
	issuePath := "/api/v2/issues/" + issue
	runPath := issuePath + "/runs/" + run
	apitest.WantStatus(t, "project the report probe's step start",
		rig.Serve(daemon.Presenting(t, http.MethodPut, issuePath+"/steps/"+run, daemonToken, apitest.ImplementerStart(apitest.DaemonSessionOf(project)))), http.StatusOK)
	apitest.WantStatus(t, "bind the report probe's worker",
		rig.Serve(daemon.Presenting(t, http.MethodPut, runPath+"/launches/1"+apitest.DurableReportBind, daemonToken,
			report.Binding{Session: session, Start: 1, BindingID: binding})), http.StatusOK)
	const commit = "0123456789abcdef0123456789abcdef01234567"
	facts := report.Facts{Summary: "Work for the report read probes", Commit: commit, Body: body}
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the report probe's submission",
		rig.Serve(SignedRunReport(t, worker.Broker, worker.Token, runPath+"/reports", submission, uuid.NewString())), http.StatusOK))
	if !receipt.ForLaunch(issue, run, 1, session) || receipt.Status != report.Accepted ||
		receipt.HandoffID == "" || !receipt.Facts.SameAs(facts) {
		t.Fatalf("seeded report receipt = %+v, want the accepted report and handoff of %s/%s/1 from %s", receipt, issue, run, session)
	}
	return stepReportRead{Receipt: receipt, Worker: worker}
}

func (seed stepReportRead) Paths() map[string]string {
	path := "/issues/" + seed.Issue + "/runs/" + seed.Run
	run := "/api/v2" + path
	return map[string]string{
		apitest.InternalReportReadRow: core.InternalPrefix + path + "/reports/" + seed.ID,
		apitest.LatestReportReadRow:   run + "/report",
		apitest.ReceiptReportReadRow:  run + "/reports/" + seed.ID,
	}
}

func (seed stepReportRead) RequireReceipt(t *testing.T, path string, response *httptest.ResponseRecorder) {
	t.Helper()
	got := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the seeded report at "+path, response, http.StatusOK))
	if !reflect.DeepEqual(got, seed.Receipt) {
		t.Fatalf("report at %s = %+v, want %+v", path, got, seed.Receipt)
	}
}
