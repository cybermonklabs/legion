package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestACompletedCIResultsRunCostsGitHubNoRequest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cieventstest.ServeForTest(t, database.Pool)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo) values ('RUNS', 'RUNS', 'alice', $1)`, rulesRepoEvent); err != nil {
		t.Fatalf("seed the project that defaults to the run's repository: %v", err)
	}
	github := serveInstalledApp(t, appInstallation{id: rulesInstallationsEvent[rulesRepoEvent], account: rulesOwnerEvent, repositories: []string{rulesRepoEvent}})
	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionURL(t, natsURL, 1)
	env := githubAppEnv(t, github.URL())
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	logOutputOnFailureEvent(t, "envoy-dispatch", process)
	process.waitHealthy(t)
	listener := startRulesListenerFromEvent(t, natsURL, "", "ci-results-run")

	const run = 48800000007
	listener.postWorkflowRun(t, rulesRepoEvent, rulesObjectIDEvent("a scheduled CI-results run"), 0, "completed", rulesWorkflowRunEvent{
		ID: run, CheckSuiteID: 131800000007, Path: ".github/workflows/ci-results.yaml", Event: "schedule", RunAttempt: 1,
		RunStartedAt: "2026-12-03T09:00:00Z", Conclusion: "success",
	})
	subject := contracts.GithubWorkflowSubject(rulesOwnerEvent, rulesNameEvent, "ci-results.yaml", "completed")
	if _, err := listener.ci.JS().GetLastMsg(testnatsstream.NotificationsStream, subject); err != nil {
		t.Fatalf("the listener relayed no %s for the delivery intake: %v", subject, err)
	}
	testnats.AwaitConsumed(t, listener.ci.JS(), testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable, "Dispatch's delivery intake to take the run's envelope")
	awaitReconcilePass(t, process)
	testwait.Until(t, "Dispatch to ask the fake GitHub for the App's installations", func() (string, bool) {
		return github.Summary(), len(github.Requests()) != 0
	})

	var asked []string
	for _, request := range github.Requests() {
		if strings.Contains(request.Path, "/actions/runs/") || strings.Contains(request.Path, "/actions/workflows/") {
			asked = append(asked, fmt.Sprintf("%s %s?%s", request.Method, request.Path, request.Query))
		}
	}
	if len(asked) != 0 {
		t.Errorf("a completed run of ci-results.yaml cost %d requests for a workflow file or a run, want none:\n%s", len(asked), strings.Join(asked, "\n"))
	}
}
