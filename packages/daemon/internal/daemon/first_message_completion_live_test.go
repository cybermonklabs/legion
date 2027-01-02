//go:build e2e

package daemon

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAFutureRoleCannotCompleteTheCurrentPhase(t *testing.T) {
	r := startFirstMessageRig(t, "scripts/e2e/first-message-completion.sh", "First-message completion proof", nil)
	issue := firstMessageIssue(t, r, "Completion proof", true)
	client := firstMessageTaskClient(t, r, r.scratch.base)
	seedFirstMessageTasks(t, r, client, issue, firstMessageLiveRepository, false)
	serveFirstMessageGitHub(t, r, issue, firstMessageLiveRepository)
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	message := "UNASSIGNED-COMPLETION-" + issue
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	pointFirstMessageModel(t, r, model.url)
	testerCall := model.arm(message, map[string]any{
		"op": "handoff_complete", "summary": "Testing is complete.", "verdict": "pass",
	}, true)
	t.Cleanup(testerCall.release)
	r.boot()
	r.awaitReady(implementer)
	current, report := firstMessageImplementationReport(t, r, client, issue, firstMessageLiveRepository.head)

	wake := firstMessageLastWake(r, tester, true)
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), message, nil, "completion-"+issue, rigLaunchSession); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitWakeAck(t, r, tester, true, wake)
	assertNoFirstMessageClaim(t, r, tester)

	wrong := report
	wrong.Session = "ses_future_tester"
	if answer, err := client.SubmitRunReport(t.Context(), issue, current.ID, wrong); err == nil {
		t.Fatalf("the wrong session reported the implementer's attempt: %+v", answer)
	} else {
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden || refusal.Code != "RUN_REPORT_FORBIDDEN" {
			t.Fatalf("the wrong session's report returned %v, want Dispatch's exact-session refusal", err)
		}
	}
	snapshot, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	unreported, found := taskAttemptOf(snapshot, current.ID)
	if !found || unreported.Report != nil || !unreported.Current {
		t.Fatalf("the refused attempt changed the implementer's current result: %+v", unreported)
	}
	assertNoFirstMessageClaim(t, r, tester)

	receipt := firstMessageMakeChecksReady(t, r, client, issue, firstMessageLiveRepository.head)
	if receipt.Run != current.ID || receipt.Session != report.Session {
		t.Fatalf("the legitimate completion wrote %+v instead of the original attempt and session", receipt)
	}
	_, testingLaunch := firstMessageTaskAttempt(t, r, client, issue, claim.RoleTester)
	firstMessageAwaitKeptTaskInput(t, r, tester, message)
	if held := r.claim(tester); held.Session != testingLaunch.Session || held.Session == report.Session {
		t.Fatalf("the tester received the message under the wrong session: %+v", held)
	}
	testerCall.awaitReached(t, 3*time.Minute)
	route := current.Launches[0].ReportWriteRoute
	if route == "" {
		t.Fatalf("Dispatch confirmed no report route for the implementer's launch: %+v", current.Launches[0])
	}
	testerCall.input["report"] = report.Body
	testerCall.input["task_report"] = handoffReportIdentity{
		Run: current.ID, Launch: int(report.Launch), BindingID: report.BindingID, Phase: "step", ReportWriteRoute: route,
	}
	testerCall.release()
	answer := testerCall.awaitResult(t, 3*time.Minute)
	if !answer.isError || !strings.Contains(answer.text, "requires the launch's exact worker session") {
		t.Fatalf("the real tester's tool answer did not report Dispatch's exact-session refusal: %s", answer.text)
	}
	snapshot, err = client.WorkflowSnapshot(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	after, found := taskAttemptOf(snapshot, current.ID)
	if !found || after.Report == nil || after.Report.ID != receipt.ID || after.Report.Session != report.Session {
		t.Fatalf("the real tester changed the implementer's receipt %s: %+v", receipt.ID, after.Report)
	}
}
