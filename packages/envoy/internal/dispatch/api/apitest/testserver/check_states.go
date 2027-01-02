//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

var CheckStatesTestSchedule = *core.NewCheckStatesScheduleForTest(core.CheckStatesScheduleFieldsForTest{
	MinGap: 50 * time.Millisecond, Retry: 30 * time.Second, RetryMax: 10 * time.Minute,
	Batch: 20, Rounds: 5, Part: (*core.CheckStatesSchedulePartForTest(&delivery.CheckStatesProductionForTest)),
})

func NewSettlerServer(t *testing.T, database *store.Store) (*api.ServerForTest, *apitest.GitHubTrap) {
	t.Helper()
	return NewSettlerServerWith(t, database, apitest.SettlerServerOptions{})
}

func NewSettlerServerWith(t *testing.T, database *store.Store, options apitest.SettlerServerOptions) (*api.ServerForTest, *apitest.GitHubTrap) {
	t.Helper()
	trap, base := apitest.NewGitHubTrap(t)
	_, _, _, served := NewRegisteredTestServer(t, TestServerOptions{
		Store: database, App: &auth.AppConfig{ClientID: "Iv1.check-states", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: base,
		StagedCI: options.CiRecords != nil, CiRecords: options.CiRecords, checkStatesCurrentHeadExpiry: options.CurrentHeadExpiry,
	})
	return served, trap
}

type CheckStatesRig struct {
	Handler      *DaemonStepHandler
	Database     *store.Store
	Served       *api.ServerForTest
	Github       *apitest.GitHubTrap
	Ci           *apitest.CiRecordRig
	Listener     *apitest.ListenerCIRig
	Issue        string
	Verification string
	Callers      *store.LeaseCallers
	Settler      *delivery.CheckStatesSettlerForTest
}

func NewCheckStatesRig(t *testing.T, verification string) *CheckStatesRig {
	t.Helper()
	return NewCheckStatesRigOf(t, verification, apitest.CheckStatesRigOptions{}, apitest.SettlerServerOptions{}, nil)
}

func NewCheckStatesRigOf(t *testing.T, verification string, options apitest.CheckStatesRigOptions, settler apitest.SettlerServerOptions, listener *apitest.ListenerCIRig) *CheckStatesRig {
	t.Helper()
	var database *store.Store
	if options.SeededCIProject {
		if verification != apitest.CheckStatesWithCI || options.DeferBlockIndexBlocks != 0 {
			t.Fatal("seeded CI project needs the standard CI checks and settled verification")
		}
		database = openCheckStatesCIProject(t)
	}
	ci := apitest.NewCIRecordRig(t)
	handler, database, _, _ := NewStepTestServer(t, TestServerOptions{
		Store: database, CiRecord: ci, DeferBlockIndexBlocks: options.DeferBlockIndexBlocks,
		LeavesOwedSettlements: true,
	})
	served, trap := NewSettlerServerWith(t, database, settler)
	if !options.SeededCIProject {
		createCheckStatesProject(t, handler)
	}
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	r := &CheckStatesRig{Handler: handler, Database: database, Served: served, Github: trap, Ci: ci, Listener: listener, Callers: callers}
	if options.SeededCIProject {
		r.Issue = checkStatesSeededIssue
		r.Verification = apitest.ReadDecisionDocument(t, database, r.Issue, "verification-md").Id
	} else {
		r.createFixtureIssue(t, verification)
	}
	r.Settler = r.NewSettler(t, "check states")
	return r
}

const checkStatesSeededIssue = apitest.CiJobProject + "-1"

func openCheckStatesCIProject(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFilled(t, storetest.Filled{
		Key: "checks/settler/ci-project",
		Fill: func(_ context.Context, database *store.Store) error {
			broker := ciphertokentest.NewStubBroker(t)
			handler, _, served, stop := NewStoppableTestServer(t, TestServerOptions{Store: database, BrokerTokens: apitest.StubBrokerTokens(t, broker)})
			defer stop()
			createCheckStatesProject(t, handler)
			rig := &CheckStatesRig{Handler: &DaemonStepHandler{Handler: handler, Broker: broker, Caller: NewBrokerCaller(t)}, Database: database}
			rig.createFixtureIssue(t, apitest.CheckStatesWithCI)
			if rig.Issue != checkStatesSeededIssue {
				t.Fatalf("seeded CI project created issue %s, want %s", rig.Issue, checkStatesSeededIssue)
			}
			AwaitBackgroundWrites(t, served)
			return nil
		},
	})
}

func createCheckStatesProject(t *testing.T, handler http.Handler) {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": apitest.CiJobProject, "name": "ACME project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", apitest.CiJobProject, response.Code, response.Body.String())
	}
	SetDefaultRepository(t, handler, apitest.CiJobProject, apitest.CiJobRepository)
}

