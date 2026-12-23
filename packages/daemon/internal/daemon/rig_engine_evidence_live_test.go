//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() {
	registerEngineContractCase("acceptance", testEngineEvidence)
	registerEngineContractCase("review-receipt", testEngineEvidence)
}

func testEngineEvidence(t *testing.T) {
	r := startEngineContract(t)
	github := newDoneByChecksGitHub(t)
	const repo = liveRepo
	githubURL, err := url.Parse(github.url)
	if err != nil {
		t.Fatal(err)
	}
	baseGitHub := httputil.NewSingleHostReverseProxy(githubURL)
	githubForEvidence := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		const repositoryID = 551
		if req.Method == http.MethodGet && req.URL.Path == "/repos/"+repo {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": repositoryID, "full_name": repo, "default_branch": "main"})
			return
		}
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/access_tokens") {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, "cannot read token fixture request", http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			var mint struct {
				RepositoryIDs []int             `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if json.Unmarshal(body, &mint) == nil && len(mint.RepositoryIDs) != 0 {
				if !slices.Equal(mint.RepositoryIDs, []int{repositoryID}) || len(mint.Permissions) != 1 || mint.Permissions["contents"] != "read" {
					t.Errorf("GitHub token did not request read of this repository: %+v", mint)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"token": "evidence-fixture-token",
					"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "repository_selection": "selected",
					"permissions":  map[string]string{"contents": "read", "metadata": "read"},
					"repositories": []any{map[string]any{"id": repositoryID, "full_name": repo}},
				})
				return
			}
		}
		baseGitHub.ServeHTTP(w, req)
	}))
	t.Cleanup(githubForEvidence.Close)
	first, sibling, ownPush, baseMerge, base := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40), strings.Repeat("4", 40), strings.Repeat("5", 40)
	classifier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/livez" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if req.URL.Path != "/v1/forward-merges" {
			http.NotFound(w, req)
			return
		}
		var in struct {
			Repo, Base string
			Pairs      []struct{ From, To string }
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil || in.Repo != repo || in.Base != base || len(in.Pairs) == 0 {
			t.Errorf("bad comparison request: %+v (%v)", in, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		answers := make([]map[string]any, 0, len(in.Pairs))
		for _, pair := range in.Pairs {
			if pair.From == pair.To {
				t.Error("an unchanged head was sent to the classifier")
			}
			answers = append(answers, map[string]any{"pair": map[string]string{"from": pair.From, "to": pair.To},
				"base_merges_only": pair.From == sibling && pair.To == baseMerge, "forward_merge_only": false, "conflict_merges": []string{}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	t.Cleanup(classifier.Close)
	d := r.startDispatchWithGitHub(githubForEvidence.URL, "DISPATCH_MERGE_WINDOW_WORKER_URL="+classifier.URL)
	tap := r.startTap(true)
	key := createScratchDispatchIssue(t, d.base)
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err := db.Exec(t.Context(), `update issues set mode='a2',status='in_progress' where key=$1`, key); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		number int
		head   string
	}{{41, first}, {42, sibling}} {
		if _, err := db.Exec(t.Context(), `insert into pull_request_heads(repo,number,issue_key,head_ref,head_sha,base_ref,state,checked_at)
		 values ($1,$2,$3,'work',$4,$5,'open',now())`, repo, row.number, key, row.head, base); err != nil {
			t.Fatal(err)
		}
	}
	architect, worker, daemon, runtime := r.token("architect", "LEGION"), r.token("worker", "LEGION"), r.token("daemon", "LEGION"), r.token("runtime", "LEGION")
	path := "/api/v2/issues/" + key
	send := func(method, endpoint string, body any, caller func(*http.Request)) []byte {
		t.Helper()
		status, wire := dispatchAnswerWith(t, d.base, method, endpoint, body, caller)
		if status != http.StatusOK {
			t.Fatalf("%s %s: HTTP %d: %s", method, endpoint, status, wire)
		}
		return wire
	}
	decode := func(wire []byte, out any) {
		t.Helper()
		if err := json.Unmarshal(wire, out); err != nil {
			t.Fatalf("%s: %v", wire, err)
		}
	}
	send(http.MethodPut, path+"/claim", map[string]any{"actor": map[string]string{"kind": "session", "id": r.caller(architect).Session}}, architect)
	var revision int64
	if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	set := engineevent.EngineDeliverySetRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: 1,
		VerificationVersion: 1, Delivers: "repository", PullRequests: []engineevent.EngineDeliveryPullRequest{
			{Repo: repo, Number: 41, TaskID: "first", CarrierIssue: key}, {Repo: repo, Number: 42, TaskID: "sibling", CarrierIssue: key},
		}}
	send(http.MethodPut, path+"/work-record/delivery-set", set, architect)
	for _, row := range []struct{ task, head string }{{"first", first}, {"sibling", sibling}} {
		send(http.MethodPost, path+"/acceptances", engineevent.EngineAcceptanceRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
			ExpectedRevision: revision, AuthorityEpoch: new(int64(1)), TaskID: row.task, AcceptedCommit: row.head, WorkRound: 1}, architect)
	}
	action, err := json.Marshal(engineevent.EngineSessionRequestAction{ActionID: uuid.NewString(), Kind: "session_request", TaskID: "first", Role: "reviewer",
		Brief: "Review this pull request", Checkout: engineevent.EngineCheckout{Repo: repo, Ref: "work", Commit: &first}, Inputs: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	var start engineevent.EngineHTTPAnswer
	decode(send(http.MethodPost, path+"/work-record/decisions", engineevent.EngineWorkDecisionRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
		ExpectedRevision: revision, AuthorityEpoch: new(int64(1)), ExpectedRecordRevision: 1, ObligationIDs: []string{}, Defer: []engineevent.EngineObligationDeferral{},
		Actions: []json.RawMessage{action}}, architect), &start)
	var started engineevent.EngineRequestWorkDecisionResult
	decode(start.Result, &started)
	if len(started.Actions) != 1 || started.Actions[0].RuntimeHandle == nil || started.Actions[0].RequestID == nil {
		t.Fatalf("missing review request: %+v", started)
	}
	var handle engineevent.EngineRuntimeHandle
	decode(send(http.MethodGet, "/api/v2/runtime-handles/"+*started.Actions[0].RuntimeHandle, nil, runtime), &handle)
	if handle.ReviewRound == nil || len(handle.ReviewRound.PullRequests) != 1 || handle.ReviewRound.PullRequests[0].Head != first {
		t.Fatalf("review not pinned: %+v", handle)
	}
	attempt := uuid.NewString()
	send(http.MethodPost, path+"/session-facts", engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		AuthorityEpoch: json.RawMessage("null"), RequestIDOfSession: started.Actions[0].RequestID, SessionAttempt: attempt, SessionID: new(r.caller(worker).Session),
		AgentKey: new("fresh:" + attempt), Role: "reviewer", State: "running", Cause: "running"}, daemon)
	running := tap.await("notifications.dispatch.engine.LEGION."+key+".session.fact_recorded", "")
	var fact engineevent.SessionFactRecordedEngine
	if err := json.Unmarshal(running.Payload, &fact.Payload); err != nil || fact.Payload.RequestID == nil ||
		*fact.Payload.RequestID != *started.Actions[0].RequestID || fact.Payload.State != "running" ||
		!slices.Equal(running.PayloadKeys, []string{"request_id", "state"}) {
		t.Fatalf("engine feed did not publish the running request without subject data: %s (%v)", running.Payload, err)
	}
	send(http.MethodPost, path+"/work-record/reports", engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		SessionRequestID: *started.Actions[0].RequestID, SessionAttempt: &attempt, WorkRound: 1, Outcome: "pass", Summary: "Approve original head",
		RoundID: &handle.ReviewRound.RoundID, Attests: []string{}, FailedTasks: []string{}, Evidence: engineevent.EngineReportEvidence{PullRequests: handle.ReviewRound.PullRequests}}, worker)
	if _, err := db.Exec(t.Context(), `update pull_request_heads set head_sha=case when number=41 then $2 else $3 end where issue_key=$1`, key, ownPush, baseMerge); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `select check_states_owe($1)`, key); err != nil {
		t.Fatal(err)
	}
	await := func(kind, condition string, want []string) {
		t.Helper()
		var id string
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "typed "+kind, func() bool {
			return db.QueryRow(t.Context(), `select engine_payload->>'event_id' from events
			where issue_key=$1 and type=$2 and engine_payload->'payload' @> $3::jsonb order by seq desc limit 1`, key, kind, condition).Scan(&id) == nil
		})
		got := tap.await("notifications.dispatch.engine.LEGION."+key+"."+kind, id)
		if !slices.Equal(got.PayloadKeys, want) {
			t.Fatalf("unexpected engine payload for %s: %v", kind, got.PayloadKeys)
		}
	}
	await("evidence.standing_changed", `{"standing":"stale"}`, []string{"evidence_id", "standing"})
	await("review.ready_changed", `{"state":"superseded","round_id":"`+handle.ReviewRound.RoundID+`"}`, []string{"round_id", "state"})
	await("review.ready_changed", `{"state":"pending"}`, []string{"round_id", "state"})
	var standing []engineevent.EngineAcceptanceStanding
	decode(send(http.MethodGet, path+"/acceptance-standing", nil, architect), &standing)
	if len(standing) != 2 || standing[0].TaskID != "first" || standing[0].Standing != "stale" || standing[1].TaskID != "sibling" || standing[1].Standing != "holds" {
		t.Fatalf("own push and base-only merge must differ: %+v", standing)
	}
}
