//go:build testhooks

package legion_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/api/platform"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func loseReportAnswer(t *testing.T, handler http.Handler, signed *http.Request, whileHeld func()) *httptest.ResponseRecorder {
	t.Helper()
	answers := make(chan *httptest.ResponseRecorder, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		request.Host, request.RemoteAddr = signed.Host, signed.RemoteAddr
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		whileHeld()
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("disconnect without forwarding the report response: %v", err)
			return
		}
		answers <- answer
		_ = conn.Close()
	}))
	defer proxy.Close()
	request, err := http.NewRequestWithContext(t.Context(), signed.Method, proxy.URL+signed.URL.RequestURI(), signed.Body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = signed.Header.Clone()
	response, err := proxy.Client().Do(request)
	if response != nil {
		_ = response.Body.Close()
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("the worker must lose the first response on its connection: %v", err)
	}
	select {
	case answer := <-answers:
		return answer
	default:
		t.Fatal("the connection ended before Dispatch recorded the report decision")
		return nil
	}
}

func TestNonProducingTaskReportMayNameAnUnobservedPullWithoutIDs(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.Github.RejectRequests(t)
	rig.SetPlan(t,
		map[string]any{"id": "by-name", "role": "tester"},
		map[string]any{"id": "with-ids", "role": "tester"},
		map[string]any{"id": "with-ids-after-name-reuse", "role": "tester"},
		map[string]any{"id": "fixed-repository", "role": "tester"},
	)
	team := uuid.NewString()
	worker := rig.Worker(t, "session-task-without-result")
	const repo, number = "acme/unobserved", 42
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	for _, tc := range []struct {
		task                  string
		sendIDs, stale, fixed bool
	}{
		{task: "by-name"},
		{task: "with-ids", sendIDs: true},
		{task: "with-ids-after-name-reuse", sendIDs: true, stale: true},
		{task: "fixed-repository", fixed: true},
	} {
		t.Run(tc.task, func(t *testing.T) {
			run := rig.Take(t, tc.task, team)
			binding := rig.Confirm(t, run, team, worker)
			pull := report.ResultPullRequest{Repository: repo, Number: number}
			if tc.sendIDs {
				pull.RepositoryID, pull.PullID = repositoryID, pullID
			}
			if tc.stale {
				apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", "")
				apitest.SeedExec(t, rig.Database, "record a complete observation from a previous repository using the name",
					`update pull_request_heads set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
					repo, number, repositoryID+1, apitest.TestPullID(repositoryID+1, number))
			}
			facts := report.Facts{Summary: "The checks passed", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}", PullRequest: &pull}
			if tc.fixed {
				apitest.SeedExec(t, rig.Database, "fix the repository ID in the tester's launch", `update workflow_run_launches
					set placement = placement || jsonb_build_object('repository', $3::text, 'repository_id', $4::bigint)
					where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, run, repo, repositoryID)
				conflicting := facts
				conflicting.PullRequest = &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID + 1, PullID: pullID}
				apitest.RequireRefused(t, rig.Submit(t, run, binding, worker, conflicting), http.StatusConflict, "RUN_REPORT_CONFLICT")

				apitest.WriteHead(t, rig.Database, repo, number+1, apitest.TaskWorkflowHead, "open", "")
				conflicting.PullRequest = &report.ResultPullRequest{Repository: repo, Number: number + 1, RepositoryID: repositoryID, PullID: pullID}
				apitest.RequireRefused(t, rig.Submit(t, run, binding, worker, conflicting), http.StatusConflict, "RUN_REPORT_CONFLICT")
			}

			answer := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the tester's report",
				rig.Submit(t, run, binding, worker, facts), http.StatusOK))
			if answer.Status != report.Accepted || answer.PullRequest == nil || *answer.PullRequest != pull {
				t.Fatalf("the tester's receipt = %+v, want an acceptance with %v", answer, pull)
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
				where id = $1 and pull_repository_id is null and pull_request_id is null`, answer.ID); got != 1 {
				t.Fatalf("expected receipt %s with null confirmed pull IDs, found %d rows", answer.ID, got)
			}
		})
	}
}

func TestAProvenWorkerReportsTheCurrentLaunchWithoutTheDaemon(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{TestHooks: true})
	issue := rig.Issue(t, nil, "", "")
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	const session = "ses-reporting-worker"
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const ordinaryBody = "{\n  \"summary\": \"An ordinary handoff, not a completion\"\n}"
	const reportBody = `{
  "summary": "Ready for review",
  "waits_for": ["readiness review"],
  "proof": [{"example":":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"}]
}`
	worker := testserver.NewBrokerCaller(t)
	workerToken := apitest.LiveNamedToken(worker.Jkt)
	workerToken.Session = session
	rig.Broker.Says("reporting-worker", workerToken)
	other := testserver.NewBrokerCaller(t)
	otherToken := apitest.LiveNamedToken(other.Jkt)
	otherToken.Session = "ses-other-worker"
	rig.Broker.Says("other-worker", otherToken)
	writeReport := func(path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(testserver.SignedRunReport(t, worker, "reporting-worker", path, body, key))
	}
	readReport := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(worker.Presenting(t, http.MethodGet, path, "reporting-worker", nil))
	}

	prefix := "/api/v2/issues/" + issue
	older := uuid.NewString()
	const current = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	stepPath := func(run string) string { return prefix + "/steps/" + run }
	runPath := func(run string) string { return prefix + "/runs/" + run }
	launchPath := func(run string, launch int) string { return fmt.Sprintf("%s/launches/%d", runPath(run), launch) }
	start := func(run string, body map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "project the start of "+run, daemon.Send(t, http.MethodPut, stepPath(run), body), http.StatusOK)
	}
	started := apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject))
	start(older, started)

	ordinaryAnswer := apitest.WantStatus(t, "write an ordinary handoff",
		rig.Serve(worker.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/handoffs", "reporting-worker",
			map[string]any{"phase": "implement", "body": ordinaryBody})), http.StatusCreated)
	ordinary := apitest.DecodeBody[model.HandoffSummary](t, ordinaryAnswer)
	readHandoff := func(id string) model.Handoff {
		t.Helper()
		return apitest.DecodeBody[model.Handoff](t, apitest.WantStatus(t, "read handoff "+id,
			rig.AsPerson(t, http.MethodGet, "/api/v2/handoffs/"+id, nil), http.StatusOK))
	}
	if ordinary.ID == "" || ordinary.Version != 1 || readHandoff(ordinary.ID).Body != ordinaryBody {
		t.Fatalf("the handoff write did not store ordinary handoff text: %s", ordinaryAnswer.Body.String())
	}
	if fields := apitest.DecodeBody[map[string]json.RawMessage](t, ordinaryAnswer); fields["run"] != nil || fields["launch"] != nil || fields["receipt"] != nil {
		t.Fatalf("the handoff write answered a report receipt: %s", ordinaryAnswer.Body.String())
	}
	reportEvents := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, issue)
	}
	if got := reportEvents(); got != 0 {
		t.Fatalf("the ordinary handoff accepted %d workflow reports, want 0", got)
	}

	olderBinding, firstBinding, latestBinding := uuid.NewString(), uuid.NewString(), uuid.NewString()
	bind := func(run string, launch, start int, binding string) {
		t.Helper()
		path := launchPath(run, launch) + apitest.DurableReportBind
		bound := daemon.Send(t, http.MethodPut, path, map[string]any{"session": session, "start": start, "binding_id": binding})
		if bound.Code != http.StatusOK {
			t.Errorf("bind %s with start %d: status=%d body=%s, want 200", path, start, bound.Code, bound.Body.String())
		}
	}
	bind(older, 1, 1, olderBinding)
	oldPath, path := runPath(older)+"/reports", runPath(current)+"/reports"
	latestPath := runPath(current) + "/report"
	report := map[string]any{"launch": 2, "binding_id": latestBinding, "summary": "Ready for review", "commit": commit, "body": reportBody}
	oldReport := apitest.WithFields(report, map[string]any{"launch": 1, "binding_id": olderBinding})
	retired := apitest.WantStatus(t, "cancel a launch before it reports",
		daemon.Send(t, http.MethodDelete, launchPath(older, 1)+"?cancel=true", nil), http.StatusOK)
	if fields := apitest.DecodeBody[map[string]json.RawMessage](t, retired); fields["receipt"] != nil {
		t.Fatalf("a launch that had not reported returned a receipt: %s", retired.Body.String())
	}
	apitest.WantStatus(t, "refuse a report after retirement but before its step projection ends",
		writeReport(oldPath, oldReport, uuid.NewString()), http.StatusConflict)
	apitest.WantStatus(t, "project retirement of the old run",
		daemon.Send(t, http.MethodPut, stepPath(older), apitest.ImplementerEnd(apitest.DaemonSessionOf(apitest.BrokerTestProject), "stopped", apitest.StepEnd)), http.StatusOK)
	start(current, apitest.WithFields(started, map[string]any{"started_at": apitest.StepEnd}))
	provisional := apitest.WithFields(report, map[string]any{"launch": 1, "binding_id": firstBinding})
	apitest.RequireRefused(t, writeReport(path, provisional, uuid.NewString()), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	binding := map[string]any{"session": session, "start": 2, "binding_id": firstBinding}
	unmarked := launchPath(current, 1)
	apitest.WantStatus(t, "record the earlier binding without durable report authority",
		daemon.Send(t, http.MethodPut, unmarked, binding), http.StatusOK)
	t.Run("the current daemon cannot promote an earlier binding", func(t *testing.T) {
		apitest.WantStatus(t, "exactly replay the earlier binding",
			daemon.Send(t, http.MethodPut, unmarked, binding), http.StatusOK)
		marked := unmarked + apitest.DurableReportBind
		forwarder := testserver.NewBrokerCaller(t)
		rig.Broker.Says("report-bind-daemon", testserver.LiveDaemonTokenOf(forwarder.Jkt, apitest.BrokerTestProject))
		for range 2 {
			promote := forwarder.Presenting(t, http.MethodPut, marked, "report-bind-daemon", binding)
			promote.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			apitest.RequireRefused(t, rig.Serve(promote), http.StatusConflict, "RUN_REPORT_CONFLICT")
		}
		apitest.RequireRefused(t, writeReport(path, provisional, uuid.NewString()), http.StatusConflict, "RUN_REPORT_CONFLICT")
	})
	bind(current, 2, 2, latestBinding)
	t.Run("legacy write and missing or invalid key leave no acceptance", func(t *testing.T) {
		apitest.WantStatus(t, "the singular report write is no longer mounted",
			writeReport(latestPath, report, uuid.NewString()), http.StatusMethodNotAllowed)
		for _, key := range []string{"", "invalid key"} {
			apitest.RequireRefused(t, writeReport(path, report, key), http.StatusBadRequest, contracts.IdempotencyKeyInvalid)
		}
		if reports := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); reports != 0 {
			t.Fatalf("refused submissions stored %d receipts, want 0", reports)
		}
		if handoffs := apitest.CountRows(t, rig.Database, `select count(*) from handoffs where issue_key = $1`, issue); handoffs != 1 {
			t.Fatalf("refused submissions left %d handoffs, want the pre-existing ordinary handoff alone", handoffs)
		}
		if handoffEvents := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'handoff.recorded'`, issue); handoffEvents != 1 {
			t.Fatalf("refused submissions left %d handoff events, want the pre-existing ordinary handoff event alone", handoffEvents)
		}
		if events := reportEvents(); events != 0 {
			t.Fatalf("refused submissions appended %d acceptance events, want 0", events)
		}
		if keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where path in ($1, $2)`, path, latestPath); keys != 0 {
			t.Fatalf("refused submissions claimed %d keys on the report routes, want 0", keys)
		}
	})
	withoutBody := apitest.WithFields(report, nil)
	delete(withoutBody, "body")

	for _, refused := range []struct {
		name, path string
		body       map[string]any
		status     int
	}{
		{"retired run", oldPath, oldReport, http.StatusConflict},
		{"superseded launch in the same session", path, apitest.WithFields(report, map[string]any{"launch": 1, "binding_id": firstBinding}), http.StatusConflict},
		{"superseded binding on the newest launch number", path, apitest.WithFields(report, map[string]any{"binding_id": firstBinding}), http.StatusConflict},
		{"unreported implementer commit", path, apitest.WithFields(report, map[string]any{"commit": ""}), http.StatusBadRequest},
		{"missing implementer handoff body", path, withoutBody, http.StatusBadRequest},
		{"body that is not a JSON object", path, apitest.WithFields(report, map[string]any{"body": "[]"}), http.StatusBadRequest},
	} {
		got := writeReport(refused.path, refused.body, uuid.NewString())
		if got.Code != refused.status {
			t.Errorf("%s: status=%d body=%s, want %d", refused.name, got.Code, got.Body.String(), refused.status)
		}
	}
	blockedReport := apitest.WithFields(report, map[string]any{
		"body": `{"summary":":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"}`,
	})
	blockedKey := uuid.NewString()
	blockedAnswer := apitest.WantStatus(t, "refuse an ask block in the report's handoff summary",
		writeReport(path, blockedReport, blockedKey), http.StatusBadRequest)
	if got := apitest.DecodeBody[apitest.RefusalAnswer](t, blockedAnswer).Code; got != "DECISION_BLOCK_IN_BODY" {
		t.Fatalf("report refusal = %q, want DECISION_BLOCK_IN_BODY: %s", got, blockedAnswer.Body.String())
	}
	proofBlock := apitest.WithFields(report, map[string]any{
		"body": `{"proof":[{"title":"Build log"},":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"]}`,
	})
	apitest.RequireRefused(t, writeReport(path, proofBlock, uuid.NewString()), http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	if got := reportEvents(); got != 0 {
		t.Fatalf("refused reports appended %d acceptance events, want 0", got)
	}
	if got := rig.Serve(testserver.SignedRunReport(t, other, "other-worker", path, report, uuid.NewString())); got.Code != http.StatusForbidden {
		t.Errorf("another proven worker's report: status=%d body=%s, want 403", got.Code, got.Body.String())
	}
	forged := apitest.WithFields(report, map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
	unproven := apitest.BrokerRequest(t, http.MethodPut, path, forged, "Bearer agent-token", "")
	unproven.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	if got := rig.Serve(unproven); got.Code < 400 || got.Code >= 500 {
		t.Errorf("an unproven caller naming the bound session in actor: status=%d body=%s, want a refusal", got.Code, got.Body.String())
	}
	apitest.WantStatus(t, "no receipt before the current worker reports", readReport(latestPath), http.StatusNotFound)

	type receipt struct {
		ID             string `json:"id"`
		Issue          string `json:"issue"`
		Run            string `json:"run"`
		Launch         int    `json:"launch"`
		Session        string `json:"session"`
		Summary        string `json:"summary"`
		Commit         string `json:"commit"`
		Body           string `json:"body"`
		HandoffID      string `json:"handoff_id"`
		HandoffVersion int    `json:"handoff_version"`
		Status         string `json:"status"`
		Reason         string `json:"reason"`
	}
	key := uuid.NewString()
	first := apitest.WantStatus(t, "accept the current worker's report without the daemon", writeReport(path, report, key), http.StatusOK)
	accepted := apitest.DecodeBody[receipt](t, first)
	if accepted.ID == "" || accepted.Issue != issue || accepted.Run != current || accepted.Launch != 2 ||
		accepted.Session != session || accepted.Summary != "Ready for review" || accepted.Commit != commit ||
		accepted.Body != reportBody || accepted.HandoffID == "" || accepted.HandoffVersion != 2 ||
		accepted.Status != "accepted" || accepted.Reason != "" {
		t.Fatalf("accepted receipt = %+v, want the current launch, exact report, and handoff version 2", accepted)
	}
	heldKeys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where path = $1`, path)
	apitest.WantStatus(t, "refuse the same owner's other session replaying the first HTTP key",
		rig.Serve(testserver.SignedRunReport(t, other, "other-worker", path, report, key)), http.StatusForbidden)
	for _, repeat := range []string{key, uuid.NewString()} {
		owner := apitest.NewDispatchRequest(t, http.MethodPut, path, report, apitest.BrokerTestPerson)
		owner.Header.Set(contracts.IdempotencyKeyHeader, repeat)
		refused := apitest.WantStatus(t, "refuse the worker's owner at a browser under the key "+repeat, rig.Serve(owner), http.StatusForbidden)
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code; code != "RUN_REPORT_FORBIDDEN" || apitest.Replayed(refused) || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" {
			t.Fatalf("the owner's repeat of a worker's report = %q, replayed = %t, want RUN_REPORT_FORBIDDEN naming no key", code, apitest.Replayed(refused))
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where path = $1`, path); got != heldKeys {
		t.Fatalf("the refused repeats changed the number of request keys from %d to %d", heldKeys, got)
	}
	lost, err := rig.Database.Pool.Exec(t.Context(), `
		update request_keys set status = null, headers = null, response = null, leased_at = now() - interval '1 hour'
		where idempotency_key = $1 and committed_at is not null
	`, key)
	if err != nil || lost.RowsAffected() != 1 {
		t.Fatalf("discard the committed HTTP answer: %v (%d rows)", err, lost.RowsAffected())
	}
	recovered := apitest.WantStatus(t, "recover the receipt from a lost HTTP answer", writeReport(path, report, key), http.StatusOK)
	if got := apitest.DecodeBody[receipt](t, recovered); !apitest.Replayed(recovered) || got != accepted {
		t.Fatalf("recovered receipt = %+v, replayed = %t, want %+v", got, apitest.Replayed(recovered), accepted)
	}
	expireReportKey := func(key string) {
		t.Helper()
		tag, err := rig.Database.Pool.Exec(t.Context(),
			`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("expire the report's request key: %v (%d rows)", err, tag.RowsAffected())
		}
	}
	expireReportKey(key)
	repeated := apitest.WantStatus(t, "retry the lost answer after the HTTP key expires", writeReport(path, report, key), http.StatusOK)
	if got := apitest.DecodeBody[receipt](t, repeated); !apitest.Replayed(repeated) || got != accepted {
		t.Fatalf("retried receipt = %+v, replayed = %t, want the first receipt from durable storage: %+v", got, apitest.Replayed(repeated), accepted)
	}
	for name, response := range map[string]*httptest.ResponseRecorder{
		"worker": readReport(latestPath),
		"daemon": daemon.Send(t, http.MethodGet, latestPath, nil),
	} {
		if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "read the receipt as the "+name, response, http.StatusOK)); got != accepted {
			t.Fatalf("receipt for the %s = %+v, want %+v", name, got, accepted)
		}
	}
	fields := apitest.DecodeBody[map[string]json.RawMessage](t, first)
	if fields["binding_id"] != nil {
		t.Fatalf("the receipt echoed the worker's private binding: %s", first.Body.String())
	}
	if fields["write_recipients"] != nil || first.Header().Get("Preference-Applied") != "" {
		t.Fatalf("the durable receipt was decorated under Prefer: %s", first.Body.String())
	}
	apitest.WantStatus(t, "refuse another worker's read",
		rig.Serve(other.Presenting(t, http.MethodGet, latestPath, "other-worker", nil)), http.StatusForbidden)
	apitest.WantStatus(t, "refuse a changed report while the first receipt stands",
		writeReport(path, apitest.WithFields(report, map[string]any{"summary": "Different report"}), uuid.NewString()), http.StatusConflict)
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); got != 1 {
		t.Fatalf("stored reports = %d, want one", got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from handoffs where issue_key = $1`, issue); got != 2 {
		t.Fatalf("stored handoffs = %d, want the ordinary handoff and one report handoff", got)
	}
	if got := readHandoff(accepted.HandoffID); got.Version != accepted.HandoffVersion || got.Body != reportBody || got.Author.ID != session {
		t.Fatalf("stored report handoff = %+v, want the receipt's version and exact body", got)
	}
	var handoffEvents int
	var handoffEventMatches bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(bool_and(
			payload = jsonb_build_object('handoff_id', $2::text, 'phase', 'implement',
				'version', $3::integer, 'waits_for', jsonb_build_array('readiness review'::text))
			and actor->>'kind' = 'session' and actor->>'id' = $4), false)
		from events where issue_key = $1 and type = 'handoff.recorded' and payload->>'handoff_id' = $2
	`, issue, accepted.HandoffID, accepted.HandoffVersion, session).Scan(&handoffEvents, &handoffEventMatches); err != nil {
		t.Fatalf("read the report handoff's events: %v", err)
	}
	if handoffEvents != 1 || !handoffEventMatches {
		t.Fatalf("the report handoff has %d events, matching the worker and handoff payload: %t; want one matching event", handoffEvents, handoffEventMatches)
	}
	if got := reportEvents(); got != 1 {
		t.Fatalf("report acceptance events = %d, want one", got)
	}
	var named bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select payload = jsonb_build_object('run', $2::text, 'receipt', $3::text)
		from events where issue_key = $1 and type = 'workflow.report.accepted'
	`, issue, current, accepted.ID).Scan(&named); err != nil || !named {
		t.Fatalf("the acceptance event does not carry exactly the run and receipt IDs: %v", err)
	}
	if projected := apitest.StepOf(t, rig.Handler, issue, current); projected.EndedAt != nil || projected.Result != "" {
		t.Fatalf("accepting a report ended the daemon's run: %+v", projected)
	}

	correction := apitest.WithFields(report, map[string]any{"after_receipt": accepted.ID})
	refusedKey := uuid.NewString()

	returnPath := runPath(current) + "/report-returns/" + accepted.ID
	const reason = "The implementation branch has no open pull request"
	returnBody := map[string]any{"reason": reason}
	apitest.WantStatus(t, "refuse a worker returning its own report",
		rig.Serve(worker.Presenting(t, http.MethodPut, returnPath, "reporting-worker", returnBody)), http.StatusForbidden)
	var returnAnswer *httptest.ResponseRecorder
	firstRefusal := loseReportAnswer(t, rig.Handler, testserver.SignedRunReport(t, worker, "reporting-worker", path, correction, refusedKey), func() {
		returnAnswer = daemon.Send(t, http.MethodPut, returnPath, returnBody)
	})
	apitest.WantStatus(t, "Dispatch refused the correction before its predecessor was returned", firstRefusal, http.StatusConflict)
	if got := apitest.DecodeBody[apitest.RefusalAnswer](t, firstRefusal).Code; got != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the lost refusal was %q, want RUN_REPORT_CONFLICT", got)
	}
	apitest.WantStatus(t, "the issue daemon returned the report while the refused correction's connection was open",
		returnAnswer, http.StatusOK)
	returned := accepted
	returned.Status, returned.Reason = "returned", reason
	assertRefusal := func(stage string) {
		t.Helper()
		kept := apitest.WantStatus(t, "the identical correction recovers the lost refusal "+stage,
			writeReport(path, correction, refusedKey), http.StatusConflict)
		if !apitest.Replayed(kept) || kept.Body.String() != firstRefusal.Body.String() || reportEvents() != 1 {
			t.Fatalf("retry of the lost refusal %s got %d %s with %d acceptances, want the original 409 and one acceptance",
				stage, kept.Code, kept.Body.String(), reportEvents())
		}
	}
	assertRefusal("after the competing return")
	for _, body := range []map[string]any{correction, apitest.WithFields(correction, map[string]any{"summary": "Different report"})} {
		refused := apitest.WantStatus(t, "the other proved session cannot query the worker's report key",
			rig.Serve(testserver.SignedRunReport(t, other, "other-worker", path, body, refusedKey)), http.StatusForbidden)
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code; code != "RUN_REPORT_FORBIDDEN" || apitest.Replayed(refused) || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" {
			t.Fatalf("the other session saw %q, replayed = %t, want RUN_REPORT_FORBIDDEN naming no key", code, apitest.Replayed(refused))
		}
	}
	expireReportKey(refusedKey)
	assertRefusal("past ordinary key expiry")
	ordinaryKey := uuid.NewString()
	apitest.WantStatus(t, "give the ordinary sweep a successful report key to expire", writeReport(path, report, ordinaryKey), http.StatusOK)
	expireReportKey(ordinaryKey)
	expireReportKey(blockedKey)
	if err := platform.SweepRequestKeysForTest(t.Context(), rig.Database.Pool); err != nil {
		t.Fatalf("sweep expired request keys: %v", err)
	}
	for _, swept := range []string{key, ordinaryKey, refusedKey, blockedKey} {
		if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, swept); got != 0 {
			t.Fatalf("the ordinary key sweep left %d rows for expired report key %s", got, swept)
		}
	}
	assertRefusal("after the ordinary key sweep")
	keptBlock := apitest.WantStatus(t, "keep the handoff validation refusal after another report was accepted and the HTTP key was swept",
		writeReport(path, blockedReport, blockedKey), http.StatusBadRequest)
	if !apitest.Replayed(keptBlock) || keptBlock.Body.String() != blockedAnswer.Body.String() {
		t.Fatalf("handoff refusal after sweep = %s, replayed = %t, want %s", keptBlock.Body.String(), apitest.Replayed(keptBlock), blockedAnswer.Body.String())
	}
	for _, claimed := range []struct{ method, path string }{
		{http.MethodPut, path},
		{http.MethodPost, core.InternalPrefix + strings.TrimPrefix(path, "/api/v2")},
	} {
		_, err = rig.Database.Pool.Exec(t.Context(), `
			insert into request_keys (login, idempotency_key, request_digest, method, path)
			select key_owner, request_key, request_digest, $2, $3
			from workflow_run_report_refusals where request_key = $1
		`, refusedKey, claimed.method, claimed.path)
		if !issues.IsReportRefusalKeyForTest(err) {
			t.Fatalf("the report-only trigger did not refuse a new ordinary claim for the kept key on %s %s: %v", claimed.method, claimed.path, err)
		}
		_, err = rig.Database.Pool.Exec(t.Context(), `
			insert into request_keys (login, idempotency_key, request_digest, method, path)
			select key_owner, request_key, request_digest, $2, $3
			from workflow_run_report_acceptances where request_key = $1
		`, ordinaryKey, claimed.method, claimed.path)
		if !issues.IsReportAcceptanceKeyForTest(err) {
			t.Fatalf("the report-only trigger allowed a new ordinary claim for the accepted key on %s %s: %v", claimed.method, claimed.path, err)
		}
	}
	commentPath := "/api/v1/issues/" + issue + "/comments"
	commentBody := map[string]any{"body": "An unrelated write under an expired report key"}
	t.Run("a live comment key cannot hide the exact report refusal", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		api.ServerSlowWritesForTest(rig.Served).Store(http.MethodPost+" "+commentPath,
			platform.NewSlowWriteArmForTest(platform.SlowWriteArmFieldsForTest{Delay: contracts.IdempotencyRunLimit, Released: release}))
		commentRequest := func() *http.Request {
			r := worker.Presenting(t, http.MethodPost, commentPath, "reporting-worker", commentBody)
			r.Header.Set(contracts.IdempotencyKeyHeader, refusedKey)
			return r
		}
		comment := commentRequest()
		commentAnswer := make(chan *httptest.ResponseRecorder, 1)
		go func() { commentAnswer <- rig.Serve(comment) }()
		t.Cleanup(func() {
			apitest.WantStatus(t, "the unrelated comment used the ordinary expired key",
				testwait.Receive(t, "the unrelated comment's response", commentAnswer), http.StatusCreated)
		})
		testwait.Eventually(t, "the comment to claim the expired key", func() bool {
			return apitest.CountRows(t, rig.Database, `
				select count(*) from request_keys
				where idempotency_key = $1 and method = 'POST' and path = $2 and status is null
			`, refusedKey, commentPath) == 1
		})
		repeat := commentRequest()
		repeat.Header.Set("Expect", "100-continue")
		inFlight := rig.Serve(repeat)
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, inFlight).Code; code != "KEY_IN_FLIGHT" {
			t.Fatalf("the held comment's repeat gave %q, want KEY_IN_FLIGHT", code)
		}
		request := testserver.SignedRunReport(t, worker, "reporting-worker", path, correction, refusedKey)
		request.Header.Set("Expect", "100-continue")
		got := rig.Serve(request)
		if got.Code != firstRefusal.Code || !apitest.Replayed(got) || got.Body.String() != firstRefusal.Body.String() {
			t.Fatalf("report retry collided with a comment: status %d, replayed %t, body %s; want the original 409",
				got.Code, apitest.Replayed(got), got.Body.String())
		}
		if got := reportEvents(); got != 1 {
			t.Fatalf("the report retry left %d acceptance events, want one", got)
		}
	})

	t.Run("a new comment can reuse an expired key without hiding the exact report acceptance", func(t *testing.T) {
		commentRequest := func() *http.Request {
			request := worker.Presenting(t, http.MethodPost, commentPath, "reporting-worker", commentBody)
			request.Header.Set(contracts.IdempotencyKeyHeader, ordinaryKey)
			return request
		}
		assertAcceptance := func(t *testing.T, request *http.Request) {
			t.Helper()
			repeated := apitest.WantStatus(t, "recover the original report answer", rig.Serve(request), http.StatusOK)
			if !apitest.Replayed(repeated) || repeated.Body.String() != first.Body.String() || reportEvents() != 1 {
				t.Fatalf("report retry returned %s, replayed %t, with %d acceptance events, want the original answer %s and one event",
					repeated.Body.String(), apitest.Replayed(repeated), reportEvents(), first.Body.String())
			}
		}
		commentAnswer := make(chan *httptest.ResponseRecorder, 1)
		release := make(chan struct{})
		releaseComment := sync.OnceFunc(func() { close(release) })
		defer releaseComment()
		api.ServerSlowWritesForTest(rig.Served).Store(http.MethodPost+" "+commentPath,
			platform.NewSlowWriteArmForTest(platform.SlowWriteArmFieldsForTest{Delay: contracts.IdempotencyRunLimit, Released: release}))
		comment := commentRequest()
		go func() { commentAnswer <- rig.Serve(comment) }()
		t.Run("while the comment holds the key", func(t *testing.T) {
			testwait.Eventually(t, "the comment to claim the swept report key", func() bool {
				return apitest.CountRows(t, rig.Database, `
					select count(*) from request_keys
					where login = $1 and idempotency_key = $2 and method = 'POST' and path = $3 and status is null
				`, apitest.BrokerTestPerson, ordinaryKey, commentPath) == 1
			})
			repeat := commentRequest()
			repeat.Header.Set("Expect", "100-continue")
			apitest.RequireRefused(t, rig.Serve(repeat), http.StatusConflict, "KEY_IN_FLIGHT")
			request := testserver.SignedRunReport(t, worker, "reporting-worker", path, report, ordinaryKey)
			request.Header.Set("Expect", "100-continue")
			assertAcceptance(t, request)
		})
		releaseComment()
		written := apitest.WantStatus(t, "the comment used the swept report key",
			testwait.Receive(t, "the unrelated comment's response", commentAnswer), http.StatusCreated)
		assertAcceptance(t, testserver.SignedRunReport(t, worker, "reporting-worker", path, report, ordinaryKey))

		changed := testserver.SignedRunReport(t, worker, "reporting-worker", path, report, ordinaryKey)
		raw, err := io.ReadAll(changed.Body)
		if err != nil {
			t.Fatal(err)
		}
		_ = changed.Body.Close()
		raw = append(raw, '\n')
		changed.Body = io.NopCloser(bytes.NewReader(raw))
		changed.ContentLength = int64(len(raw))
		refused := rig.Serve(changed)
		apitest.RequireRefused(t, refused, http.StatusUnprocessableEntity, "KEY_REUSED")
		if apitest.Replayed(refused) || strings.Contains(refused.Body.String(), accepted.ID) || reportEvents() != 1 {
			t.Fatalf("changed report disclosed or repeated the original acceptance: %s", refused.Body.String())
		}

		commentReplay := apitest.WantStatus(t, "replay the ordinary comment's own answer", rig.Serve(commentRequest()), http.StatusCreated)
		type commentReceipt struct {
			ID     string `json:"id"`
			Body   string `json:"body"`
			Author struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"author"`
		}
		savedComment := apitest.DecodeBody[commentReceipt](t, written)
		gotComment := apitest.DecodeBody[commentReceipt](t, commentReplay)
		if !apitest.Replayed(commentReplay) || savedComment.ID == "" || gotComment != savedComment {
			t.Fatalf("ordinary comment replay = %+v, replayed %t, want the saved comment %+v", gotComment, apitest.Replayed(commentReplay), savedComment)
		}
		expireReportKey(ordinaryKey)
		if err := platform.SweepRequestKeysForTest(t.Context(), rig.Database.Pool); err != nil {
			t.Fatalf("sweep the comment's expired key: %v", err)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, ordinaryKey); got != 0 {
			t.Fatalf("ordinary sweep left %d comment request keys, want 0", got)
		}
		assertAcceptance(t, testserver.SignedRunReport(t, worker, "reporting-worker", path, report, ordinaryKey))
	})
	changed := apitest.WantStatus(t, "the proved worker must use a fresh key for changed facts",
		writeReport(path, apitest.WithFields(correction, map[string]any{"summary": "Changed correction"}), refusedKey), http.StatusUnprocessableEntity)
	if code := apitest.DecodeBody[apitest.RefusalAnswer](t, changed).Code; code != "KEY_REUSED" || apitest.Replayed(changed) || reportEvents() != 1 {
		t.Fatalf("the worker's changed request under the kept key gave %q, replayed = %t, acceptances = %d", code, apitest.Replayed(changed), reportEvents())
	}

	replay := apitest.WantStatus(t, "recover the original acceptance after the daemon returned its receipt", writeReport(path, report, key), http.StatusOK)
	if !apitest.Replayed(replay) || replay.Body.String() != first.Body.String() {
		t.Fatalf("original PUT after return = %s, replayed = %t, want the first acceptance %s", replay.Body.String(), apitest.Replayed(replay), first.Body.String())
	}
	exact := runPath(current) + "/reports/" + accepted.ID
	if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "read the returned receipt by its exact ID", readReport(exact), http.StatusOK)); got != returned {
		t.Fatalf("exact GET after return = %+v, want %+v", got, returned)
	}
	afterSweep := apitest.WantStatus(t, "reconstruct the original acceptance after its key was swept", writeReport(path, report, key), http.StatusOK)
	if !apitest.Replayed(afterSweep) || afterSweep.Body.String() != first.Body.String() || reportEvents() != 1 {
		t.Fatalf("PUT after sweep = %s, replayed = %t, acceptances = %d, want the first acceptance %s and one event",
			afterSweep.Body.String(), apitest.Replayed(afterSweep), reportEvents(), first.Body.String())
	}
	change := apitest.WithFields(report, map[string]any{"summary": "changed retry without a returned receipt ID"})
	apitest.WantStatus(t, "refuse different facts for a recorded submission", writeReport(path, change, uuid.NewString()), http.StatusConflict)
	badPredecessor := apitest.WithFields(report, map[string]any{"after_receipt": uuid.NewString()})
	apitest.WantStatus(t, "refuse a correction without a matching returned receipt", writeReport(path, badPredecessor, uuid.NewString()), http.StatusConflict)
	retryKey := uuid.NewString()
	direct := testserver.SignedRunReport(t, worker, "reporting-worker", path, correction, retryKey)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Serve(direct) }()
	forwarder := testserver.NewBrokerCaller(t)
	rig.Broker.Says("report-forwarder", testserver.LiveDaemonTokenOf(forwarder.Jkt, apitest.BrokerTestProject))
	forwarded := apitest.WantStatus(t, "the proven daemon forwards the initial submission while the worker corrects it",
		rig.Serve(testserver.SignedRunReport(t, forwarder, "report-forwarder", path, apitest.WithFields(report, map[string]any{"session": session}), uuid.NewString())), http.StatusOK)
	retried := apitest.WantStatus(t, "the worker intentionally corrects the returned receipt with the same facts", <-answered, http.StatusOK)
	next := apitest.DecodeBody[receipt](t, retried)
	if apitest.Replayed(retried) || next.ID == "" || next.ID == accepted.ID || next.Issue != issue || next.Run != current ||
		next.Launch != 2 || next.Session != session || next.Summary != accepted.Summary || next.Commit != commit ||
		next.Body != reportBody || next.HandoffID == "" || next.HandoffID == accepted.HandoffID ||
		next.HandoffVersion != 3 || next.Status != "accepted" || next.Reason != "" {
		t.Fatalf("resubmission receipt = %+v, replayed = %t, want a new accepted receipt with the same facts and handoff version 3", next, apitest.Replayed(retried))
	}
	if got := apitest.DecodeBody[receipt](t, forwarded); got != accepted {
		t.Fatalf("the forwarded retry got %+v, want the original acceptance %+v while the worker corrects it", got, accepted)
	}
	replay = apitest.WantStatus(t, "replay the original HTTP key while its replacement stands", writeReport(path, report, key), http.StatusOK)
	if !apitest.Replayed(replay) || replay.Body.String() != first.Body.String() {
		t.Fatalf("original PUT while its replacement stands = %s, replayed = %t, want %s", replay.Body.String(), apitest.Replayed(replay), first.Body.String())
	}
	if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "repeat the original with a fresh HTTP key after a correction stands",
		writeReport(path, report, uuid.NewString()), http.StatusOK)); got != accepted {
		t.Fatalf("original repeated after resubmission = %+v, want %+v", got, accepted)
	}
	if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "repeat the correction with a fresh HTTP key",
		writeReport(path, correction, uuid.NewString()), http.StatusOK)); got != next {
		t.Fatalf("correction repeated with a fresh key = %+v, want %+v", got, next)
	}
	if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "read the new accepted receipt", daemon.Send(t, http.MethodGet, latestPath, nil), http.StatusOK)); got != next {
		t.Fatalf("current receipt after resubmission = %+v, want %+v", got, next)
	}
	var reports, currentAcceptances int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where state = 'accepted')
		from workflow_run_reports where issue_key = $1 and run_id = $2
	`, issue, current).Scan(&reports, &currentAcceptances); err != nil {
		t.Fatalf("count the run's reports: %v", err)
	}
	if reports != 2 || currentAcceptances != 1 {
		t.Fatalf("stored receipts = %d with %d accepted, want two with one accepted", reports, currentAcceptances)
	}
	if got := reportEvents(); got != 2 {
		t.Fatalf("crossed resubmissions left %d acceptance events, want two total", got)
	}
	if got := readHandoff(next.HandoffID); got.Author.ID != session {
		t.Fatalf("the new handoff was credited to %q, want the worker %q", got.Author.ID, session)
	}
	blocked := apitest.DecodeBody[struct {
		Receipt receipt `json:"receipt"`
	}](t, apitest.WantStatus(t, "an accepted report wins over retiring its launch",
		daemon.Send(t, http.MethodDelete, launchPath(current, 2), nil), http.StatusOK))
	if blocked.Receipt != next {
		t.Fatalf("retirement answered %+v, want the receipt that already stood: %+v", blocked.Receipt, next)
	}
	type downgradeRetirement struct {
		Receipt receipt `json:"receipt"`
		Retired bool    `json:"retired"`
	}
	downgrade := launchPath(current, 2) + "?downgrade=true"
	if got := apitest.DecodeBody[downgradeRetirement](t, apitest.WantStatus(t, "downgrade retirement hands back accepted custody",
		daemon.Send(t, http.MethodDelete, downgrade, nil), http.StatusOK)); got.Receipt != next || got.Retired {
		t.Fatalf("downgrade retirement answered %+v, want the exact accepted receipt", got)
	}
	if got := apitest.DecodeBody[downgradeRetirement](t, apitest.WantStatus(t, "an old returned receipt cannot retire a newer accepted one",
		daemon.Send(t, http.MethodDelete, downgrade+"&obsolete_receipt="+returned.ID, nil), http.StatusOK)); got.Receipt != next || got.Retired {
		t.Fatalf("the older receipt changed the standing accepted receipt: %+v", got)
	}
	apitest.WantStatus(t, "downgrade retirement refuses forced cancellation",
		daemon.Send(t, http.MethodDelete, downgrade+"&cancel=true", nil), http.StatusBadRequest)
	applied := next
	applied.Status = "applied"
	if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "mark the accepted receipt applied",
		daemon.Send(t, http.MethodPut, runPath(current)+"/report-applications/"+next.ID, nil), http.StatusOK)); got != applied {
		t.Fatalf("application answered %+v, want %+v", got, applied)
	}
	for range 2 {
		if got := apitest.DecodeBody[downgradeRetirement](t, apitest.WantStatus(t, "downgrade retirement confirms an applied launch is retired",
			daemon.Send(t, http.MethodDelete, downgrade, nil), http.StatusOK)); !got.Retired || got.Receipt.ID != "" {
			t.Fatalf("downgrade retirement of the applied launch answered %+v", got)
		}
	}
	apitest.WantStatus(t, "replay the identical bound launch after confirmed retirement",
		daemon.Send(t, http.MethodPut, launchPath(current, 2)+apitest.DurableReportBind, map[string]any{
			"session": session, "start": 2, "binding_id": latestBinding,
		}), http.StatusOK)
	apitest.WantStatus(t, "project completion of the run",
		daemon.Send(t, http.MethodPut, stepPath(current), apitest.ImplementerEnd(apitest.DaemonSessionOf(apitest.BrokerTestProject), "passed", apitest.StepEnd)), http.StatusOK)
	const replacement = "11111111-1111-4111-8111-111111111111"
	start(replacement, apitest.WithFields(started, map[string]any{"started_at": apitest.StepEnd}))
	replacementBinding := uuid.NewString()
	bind(replacement, 1, 3, replacementBinding)
	if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "read the earlier returned receipt after replacement",
		readReport(runPath(current)+"/reports/"+accepted.ID), http.StatusOK)); got != returned {
		t.Fatalf("earlier receipt after replacement = %+v, want %+v", got, returned)
	}
	expireReportKey(retryKey)
	repeated = apitest.WantStatus(t, "retry the applied receipt after its launch ended and its HTTP key expired",
		writeReport(path, correction, retryKey), http.StatusOK)
	if !apitest.Replayed(repeated) || repeated.Body.String() != retried.Body.String() {
		t.Fatalf("PUT for the applied receipt after key expiry = %s, replayed = %t, want the correction's acceptance %s",
			repeated.Body.String(), apitest.Replayed(repeated), retried.Body.String())
	}
	apitest.WantStatus(t, "refuse new facts from the replaced launch",
		writeReport(path, apitest.WithFields(report, map[string]any{"summary": "Different report"}), uuid.NewString()), http.StatusConflict)
	replacementPath := runPath(replacement) + "/reports"
	replacementReport := apitest.WithFields(report, map[string]any{"launch": 1, "binding_id": replacementBinding})
	cancelledReceipt := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "accept the replacement run's report",
		writeReport(replacementPath, replacementReport, uuid.NewString()), http.StatusOK))
	cancelled := apitest.WantStatus(t, "cancel even after a receipt was accepted",
		daemon.Send(t, http.MethodDelete, launchPath(replacement, 1)+"?cancel=true", nil), http.StatusOK)
	if fields := apitest.DecodeBody[map[string]json.RawMessage](t, cancelled); fields["receipt"] != nil {
		t.Fatalf("cancellation left a receipt to apply: %s", cancelled.Body.String())
	}
	apitest.WantStatus(t, "refuse applying the cancelled launch's receipt",
		daemon.Send(t, http.MethodPut, runPath(replacement)+"/report-applications/"+cancelledReceipt.ID, nil), http.StatusConflict)
	if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "read the accepted receipt after cancellation",
		readReport(runPath(replacement)+"/report"), http.StatusOK)); got != cancelledReceipt {
		t.Fatalf("cancellation changed the receipt from %+v to %+v", cancelledReceipt, got)
	}
	if got := apitest.DecodeBody[receipt](t, apitest.WantStatus(t, "retry the accepted report after cancellation",
		writeReport(replacementPath, replacementReport, uuid.NewString()), http.StatusOK)); got != cancelledReceipt {
		t.Fatalf("retry after cancellation = %+v, want %+v", got, cancelledReceipt)
	}
}

func TestDurableReportKeysKeepEachOwnerAnswerAndRequireLiveAuthority(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	tokens := testserver.NewBrokerTokenRig(t, func(options *ciphertoken.Options) { options.Now = clock.Now })
	rig := &testserver.LegionStatusRig{BrokerTokenRig: tokens}
	apitest.WantStatus(t, "create the project for the two report owners",
		rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Broker"}), http.StatusCreated)
	daemon := testserver.NewBrokerCaller(t)
	const daemonToken = "durable-report-owners-daemon"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonTokenOf(daemon.Jkt, apitest.BrokerTestProject))
	key := uuid.NewString()
	type submission struct {
		worker testserver.TourCaller
		path   string
		body   report.Submission
		answer *httptest.ResponseRecorder
		saved  report.Receipt
	}
	submit := func(person string, lose bool) submission {
		t.Helper()
		issue, run, binding := rig.Issue(t, nil, "", ""), uuid.NewString(), uuid.NewString()
		worker := testserver.NewReportReadWorker(t, rig.BrokerTokenRig, apitest.BrokerTestProject, person)
		issuePath := "/api/v2/issues/" + issue
		runPath := issuePath + "/runs/" + run
		apitest.WantStatus(t, "project the owner's step",
			rig.Serve(daemon.Presenting(t, http.MethodPut, issuePath+"/steps/"+run, daemonToken,
				apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject)))), http.StatusOK)
		apitest.WantStatus(t, "bind the owner's report launch",
			rig.Serve(daemon.Presenting(t, http.MethodPut, runPath+"/launches/1"+apitest.DurableReportBind, daemonToken,
				report.Binding{Session: worker.Token, Start: 1, BindingID: binding})), http.StatusOK)
		body := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
			Summary: "Report from " + person,
			Commit:  "0123456789abcdef0123456789abcdef01234567",
			Body:    `{"summary":"Proof of the work"}`,
		}}
		path := runPath + "/reports"
		request := testserver.SignedRunReport(t, worker.Broker, worker.Token, path, body, key)
		var answer *httptest.ResponseRecorder
		if lose {
			answer = loseReportAnswer(t, rig.Handler, request, func() {})
		} else {
			answer = rig.Serve(request)
		}
		saved := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the owner's first report", answer, http.StatusOK))
		if saved.ID == "" || !saved.ForLaunch(issue, run, 1, worker.Token) || saved.Status != report.Accepted || !saved.Facts.SameAs(body.Facts) {
			t.Fatalf("acceptance for %s gave %+v", person, saved)
		}
		return submission{worker: worker, path: path, body: body, answer: answer, saved: saved}
	}
	first := submit(apitest.BrokerTestPerson, true)
	second := submit("bob", false)
	if first.saved.ID == second.saved.ID {
		t.Fatalf("two owners received the same receipt %s", first.saved.ID)
	}
	tag, err := rig.Database.Pool.Exec(t.Context(),
		`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("expire both owners' ordinary keys: %v (%d rows)", err, tag.RowsAffected())
	}
	if err := platform.SweepRequestKeysForTest(t.Context(), rig.Database.Pool); err != nil {
		t.Fatalf("sweep both owners' ordinary keys: %v", err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); got != 0 {
		t.Fatalf("ordinary sweep left %d request keys for the two owners, want 0", got)
	}
	retry := func(sent submission) *httptest.ResponseRecorder {
		return rig.Serve(testserver.SignedRunReport(t, sent.worker.Broker, sent.worker.Token, sent.path, sent.body, key))
	}
	for _, sent := range []submission{first, second} {
		replayedAnswer := apitest.WantStatus(t, "replay this owner's report after the sweep", retry(sent), http.StatusOK)
		if !apitest.Replayed(replayedAnswer) || replayedAnswer.Body.String() != sent.answer.Body.String() {
			t.Fatalf("replay for %s returned %s, replayed %t, want %s",
				sent.saved.Session, replayedAnswer.Body.String(), apitest.Replayed(replayedAnswer), sent.answer.Body.String())
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, sent.saved.Issue); got != 1 {
			t.Fatalf("replay for %s left %d acceptance events, want 1", sent.saved.Session, got)
		}
	}

	rig.Broker.Says(first.worker.Token, ciphertoken.Introspection{Active: false})
	clock.Set(clock.Now().Add(10 * time.Minute))
	refused := retry(first)
	apitest.RequireRefused(t, refused, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
	if apitest.Replayed(refused) || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" ||
		strings.Contains(refused.Body.String(), first.saved.ID) || strings.Contains(refused.Body.String(), first.saved.Summary) {
		t.Fatalf("a revoked worker saw the original acceptance: %s", refused.Body.String())
	}
}

func TestAProjectedReplacementRefusesTheOlderLaunchBeforeBinding(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name        string
		first       time.Time
		replacement time.Time
		ordinal     int
		bind        bool
	}{
		{"ordinary start times", apitest.StepStart, apitest.StepEnd, 0, false},
		{"starts within one microsecond", apitest.StepStart.Add(100 * time.Nanosecond), apitest.StepStart.Add(200 * time.Nanosecond), 0, false},
		{"year zero starts", time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(0, 1, 2, 0, 0, 0, 0, time.UTC), 0, false},
		{"equal times refuse the lower ordinal report", apitest.StepStart, apitest.StepStart, 2, false},
		{"equal times bind the later ordinal", apitest.StepStart, apitest.StepStart, 2, true},
		{"a duplicate projected ordinal is unresolved", apitest.StepStart, apitest.StepStart, 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := testserver.NewLegionStatusRig(t)
			issue := rig.Issue(t, nil, "", "")
			daemon := rig.Credential(t, apitest.LegionDaemonToken)
			worker := testserver.NewBrokerCaller(t)
			token := apitest.LiveNamedToken(worker.Jkt)
			token.Session = "ses-replaced-before-binding"
			rig.Broker.Says("reporting-worker", token)
			prefix := "/api/v2/issues/" + issue
			binding := uuid.NewString()
			oldRun := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
			newRun := "11111111-1111-4111-8111-111111111111"
			started := apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject))
			first := apitest.WithFields(started, map[string]any{"started_at": test.first})
			replacement := apitest.WithFields(started, map[string]any{"started_at": test.replacement})
			if test.ordinal > 0 {
				first["start_ordinal"], replacement["start_ordinal"] = 1, test.ordinal
			}

			apitest.WantStatus(t, "project the first run",
				daemon.Send(t, http.MethodPut, prefix+"/steps/"+oldRun, first), http.StatusOK)
			apitest.WantStatus(t, "bind only the first launch", daemon.Send(t, http.MethodPut, prefix+"/runs/"+oldRun+"/launches/1"+apitest.DurableReportBind,
				map[string]any{"session": token.Session, "start": 1, "binding_id": binding}), http.StatusOK)
			apitest.WantStatus(t, "project the replacement's start before the old run's end",
				daemon.Send(t, http.MethodPut, prefix+"/steps/"+newRun, replacement), http.StatusOK)

			if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_nodes
				where kind = 'step' and id in ($1, $2) and attributes ? 'started_at' and not attributes ? 'ended_at'`, oldRun, newRun); got != 2 {
				t.Fatalf("projected open runs = %d, want 2", got)
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1`, issue); got != 1 {
				t.Fatalf("launch bindings = %d, want the original binding only", got)
			}
			if test.bind {
				apitest.WantStatus(t, "refuse binding the replacement with a different start ordinal", daemon.Send(t, http.MethodPut,
					prefix+"/runs/"+newRun+"/launches/1", map[string]any{
						"session": token.Session, "start": 3, "binding_id": uuid.NewString(),
					}), http.StatusConflict)
				apitest.WantStatus(t, "bind the replacement at the higher start ordinal", daemon.Send(t, http.MethodPut,
					prefix+"/runs/"+newRun+"/launches/1", map[string]any{
						"session": token.Session, "start": 2, "binding_id": uuid.NewString(),
					}), http.StatusOK)
				return
			}
			apitest.WantStatus(t, "refuse the old launch's first report",
				rig.Serve(testserver.SignedRunReport(t, worker, "reporting-worker", prefix+"/runs/"+oldRun+"/reports", map[string]any{
					"launch": 1, "binding_id": binding, "summary": "Finished work",
					"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Finished work"}`,
				}, uuid.NewString())), http.StatusConflict)
			if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); got != 0 {
				t.Fatalf("stored %d reports after refusing the superseded launch", got)
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, issue); got != 0 {
				t.Fatalf("published %d acceptance events after refusing the superseded launch", got)
			}
		})
	}
}

func TestMixedVersionReportAdmissionRequiresProvenStartOrdinals(t *testing.T) {
	t.Parallel()
	const low = "11111111-1111-4111-8111-111111111111"
	const high = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	for _, ids := range []struct{ name, old, new string }{
		{"older UUID sorts first", low, high}, {"older UUID sorts last", high, low},
	} {
		for _, upgrade := range []bool{true, false} {
			name := "legacy writer replaces a numbered launch"
			if upgrade {
				name = "numbered writer replaces an ended legacy run"
			}
			t.Run(name+"/"+ids.name, func(t *testing.T) {
				rig := testserver.NewLegionStatusRig(t)
				issue := rig.Issue(t, nil, "", "")
				daemon := rig.Credential(t, apitest.LegionDaemonToken)
				worker := testserver.NewBrokerCaller(t)
				token := apitest.LiveNamedToken(worker.Jkt)
				token.Session = "ses-mixed-version-report"
				rig.Broker.Says("mixed-report-worker", token)
				prefix := "/api/v2/issues/" + issue
				actor := apitest.DaemonSessionOf(apitest.BrokerTestProject)
				legacy := apitest.ImplementerStart(actor)
				oldBinding, newBinding := uuid.NewString(), uuid.NewString()
				project := func(id string, fields map[string]any) {
					t.Helper()
					apitest.WantStatus(t, "record a projected start", daemon.Send(t, http.MethodPut, prefix+"/steps/"+id, apitest.WithFields(legacy, fields)), http.StatusOK)
				}
				bind := func(id, bindingID string, ordinal int) *httptest.ResponseRecorder {
					return daemon.Send(t, http.MethodPut, prefix+"/runs/"+id+"/launches/1"+apitest.DurableReportBind, map[string]any{
						"session": token.Session, "start": ordinal, "binding_id": bindingID,
					})
				}
				if upgrade {
					project(ids.old, nil)
					apitest.WantStatus(t, "end the older unbound run", daemon.Send(t, http.MethodPut,
						prefix+"/steps/"+ids.old, apitest.ImplementerEnd(actor, "failed", apitest.StepEnd)), http.StatusOK)
					project(ids.new, map[string]any{"start_ordinal": 2})
					apitest.WantStatus(t, "refuse a new bind until the ended predecessor is backfilled", bind(ids.new, newBinding, 2), http.StatusConflict)
					project(ids.old, map[string]any{"start_ordinal": 1})
					project(ids.old, nil)
				} else {
					project(ids.old, map[string]any{"start_ordinal": 1})
					apitest.WantStatus(t, "bind the original numbered launch", bind(ids.old, oldBinding, 1), http.StatusOK)
					project(ids.new, nil)
					firstReport := map[string]any{"launch": 1, "binding_id": oldBinding, "summary": "Stopped work",
						"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Stopped work"}`}
					apitest.WantStatus(t, "refuse the old report once an unresolved run is projected",
						rig.Serve(testserver.SignedRunReport(t, worker, "mixed-report-worker", prefix+"/runs/"+ids.old+"/reports", firstReport, uuid.NewString())), http.StatusConflict)
					apitest.WantStatus(t, "replay the identical earlier binding despite unresolved currentness", bind(ids.old, oldBinding, 1), http.StatusOK)
					project(ids.new, map[string]any{"start_ordinal": 2})
				}
				if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); got != 0 {
					t.Fatalf("a refused write stored %d reports", got)
				}
				if got := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type in ('workflow.report.accepted','handoff.recorded')`, issue); got != 0 {
					t.Fatalf("a refused write stored %d report or handoff events", got)
				}
				apitest.WantStatus(t, "bind the new run after every ordinal is proven", bind(ids.new, newBinding, 2), http.StatusOK)
			})
		}
	}
}

func TestReportDowngradeSealsOnlyTheExactAbsentLaunch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	issue := rig.Issue(t, nil, "", "")
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	worker := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(worker.Jkt)
	token.Session = "ses-report-downgrade"
	rig.Broker.Says("downgrade-worker", token)
	rig.Broker.Says("downgrade-other-daemon", testserver.LiveDaemonTokenOf(worker.Jkt, "OTHER"))
	apitest.WantStatus(t, "authenticate the other project's daemon",
		rig.Serve(worker.Presenting(t, http.MethodGet, "/api/v1/whoami", "downgrade-other-daemon", nil)), http.StatusOK)
	prefix := "/api/v2/issues/" + issue
	run, neighborRun := uuid.NewString(), uuid.NewString()
	runPath := prefix + "/runs/" + run
	launch := func(n int) string { return fmt.Sprintf("%s/launches/%d", runPath, n) }
	start := apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject))
	start["start_ordinal"] = 1
	apitest.WantStatus(t, "project the launch's step", daemon.Send(t, http.MethodPut, prefix+"/steps/"+run, start), http.StatusOK)

	apitest.WantStatus(t, "ordinary retirement of an absent launch", daemon.Send(t, http.MethodDelete, launch(2), nil), http.StatusNotFound)
	foreign := rig.Serve(worker.Presenting(t, http.MethodDelete, launch(1)+"?downgrade=true", "downgrade-other-daemon", nil))
	if foreign.Code != http.StatusForbidden {
		t.Errorf("another project's retirement request = %d %s, want refusal", foreign.Code, foreign.Body.String())
	}
	binding := func() map[string]any {
		return map[string]any{"session": token.Session, "start": 1, "binding_id": uuid.NewString()}
	}
	for range 2 {
		response := daemon.Send(t, http.MethodDelete, launch(2)+"?downgrade=true", nil)
		var answer struct {
			Retired bool            `json:"retired"`
			Receipt json.RawMessage `json:"receipt"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil || !answer.Retired || answer.Receipt != nil {
			t.Errorf("retire the exact absent launch = %d %s, want confirmed retirement", response.Code, response.Body.String())
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launch_seals where issue_key=$1`, issue); got != 1 {
		t.Fatalf("two successful retirements stored %d seals, want one", got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key=$1`, issue); got != 0 {
		t.Fatalf("sealing an absent launch created %d launch bindings", got)
	}
	first := binding()
	apitest.WantStatus(t, "bind the lower neighboring launch the other daemon could not seal",
		daemon.Send(t, http.MethodPut, launch(1), first), http.StatusOK)
	apitest.WantStatus(t, "ordinary retirement still sees no launch", daemon.Send(t, http.MethodDelete, launch(2), nil), http.StatusNotFound)
	delayed := binding()
	if response := daemon.Send(t, http.MethodPut, launch(2), delayed); response.Code != http.StatusConflict {
		t.Errorf("delayed authenticated bind = %d %s, want a refusal after downgrade retirement", response.Code, response.Body.String())
	}
	submission := map[string]any{"launch": 2, "binding_id": delayed["binding_id"], "summary": "Delayed report",
		"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Delayed report"}`}
	apitest.RequireRefused(t, rig.Serve(testserver.SignedRunReport(t, worker, "downgrade-worker", runPath+"/reports", submission, uuid.NewString())),
		http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	apitest.WantStatus(t, "replay the identical earlier neighboring binding",
		daemon.Send(t, http.MethodPut, launch(1), first), http.StatusOK)
	apitest.WantStatus(t, "bind a later launch for the same run",
		daemon.Send(t, http.MethodPut, launch(3), binding()), http.StatusOK)
	apitest.WantStatus(t, "project a run in another step slot",
		daemon.Send(t, http.MethodPut, prefix+"/steps/"+neighborRun, apitest.WithFields(start, map[string]any{"step": 3})), http.StatusOK)
	apitest.WantStatus(t, "bind the same launch number for another step",
		daemon.Send(t, http.MethodPut, prefix+"/runs/"+neighborRun+"/launches/2", binding()), http.StatusOK)
	for _, tc := range []struct {
		number int
		code   string
		start  int
	}{
		{4, "RUN_REPORT_CONFLICT", 2},
		{5, "ISSUE_CLOSED", 1},
	} {
		if tc.code == "ISSUE_CLOSED" {
			if _, err := rig.Database.Pool.Exec(t.Context(), `update issues set closed_at = now() where key = $1`, issue); err != nil {
				t.Fatal(err)
			}
		}
		write := binding()
		write["start"] = tc.start
		apitest.RequireRefused(t, daemon.Send(t, http.MethodPut, launch(tc.number), write), http.StatusConflict, tc.code)
		if got := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "seal the exact bind Dispatch refused",
			daemon.Send(t, http.MethodDelete, launch(tc.number)+"?downgrade=true", nil), http.StatusOK)); !got.Retired || got.Receipt != nil {
			t.Fatalf("sealing the exact refused bind %s replied %+v", tc.code, got)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launch_seals where issue_key=$1 and run_id=$2 and launch=$3`,
			issue, run, tc.number); got != 1 {
			t.Fatalf("refused bind %s has %d exact seals, want one", tc.code, got)
		}
	}
}