func (r *CheckStatesRig) createFixtureIssue(t *testing.T, verification string) {
	t.Helper()
	r.Issue = r.FileIssue(t, "A change in several pull requests")
	if verification != "" {
		r.Verification = r.Upload(t, r.Issue, verification)
	}
}

func (r *CheckStatesRig) NewSettler(t *testing.T, caller string) *delivery.CheckStatesSettlerForTest {
	t.Helper()
	return r.SettlerOf(t, (*api.ServerDepsForTest(r.Served)), caller, core.CheckStatesHooksForTest{})
}

func (r *CheckStatesRig) SettlerOf(t *testing.T, deps core.Deps, caller string, hooks core.CheckStatesHooksForTest) *delivery.CheckStatesSettlerForTest {
	t.Helper()
	leases, err := r.Callers.For(caller)
	if err != nil {
		t.Fatalf("reserve a lease connection for %s: %v", caller, err)
	}
	return delivery.NewCheckStatesSettlerForTest(deps, leases, CheckStatesTestSchedule, hooks)
}

func (r *CheckStatesRig) CountedSettler(t *testing.T, caller string) (*delivery.CheckStatesSettlerForTest, *apitest.StatementCounter) {
	t.Helper()
	counter := &apitest.StatementCounter{}
	var options apitest.SettlerServerOptions
	if r.Listener != nil {
		options.CiRecords = r.Listener.Reader
	}
	served, _ := NewSettlerServerWith(t, storetest.TracedStore(t, r.Database, counter), options)
	return r.SettlerOf(t, (*api.ServerDepsForTest(served)), caller, core.CheckStatesHooksForTest{}), counter
}

func (r *CheckStatesRig) FileIssue(t *testing.T, title string) string {
	t.Helper()
	return apitest.CreateIssue(t, r.Handler, map[string]any{"project": apitest.CiJobProject, "title": title, "spec": "A spec\n", "force": true}, "alice").Key
}

func (r *CheckStatesRig) Upload(t *testing.T, issue, text string) string {
	t.Helper()
	id := apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md", text).Artifact.ID
	AwaitSettledDocuments(t, r.Database)
	return id
}

func (r *CheckStatesRig) Exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.Database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (r *CheckStatesRig) Owe(t *testing.T, issue string) {
	t.Helper()
	r.Exec(t, `select check_states_owe($1)`, issue)
}

func SettleOwed(t *testing.T, rig *CheckStatesRig) []apitest.CheckStatesEvent {
	t.Helper()
	return SettleOwedBy(t, rig.Database, rig.Settler)
}

func SettleOwedBy(t *testing.T, database *store.Store, settler *delivery.CheckStatesSettlerForTest) []apitest.CheckStatesEvent {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(t.Context())
	after := apitest.LastEventID(t, database)
	for pass := 0; apitest.DueCheckStateMarks(t, database) > 0; pass++ {
		if pass == 20 {
			t.Errorf("20 passes of the settler left %d marks due", apitest.DueCheckStateMarks(t, database))
			break
		}
		delivery.CheckStatesSettlerPassForTest(settler, ctx)
	}
	return apitest.CheckStateEventsAfter(t, database, after)
}
