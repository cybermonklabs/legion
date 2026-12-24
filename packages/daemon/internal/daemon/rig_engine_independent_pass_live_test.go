//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() { registerEngineContractCase("independent-pass", testEngineIndependentPass) }

func testEngineIndependentPass(t *testing.T) {
	r := startEngineContract(t)
	w := &rankWindow{t: t, repo: rankWindowRepo}
	w.origin()
	w.worker = w.startWorker()
	w.github = newRankWindowGitHub(t, w.repo, w.base)
	w.github.url = githubtest.Server(t, githubtest.Spec{Handle: w.github.serve})
	var err error
	w.ci, err = r.nats.js.KeyValue(t.Context(), rankCIBucket)
	if err != nil {
		t.Fatal(err)
	}
	d := r.startDispatchWithGitHub(w.github.url, "DISPATCH_MERGE_WINDOW_REPOS="+w.repo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL="+w.worker, "DISPATCH_MERGE_BOT_MODES="+w.repo+"=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES="+w.repo+"=2", "DISPATCH_TEST_MERGE_BOT_FAST=1")
	tap := r.startTap(true)
	key := createScratchDispatchIssue(t, d.base)
	var ordinary struct{ Key string }
	dispatchCall(t, d.base, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": "An ordinary change"}, &ordinary)
	architect, worker, daemon := r.token("architect", "LEGION"), r.token("worker", "LEGION"), r.token("daemon", "LEGION")
	workerSession, architectSession := r.caller(worker).Session, r.caller(architect).Session
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	write := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	write(`update issues set repo=$2,assignee='smoke' where key=any($1)`, []string{key, ordinary.Key}, w.repo)
	write(`update issues set mode='a2',status='in_progress' where key=$1`, key)
	send := func(method, endpoint string, body any, caller func(*http.Request)) []byte {
		t.Helper()
		status, wire := dispatchAnswerWith(t, d.base, method, endpoint, body, caller)
		if status != http.StatusOK {
			t.Fatalf("%s %s: HTTP %d: %s", method, endpoint, status, wire)
		}
		return wire
	}
	path := "/api/v2/issues/" + key
	send(http.MethodPut, path+"/claim", map[string]any{"actor": map[string]string{"kind": "session", "id": architectSession}}, architect)
	revision := func() int64 {
		t.Helper()
		var n int64
		if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const enginePull, ordinaryPull = 31, 32
	open := func(issue string, number int, name string) string {
		t.Helper()
		head := w.commit(w.base, issue+" publishes "+name, map[string]string{name: name + "\n"})
		w.github.put(rankWindowPull{Number: number, Head: head, HeadRef: "legion/" + issue, BaseRef: "main",
			Title: issue + ": publish " + name, Body: statesClaim(issue), ApprovedAt: time.Now().UTC()})
		w.passed(number, head)
		return head
	}
	head := open(key, enginePull, "engine.txt")
	ordinaryHead := open(ordinary.Key, ordinaryPull, "ordinary.txt")
	send(http.MethodPut, "/api/v2/issues/"+ordinary.Key+"/steps/"+uuid.NewString(), map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": time.Now().UTC().Format(time.RFC3339Nano), "repo": w.repo, "pull_request": ordinaryPull, "end_commit": ordinaryHead,
	}, signedInAsThePerson)
	testwait.WithinPolling(t, rankWindowWait, testwait.Poll, "both attributed pull request heads", func() bool {
		var attributed int
		return db.QueryRow(t.Context(), `select count(*) from pull_request_heads where repo=$1
			and ((number=$2 and issue_key=$3) or (number=$4 and issue_key=$5))`, w.repo, enginePull, key, ordinaryPull, ordinary.Key).Scan(&attributed) == nil && attributed == 2
	})
	send(http.MethodPut, path+"/work-record/delivery-set", engineevent.EngineDeliverySetRequest{RequestID: uuid.NewString(),
		RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision(), AuthorityEpoch: 1, VerificationVersion: 1, Delivers: "repository",
		PullRequests: []engineevent.EngineDeliveryPullRequest{{Repo: w.repo, Number: enginePull, TaskID: "implementation", CarrierIssue: key}},
	}, architect)
	send(http.MethodPost, path+"/acceptances", engineevent.EngineAcceptanceRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
		ExpectedRevision: revision(), AuthorityEpoch: new(int64(1)), TaskID: "implementation", AcceptedCommit: head, WorkRound: 1}, architect)
	report := func(role, session, agent string, who func(*http.Request), attests []string) {
		t.Helper()
		request, attempt := uuid.NewString(), uuid.NewString()
		write(`insert into work_session_requests(request_id,issue_key,task_id,role) values($1,$2,'implementation',$3)`, request, key, role)
		send(http.MethodPost, path+"/session-facts", engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: 1,
			ModeEpoch: 1, ExpectedRevision: revision(), AuthorityEpoch: json.RawMessage("null"), RequestIDOfSession: &request,
			SessionAttempt: attempt, SessionID: &session, AgentKey: &agent, Role: role, State: "running", Cause: "running"}, daemon)
		send(http.MethodPost, path+"/work-record/reports", engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1,
			ModeEpoch: 1, ExpectedRevision: revision(), SessionRequestID: request, SessionAttempt: &attempt, Outcome: "pass", WorkRound: 1,
			Summary: "Checked the pull request", Attests: attests, FailedTasks: []string{}, Evidence: engineevent.EngineReportEvidence{
				PullRequests: []engineevent.EnginePullRequestHead{{Repo: w.repo, Number: enginePull, Head: head}},
			}}, who)
	}
	report("implementer", workerSession, "writer", worker, []string{})
	report("tester", architectSession, "writer", architect, []string{"implementation"})
	var failedEvent string
	if err := db.QueryRow(t.Context(), `select e.engine_payload->>'event_id' from events e
		where e.issue_key=$1 and e.type='pull_request.independent_pass_changed' and e.payload->'payload'->>'state'='failed'`, key).Scan(&failedEvent); err != nil {
		t.Fatalf("the implementer's second session published no failed independent pass: %v", err)
	}
	tap.await("notifications.dispatch.engine.LEGION."+key+".pull_request.independent_pass_changed", failedEvent)
	awaitReadiness := func(wantEngine bool) {
		t.Helper()
		var group rankBotGroup
		testwait.WithinPolling(t, rankWindowWait, testwait.Poll, fmt.Sprintf("ordinary member ready; engine member ready=%t", wantEngine), func() bool {
			var read struct{ Groups []rankBotGroup }
			dispatchCall(t, d.base, http.MethodGet, "/api/v2/merge-bot/groups?repo="+w.repo+"&day="+time.Now().UTC().Format(time.DateOnly), nil, &read)
			if len(read.Groups) == 0 {
				return false
			}
			group = read.Groups[len(read.Groups)-1]
			var ordinaryReady, engineReady, engineHeld bool
			for _, member := range group.Members {
				ordinaryReady = ordinaryReady || member.Number == ordinaryPull
				engineReady = engineReady || member.Number == enginePull
			}
			for _, left := range group.LeftOut {
				engineHeld = engineHeld || left.Number == enginePull && left.Reason == "issue_results_not_passed"
			}
			return ordinaryReady && engineReady == wantEngine && engineHeld != wantEngine
		})
		t.Logf("merge bot group: %+v", group)
	}
	awaitReadiness(false)
	report("tester", workerSession, "fresh:tester", worker, []string{"implementation"})
	awaitReadiness(true)
}