func TestReportDowngradeReturnsStrandedAcceptedReceipts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		retired bool
		reason  string
	}{
		{"previously cancelled launch", true, "retired"},
		{"daemon found the original launch obsolete", false, "no longer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewLegionStatusRig(t)
			issue := rig.Issue(t, nil, "", "")
			daemon := rig.Credential(t, apitest.LegionDaemonToken)
			worker := testserver.NewBrokerCaller(t)
			token := apitest.LiveNamedToken(worker.Jkt)
			token.Session = "ses-obsolete-report"
			rig.Broker.Says("obsolete-report-worker", token)
			prefix := "/api/v2/issues/" + issue
			run, bindingID := uuid.NewString(), uuid.NewString()
			runPath := prefix + "/runs/" + run
			launchPath := runPath + "/launches/1"
			stepPath := prefix + "/steps/" + run
			actor := apitest.DaemonSessionOf(apitest.BrokerTestProject)
			binding := map[string]any{"session": token.Session, "start": 1, "binding_id": bindingID}
			submission := map[string]any{"launch": 1, "binding_id": bindingID, "summary": "Work held by the original session",
				"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Work held by the original session"}`}
			apitest.WantStatus(t, "start the original run", daemon.Send(t, http.MethodPut, stepPath, apitest.ImplementerStart(actor)), http.StatusOK)
			apitest.WantStatus(t, "bind the original launch", daemon.Send(t, http.MethodPut, launchPath+apitest.DurableReportBind, binding), http.StatusOK)
			writeReport := func(key string) *httptest.ResponseRecorder {
				return rig.Serve(testserver.SignedRunReport(t, worker, "obsolete-report-worker", runPath+"/reports", submission, key))
			}
			originalKey := uuid.NewString()
			original := apitest.WantStatus(t, "accept the original report", writeReport(originalKey), http.StatusOK)
			accepted := apitest.DecodeBody[report.Receipt](t, original)
			if !accepted.ForLaunch(issue, run, 1, token.Session) || accepted.Status != report.Accepted {
				t.Fatalf("the fixture did not accept the exact report: %+v", accepted)
			}
			downgrade := launchPath + "?downgrade=true"
			if tc.retired {
				apitest.WantStatus(t, "cancel through the existing route", daemon.Send(t, http.MethodDelete, launchPath+"?cancel=true", nil), http.StatusOK)
			} else {
				apitest.WantStatus(t, "project the original run as stopped", daemon.Send(t, http.MethodPut, stepPath, apitest.ImplementerEnd(actor, "stopped", apitest.StepEnd)), http.StatusOK)
				held := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "ordinary downgrade still yields accepted custody",
					daemon.Send(t, http.MethodDelete, downgrade, nil), http.StatusOK))
				if held.Retired || held.Receipt == nil || held.Receipt.ID != accepted.ID || held.Receipt.Status != report.Accepted {
					t.Fatalf("a standing report was changed without the original receipt ID: %+v", held)
				}
				unrelated := daemon.Send(t, http.MethodDelete, downgrade+"&obsolete_receipt="+uuid.NewString(), nil)
				if unrelated.Code != http.StatusConflict {
					t.Errorf("retirement with an unrelated obsolete receipt = %d %s, want 409", unrelated.Code, unrelated.Body.String())
				}
				downgrade += "&obsolete_receipt=" + accepted.ID
			}
			readExact := func() report.Receipt {
				t.Helper()
				return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the original receipt by ID",
					daemon.Send(t, http.MethodGet, runPath+"/reports/"+accepted.ID, nil), http.StatusOK))
			}
			if got := readExact(); got.Status != report.Accepted {
				t.Fatalf("the control changed the accepted receipt before exact downgrade: %+v", got)
			}
			for range 2 {
				response := daemon.Send(t, http.MethodDelete, downgrade, nil)
				if response.Code != http.StatusOK {
					t.Errorf("retire the stranded accepted receipt's launch = %d %s, want 200", response.Code, response.Body.String())
					continue
				}
				if answer := apitest.DecodeBody[report.Retirement](t, response); !answer.Retired || answer.Receipt != nil {
					t.Errorf("downgrade retirement = %+v, want confirmed retirement", answer)
				}
			}
			terminal := readExact()
			if terminal.ID != accepted.ID || terminal.Status != report.Returned || !strings.Contains(terminal.Reason, tc.reason) ||
				terminal.HandoffID != accepted.HandoffID || terminal.Body != accepted.Body || terminal.Session != accepted.Session {
				t.Errorf("expected the original report, returned with its reason, got %+v", terminal)
			}
			freshKey := apitest.WantStatus(t, "submit the same facts under a fresh key", writeReport(uuid.NewString()), http.StatusOK)
			if freshKey.Body.String() != original.Body.String() {
				t.Errorf("a fresh key changed the accepted answer: %s", freshKey.Body)
			}
			sameKey := apitest.WantStatus(t, "retry with the original acceptance key", writeReport(originalKey), http.StatusOK)
			if !apitest.Replayed(sameKey) || sameKey.Body.String() != original.Body.String() {
				t.Errorf("the original key failed to replay its accepted answer: %s", sameKey.Body)
			}
			if current := readExact(); current.ID != terminal.ID || current.Status != terminal.Status ||
				current.Reason != terminal.Reason || !current.Facts.SameAs(terminal.Facts) {
				t.Errorf("the retries changed the current returned receipt: %+v", current)
			}
			apitest.RequireRefused(t, daemon.Send(t, http.MethodPut, launchPath, binding), http.StatusConflict, "RUN_REPORT_CONFLICT")
			apitest.WantStatus(t, "replay the original exact durable binding",
				daemon.Send(t, http.MethodPut, launchPath+apitest.DurableReportBind, binding), http.StatusOK)
		})
	}
}

func TestSignedRetroReportRating(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	const session = "ses-retro-rating-worker"
	worker := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(worker.Jkt)
	token.Session = session
	rig.Broker.Says("retro-rating-worker", token)

	setup := func(t *testing.T, kind, role string) (issue, path, binding string) {
		t.Helper()
		issue = rig.Issue(t, nil, "", "")
		run := uuid.NewString()
		prefix := "/api/v2/issues/" + issue
		path = prefix + "/runs/" + run
		projection := apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject)), map[string]any{
			"kind": kind, "role": role, "step": 0, "type": "", "agent": "legion-leg-leg-1-" + role,
		})
		apitest.WantStatus(t, "project the "+kind+" run", daemon.Send(t, http.MethodPut, prefix+"/steps/"+run, projection), http.StatusOK)
		binding = uuid.NewString()
		apitest.WantStatus(t, "bind the report launch", daemon.Send(t, http.MethodPut, path+"/launches/1"+apitest.DurableReportBind, map[string]any{
			"session": session, "start": 1, "binding_id": binding,
		}), http.StatusOK)
		return issue, path, binding
	}
	send := func(t *testing.T, method, path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := worker.Presenting(t, method, path, "retro-rating-worker", body)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return rig.Serve(request)
	}

	t.Run("stores and replays the authored pair", func(t *testing.T) {
		issue, path, binding := setup(t, "retro", "architect")
		const reason = "  The plan put the tests first.\r\nThe review confirmed it.  "
		body := map[string]any{"launch": 1, "binding_id": binding, "summary": "Retro complete", "rating": 4, "rating_reason": reason}
		key := uuid.NewString()
		type ratedReceipt struct {
			ID     string          `json:"id"`
			Rating json.RawMessage `json:"rating"`
			Reason string          `json:"rating_reason"`
		}
		first := apitest.WantStatus(t, "accept a signed retro rating", send(t, http.MethodPut, path+"/reports", body, key), http.StatusOK)
		id := apitest.DecodeBody[ratedReceipt](t, first).ID
		if id == "" {
			t.Fatal("report returned no receipt ID")
		}
		check := func(name string, response *httptest.ResponseRecorder) {
			t.Helper()
			got := apitest.DecodeBody[ratedReceipt](t, apitest.WantStatus(t, name, response, http.StatusOK))
			if got.ID != id || string(got.Rating) != "4" || got.Reason != reason {
				t.Errorf("%s returned %+v, want receipt %s with integer rating 4 and the exact authored reason", name, got, id)
			}
		}
		check("submission", first)
		check("standing read", send(t, http.MethodGet, path+"/report", nil, ""))
		check("exact read", send(t, http.MethodGet, path+"/reports/"+id, nil, ""))
		for _, changed := range []map[string]any{
			{"rating": 5},
			{"rating_reason": "I revised the rating reason."},
			{"rating": nil, "rating_reason": nil},
		} {
			got := send(t, http.MethodPut, path+"/reports", apitest.WithFields(body, changed), uuid.NewString())
			if got.Code != http.StatusConflict {
				t.Errorf("replay with %v returned %d %s, want 409", changed, got.Code, got.Body.String())
			}
		}
		lost, err := rig.Database.Pool.Exec(t.Context(), `
			update request_keys set status = null, headers = null, response = null, leased_at = now() - interval '1 hour'
			where idempotency_key = $1 and committed_at is not null
		`, key)
		if err != nil || lost.RowsAffected() != 1 {
			t.Fatalf("discard the committed HTTP answer: %v (%d rows)", err, lost.RowsAffected())
		}
		recovered := send(t, http.MethodPut, path+"/reports", body, key)
		check("recovery from a lost response", recovered)
		if !apitest.Replayed(recovered) {
			t.Error("the recovered response is not marked as replayed")
		}
		check("durable replay under a fresh HTTP key", send(t, http.MethodPut, path+"/reports", body, uuid.NewString()))
		check("exact reread after changed replays", send(t, http.MethodGet, path+"/reports/"+id, nil, ""))
		var storedRating int
		var storedReason string
		if err := rig.Database.Pool.QueryRow(t.Context(),
			`select rating, rating_reason from workflow_run_reports where issue_key = $1 and id = $2`, issue, id,
		).Scan(&storedRating, &storedReason); err != nil || storedRating != 4 || storedReason != reason {
			t.Errorf("stored rating = %d, reason = %q, error = %v", storedRating, storedReason, err)
		}
	})

	t.Run("implementer reports a retro without an implementation handoff", func(t *testing.T) {
		_, path, binding := setup(t, "retro", "implementer")
		reason := strings.Repeat("é", 2000)
		body := map[string]any{"launch": 1, "binding_id": binding, "summary": "Retro complete",
			"commit": "0123456789abcdef0123456789abcdef01234567", "rating": 1, "rating_reason": reason}
		response := apitest.WantStatus(t, "accept the implementation worker's retro", send(t, http.MethodPut, path+"/reports", body, uuid.NewString()), http.StatusOK)
		got := apitest.DecodeBody[map[string]json.RawMessage](t, response)
		if string(got["rating"]) != "1" || string(got["rating_reason"]) != fmt.Sprintf("%q", reason) || got["handoff_id"] != nil {
			t.Error("the retro receipt must contain the authored rating and reason and no handoff ID")
		}
	})

	for _, tc := range []struct {
		name, kind string
		facts      map[string]any
	}{
		{"missing rating", "retro", map[string]any{"rating_reason": "It fit the work."}},
		{"missing reason", "retro", map[string]any{"rating": 4}},
		{"below scale", "retro", map[string]any{"rating": 0, "rating_reason": "It fit the work."}},
		{"above scale", "retro", map[string]any{"rating": 6, "rating_reason": "It fit the work."}},
		{"blank Unicode reason", "retro", map[string]any{"rating": 4, "rating_reason": " \t\u0085"}},
		{"too many code points", "retro", map[string]any{"rating": 4, "rating_reason": strings.Repeat("é", 2001)}},
		{"fractional rating", "retro", map[string]any{"rating": 4.5, "rating_reason": "It fit the work."}},
		{"string rating", "retro", map[string]any{"rating": "4", "rating_reason": "It fit the work."}},
		{"non-retro", "merge", map[string]any{"rating": 4, "rating_reason": "It fit the work."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := "architect"
			if tc.kind == "merge" {
				role = "merger"
			}
			issue, path, binding := setup(t, tc.kind, role)
			body := apitest.WithFields(map[string]any{"launch": 1, "binding_id": binding, "summary": "Complete", "commit": "0123456789abcdef0123456789abcdef01234567"}, tc.facts)
			response := send(t, http.MethodPut, path+"/reports", body, uuid.NewString())
			if response.Code != http.StatusBadRequest {
				t.Errorf("report returned %d, want 400", response.Code)
			}
			if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); count != 0 {
				t.Errorf("the refused input wrote %d report receipts", count)
			}
		})
	}

	t.Run("keeps the original unrated receipt shape", func(t *testing.T) {
		_, path, binding := setup(t, "retro", "architect")
		body := map[string]any{"launch": 1, "binding_id": binding, "summary": "Unrated retro"}
		first := apitest.WantStatus(t, "accept an unrated submission", send(t, http.MethodPut, path+"/reports", body, uuid.NewString()), http.StatusOK)
		fields := apitest.DecodeBody[map[string]json.RawMessage](t, first)
		id := apitest.DecodeBody[report.Receipt](t, first).ID
		if id == "" || fields["rating"] != nil || fields["rating_reason"] != nil {
			t.Fatalf("unexpected fields in the unrated receipt: %s", first.Body.String())
		}
		delete(fields, "write_recipients")
		for _, got := range []*httptest.ResponseRecorder{
			send(t, http.MethodGet, path+"/reports/"+id, nil, ""),
			send(t, http.MethodPut, path+"/reports", apitest.WithFields(body, map[string]any{"rating": nil, "rating_reason": nil}), uuid.NewString()),
		} {
			apitest.WantStatus(t, "read or replay the original receipt", got, http.StatusOK)
			read := apitest.DecodeBody[map[string]json.RawMessage](t, got)
			delete(read, "write_recipients")
			if !reflect.DeepEqual(read, fields) {
				t.Errorf("receipt shape changed from %s to %s", first.Body.String(), got.Body.String())
			}
		}
	})
}

func TestRunReportRejectsNewDecisionBlocksAndReplaysStoredSummary(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	issue := rig.Issue(t, nil, "", "")
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	run, binding := uuid.NewString(), uuid.NewString()
	const session = "ses-report-summary-worker"
	worker := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(worker.Jkt)
	token.Session = session
	rig.Broker.Says("report-summary-worker", token)

	prefix := "/api/v2/issues/" + issue
	runPath := prefix + "/runs/" + run
	apitest.WantStatus(t, "record the implementation run", daemon.Send(t, http.MethodPut, prefix+"/steps/"+run,
		apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject))), http.StatusOK)
	apitest.WantStatus(t, "bind the worker's launch", daemon.Send(t, http.MethodPut, runPath+"/launches/1"+apitest.DurableReportBind,
		map[string]any{"session": session, "start": 1, "binding_id": binding}), http.StatusOK)
	submit := func(summary string) *httptest.ResponseRecorder {
		return rig.Serve(testserver.SignedRunReport(t, worker, "report-summary-worker", runPath+"/reports", map[string]any{
			"launch": 1, "binding_id": binding, "summary": summary,
			"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"The handoff is ready."}`,
		}, uuid.NewString()))
	}
	requireWrites := func(want int64) {
		t.Helper()
		for _, query := range []string{
			`select count(*) from workflow_run_reports where issue_key = $1`,
			`select count(*) from handoffs where issue_key = $1`,
			`select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`,
		} {
			if got := apitest.CountRows(t, rig.Database, query, issue); got != want {
				t.Errorf("%s returned %d, want %d", query, got, want)
			}
		}
	}
	apitest.RequireRefused(t, submit(apitest.TheDecisionBlock), http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	requireWrites(0)

	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept an ordinary summary", submit("Ready for review"), http.StatusOK))
	// Model a receipt committed by a build that accepted an ask block in its summary. That build kept
	// no acceptance, so a retry is answered from the receipt itself.
	apitest.SeedExec(t, rig.Database, "forget the acceptance", `delete from workflow_run_report_acceptances where receipt_id = $1`, accepted.ID)
	tag, err := rig.Database.Pool.Exec(t.Context(), `update workflow_run_reports set summary = $2 where id = $1`,
		accepted.ID, apitest.TheDecisionBlock)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the prior build's summary: changed %d rows: %v", tag.RowsAffected(), err)
	}
	response := apitest.WantStatus(t, "retry the stored summary under a new request key", submit(apitest.TheDecisionBlock), http.StatusOK)
	replayed := apitest.DecodeBody[report.Receipt](t, response)
	if replayed.ID != accepted.ID || replayed.Summary != apitest.TheDecisionBlock || replayed.Status != report.Accepted {
		t.Fatalf("replayed receipt = %+v, want accepted receipt %s with its stored summary", replayed, accepted.ID)
	}
	requireWrites(1)
}
