package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cireconcile"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const (
	attemptsProject  = "RRW"
	attemptsBuild    = "build / test"
	attemptsLint     = "lint / lint"
	attemptsDocs     = "docs / docs"
	attemptsCodeQL   = "CodeQL"
	attemptsCI       = ".github/workflows/ci.yaml"
	attemptsLintFlow = ".github/workflows/lint.yaml"
	attemptsMainFlow = ".github/workflows/main.yaml"
)

var (
	attemptsUnread    = rulesCheckState{Answer: "unknown", Reason: "read_failed", CICase: "read_failed"}
	attemptsPass      = rulesCheckState{Answer: "yes", CICase: "success", Roles: []string{"ci"}}
	attemptsAbsent    = rulesCheckState{Answer: "no", Reason: "no_result", CICase: "absent"}
	attemptsAmbiguous = rulesCheckState{Answer: "no", Reason: "no_result", CICase: "ambiguous"}
)

func attemptsHead(number int) string { return fmt.Sprintf("7388e2e%033d", number) }

func attemptsSuite(number, k int) int64      { return int64(number*10000 + k) }
func attemptsRunID(number, k int) int64      { return int64(number*100 + k) }
func attemptsCheckRunID(number, k int) int64 { return int64(number*1000 + k) }

func attemptsAt(clock string) string { return "2026-12-03T" + clock + "Z" }

func attemptsWorkflowRun(number, k int, path, event string, attempt int, started string) rulesWorkflowRun {
	return rulesWorkflowRun{
		ID: attemptsRunID(number, k), CheckSuiteID: attemptsSuite(number, k), Path: path, Event: event,
		RunAttempt: attempt, RunStartedAt: started, Conclusion: "success",
	}
}

func attemptsCheckRun(number, j int, name, conclusion string, k int, started, completed string) map[string]any {
	run := rulesSuiteRun(attemptsCheckRunID(number, j), name, conclusion, attemptsSuite(number, k), started)
	if conclusion != "" {
		run["completed_at"] = completed
	}
	return run
}

func attemptsWorkflowJob(head string, attempt rulesWorkflowRun, run map[string]any) map[string]any {
	return map[string]any{
		"action": "completed",
		"workflow_job": map[string]any{
			"id": run["id"], "run_id": attempt.ID, "run_attempt": attempt.RunAttempt, "head_sha": head, "name": run["name"],
			"status": run["status"], "conclusion": run["conclusion"], "started_at": run["started_at"], "completed_at": run["completed_at"],
		},
		"repository":   rulesRepository(rulesRepo),
		"installation": map[string]any{"id": rulesInstallations[rulesRepo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func attemptsCICheck(id, name string) string {
	return rulesCheckBlock(id, fmt.Sprintf("when=%q ci_check=%q ", "before_merge", name), "The job "+name+" passes at the head.")
}

func (s *rulesServer) attemptsIssue(t *testing.T, title, verification string) string {
	t.Helper()
	return s.issue(t, attemptsProject, title, rulesRepo, verification)
}

type preRunsRecord struct {
	Owner            string                                `json:"owner"`
	Repo             string                                `json:"repo"`
	Number           string                                `json:"number"`
	SHA              string                                `json:"sha"`
	Checks           map[string]preRunsCheck               `json:"checks"`
	Suites           map[string]preRunsSuite               `json:"suites"`
	ChecksByApp      map[string]map[string]cirecord.AppRun `json:"checks_by_app,omitempty"`
	Statuses         map[string]preRunsStatus              `json:"statuses,omitempty"`
	LastEventAt      int64                                 `json:"last_event_at"`
	Generation       uint64                                `json:"generation"`
	EmittedCount     uint64                                `json:"emitted_count"`
	SettledEmitted   bool                                  `json:"settled_emitted"`
	Claim            *cirecord.SettlementClaim             `json:"claim,omitempty"`
	Overflowed       bool                                  `json:"overflowed,omitempty"`
	Webhook          bool                                  `json:"webhook,omitempty"`
	WebhookAt        int64                                 `json:"webhook_at,omitempty"`
	Schema           int                                   `json:"schema,omitempty"`
	VerifiedRev      uint64                                `json:"verified_rev,omitempty"`
	VerifiedStream   int64                                 `json:"verified_stream,omitempty"`
	VerifyHeldRev    uint64                                `json:"verify_held_rev,omitempty"`
	VerifyHeldStream int64                                 `json:"verify_held_stream,omitempty"`
	VerifyHeldAt     int64                                 `json:"verify_held_at,omitempty"`
	VerifyStopped    string                                `json:"verify_stopped,omitempty"`
	VerifyStops      int                                   `json:"verify_stops,omitempty"`
	VerifyRetryAt    int64                                 `json:"verify_retry_at,omitempty"`
	SettledHash      string                                `json:"settled_hash,omitempty"`
}

type preRunsCheck struct {
	Name          string                `json:"name,omitempty"`
	CheckRunID    uint64                `json:"check_run_id,omitempty"`
	URL           string                `json:"url"`
	Status        string                `json:"status"`
	Conclusion    string                `json:"conclusion"`
	ObservedAt    string                `json:"observed_at"`
	StartedAt     string                `json:"started_at,omitempty"`
	AppID         string                `json:"app_id,omitempty"`
	MergeWindow   bool                  `json:"merge_window,omitempty"`
	MergeBot      bool                  `json:"merge_bot,omitempty"`
	Concluded     cirecord.ConcludedRun `json:"concluded,omitzero"`
	BeforeCIOKEnd cirecord.CIOKRun      `json:"before_ci_ok_end,omitzero"`
}

type preRunsSuite struct {
	ID            string `json:"id"`
	AppID         string `json:"app_id"`
	Status        string `json:"status"`
	Conclusion    string `json:"conclusion"`
	ObservedAt    string `json:"observed_at"`
	NoPullRequest bool   `json:"no_pull_request,omitempty"`
}

type preRunsStatus struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	CreatedAt   string `json:"created_at"`
	URL         string `json:"url"`
	Description string `json:"description"`
	ObservedAt  int64  `json:"observed_at"`
}

func attemptsRewriteBeforeRuns(t *testing.T, records natsgo.KeyValue, number int, head string) {
	t.Helper()
	key := cirecord.Key(rulesOwner, rulesName, strconv.Itoa(number), head)
	for try := 1; ; try++ {
		entry, err := records.Get(key)
		if err != nil {
			t.Fatalf("read the CI record %s: %v", key, err)
		}
		var record preRunsRecord
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			t.Fatalf("decode the CI record %s in the record's shape before its runs member: %v", key, err)
		}
		value, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("encode the CI record %s: %v", key, err)
		}
		if _, err := records.Update(key, value, entry.Revision()); err == nil {
			return
		} else if try == 5 {
			t.Fatalf("write the CI record %s in the record's shape before its runs member: %v", key, err)
		}
	}
}

func requireSuiteFacts(t *testing.T, records natsgo.KeyValue, number int, head string, run rulesWorkflowRun, attempts ...cirecord.Attempt) {
	t.Helper()
	state, found := attemptsRecord(t, records, number, head)
	suite := strconv.FormatInt(run.CheckSuiteID, 10)
	got := state.SuiteFacts[suite]
	want := cirecord.SuiteFacts{Path: run.Path, Event: run.Event, RunID: strconv.FormatInt(run.ID, 10), Attempts: attempts}
	t.Logf("the record of #%d at %s holds of suite %s: %+v", number, head, suite, got)
	if !found || got.Path != want.Path || got.Event != want.Event || got.RunID != want.RunID || got.Listed || !slices.Equal(got.Attempts, want.Attempts) {
		t.Errorf("the record of #%d at %s (found %t) holds of suite %s %+v, want %+v", number, head, found, suite, got, want)
	}
}

func attemptsRecordedRun(state cirecord.State, name string, id int64) (cirecord.Check, bool) {
	key := contracts.CheckNameKey(name)
	if check, held := state.Checks[key]; held && uint64(check.CheckRunID) == uint64(id) {
		return check, true
	}
	for _, check := range state.Runs[key] {
		if uint64(check.CheckRunID) == uint64(id) {
			return check, true
		}
	}
	return cirecord.Check{}, false
}

func attemptsSetRunID[T ~uint64](field *T, id int64) { *field = T(id) }

func (s *rulesServer) attemptsRow(t *testing.T, number int) (read, whole string) {
	t.Helper()
	if err := s.database.Pool.QueryRow(t.Context(),
		`select coalesce(ci_read_sha, ''), coalesce(ci_read_whole_sha, '') from pull_request_heads where repo = $1 and number = $2`,
		rulesRepo, number).Scan(&read, &whole); err != nil {
		t.Fatalf("read the row of %s#%d: %v", rulesRepo, number, err)
	}
	return read, whole
}

func (s *rulesServer) requireWholeRead(t *testing.T, number int, want string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the whole-read request of #%d to name %q", number, want), func() (string, bool) {
		_, whole := s.attemptsRow(t, number)
		return "it names " + strconv.Quote(whole), whole == want
	})
}

func attemptsReadsOf(requests []string, head string) []string {
	var reads []string
	for _, request := range requests {
		if strings.Contains(request, "/commits/"+head+"/") || strings.Contains(request, "head_sha="+head) {
			reads = append(reads, request)
		}
	}
	return reads
}

func attemptsCount(requests []string, path string) int {
	count := 0
	for _, request := range requests {
		if called, _, _ := strings.Cut(request, "?"); called == "GET "+path {
			count++
		}
	}
	return count
}

func attemptsBeyondCheckRuns(requests []string, head string) []string {
	var beyond []string
	for _, request := range requests {
		called, _, _ := strings.Cut(request, "?")
		switch {
		case called == "GET /repos/"+rulesRepo+"/commits/"+head+"/check-runs":
		case called == "GET /repos/"+rulesRepo+"/installation", strings.HasPrefix(called, "POST /app/installations/"):
		default:
			beyond = append(beyond, request)
		}
	}
	return beyond
}

func (s *rulesServer) requireStoredAsResults(t *testing.T, issue, id, head, state, ciCase, result string) {
	t.Helper()
	check := s.results(t, issue, id, "")
	requireCI(t, check, state, ciCase, head, result)
	subject, found := rulesSubjectState(check, head)
	if !found {
		t.Fatalf("dispatch results names no subject of %s of %s at %s", id, issue, head)
	}
	s.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: head, Check: id, Want: subject})
}

func (s *rulesServer) attemptsReadOnlyToken(t *testing.T) string {
	t.Helper()
	answer := s.process.call(t, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"results rules read-only","scopes":["read"]}`, http.StatusCreated)
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(answer, &minted); err != nil || minted.Token == "" {
		t.Fatalf("mint a read-only personal token: %v: %s", err, answer)
	}
	return minted.Token
}

func (s *rulesServer) attemptsReadOnlyResults(t *testing.T, token, issue, id string) rulesCheck {
	t.Helper()
	answer := s.process.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.Header{"Authorization": {"Bearer " + token}})
	if answer.status != http.StatusOK {
		t.Fatalf("the read-only read of %s's results answered %s", issue, answer)
	}
	return rulesChecks(t, string(answer.body), "checks", id)
}

func (s *rulesServer) attemptsStoredStates(t *testing.T, issue, head, check string) []rulesCheckState {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), `
		select seq, payload::text, coalesce((select event_seq from check_states
			where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3 and check_block_id = $4), 0)
		from events
		where issue_key = $1 and type = $5 and lower(payload->>'repo') = lower($2) and payload->>'head' = $3 and payload->>'check' = $4
		order by seq`, issue, rulesRepo, head, check, model.CheckStateChangedEventType)
	if err != nil {
		t.Fatalf("read the check.state_changed events of %s of %s at %s: %v", check, issue, head, err)
	}
	defer rows.Close()
	var states []rulesCheckState
	var last, stored int64
	for rows.Next() {
		var payload string
		if err := rows.Scan(&last, &payload, &stored); err != nil {
			t.Fatalf("read a check.state_changed event of %s of %s at %s: %v", check, issue, head, err)
		}
		var event model.CheckStateChangedEventPayload
		if err := json.Unmarshal([]byte(payload), &event); err != nil || event.State == nil {
			t.Fatalf("decode the check.state_changed event %d of %s of %s at %s, want a state: %v: %s", last, check, issue, head, err, payload)
		}
		states = append(states, rulesCheckState{Answer: *event.State, Reason: event.Reason, CICase: event.CICase, Roles: event.Roles})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the check.state_changed events of %s of %s at %s: %v", check, issue, head, err)
	}
	if len(states) == 0 || last != stored {
		t.Fatalf("the check.state_changed events of %s of %s at %s are %+v, the last of seq %d, and the stored state's event is of seq %d: want events through the stored state",
			check, issue, head, states, last, stored)
	}
	return states
}

type attemptsDelivery struct {
	event   string
	payload map[string]any
}

type attemptsEnvelope struct {
	topic, source, role, urgency, summary, payload string
}

type attemptsRunCopy struct {
	topic, runID, attempt string
}

func attemptsPublished(t *testing.T, natsURL string) []contracts.Envelope {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	reader, err := js.PullSubscribe(contracts.GithubSubject(rulesOwner, rulesName, ">"), "", natsgo.BindStream(testnatsstream.NotificationsStream))
	if err != nil {
		t.Fatalf("read the envelopes of %s: %v", rulesRepo, err)
	}
	info, err := reader.ConsumerInfo()
	if err != nil {
		t.Fatalf("count the envelopes of %s: %v", rulesRepo, err)
	}
	stored := int(info.NumPending)
	envelopes := make([]contracts.Envelope, 0, stored)
	for len(envelopes) < stored {
		messages, err := reader.Fetch(stored-len(envelopes), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("take the envelopes of %s after %d of %d: %v", rulesRepo, len(envelopes), stored, err)
		}
		for _, message := range messages {
			var envelope contracts.Envelope
			if err := json.Unmarshal(message.Data, &envelope); err != nil {
				t.Fatalf("decode an envelope on %s: %v: %s", message.Subject, err, message.Data)
			}
			envelopes = append(envelopes, envelope)
		}
	}
	return envelopes
}

func TestResultsRulesRecordEachWorkflowRunAttempt(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	records := ciStateBucket(t, server.natsURL)
	server.project(t, attemptsProject, "")
	datedBack := time.Now().Add(-2 * cireconcile.UnreadGrace)

	const folding = 91
	foldHead := attemptsHead(folding)
	posted := 0
	post := func(t *testing.T, event string, payload map[string]any) {
		t.Helper()
		server.listener.postGitHubWebhook(t, event, payload)
		posted++
	}
	var wantCopies []attemptsRunCopy
	postRunAs := func(t *testing.T, action string, run rulesWorkflowRun, payload map[string]any) {
		t.Helper()
		post(t, "workflow_run", payload)
		wantCopies = append(wantCopies, attemptsRunCopy{
			topic: contracts.GithubPullRequestWorkflowSubject(rulesOwner, rulesName, strconv.Itoa(folding), path.Base(run.Path), action),
			runID: strconv.FormatInt(run.ID, 10), attempt: strconv.Itoa(run.RunAttempt),
		})
	}
	postRun := func(t *testing.T, action string, run rulesWorkflowRun) {
		t.Helper()
		postRunAs(t, action, run, rulesWorkflowRunWebhook(rulesRepo, foldHead, folding, action, run))
	}
	firstStart, secondStart := attemptsAt("09:00:00"), attemptsAt("09:20:00")
	rerun := attemptsWorkflowRun(folding, 1, attemptsCI, "pull_request", 1, firstStart)

	t.Run("a workflow_run delivery that lists a pull request writes its suite's workflow file, event, run id and attempt with its start into that pull request's record, and each action of one attempt keeps the first start a delivery gave", func(t *testing.T) {
		postRun(t, "requested", rerun)
		requireSuiteFacts(t, records, folding, foldHead, rerun, cirecord.Attempt{Number: 1, StartedAt: firstStart})
		postRun(t, "in_progress", rerun)
		requireSuiteFacts(t, records, folding, foldHead, rerun, cirecord.Attempt{Number: 1, StartedAt: firstStart})
		completed := rerun
		completed.RunStartedAt = attemptsAt("09:00:30")
		postRun(t, "completed", completed)
		requireSuiteFacts(t, records, folding, foldHead, rerun, cirecord.Attempt{Number: 1, StartedAt: firstStart})
	})

	t.Run("a second attempt adds its own start and keeps the first attempt's", func(t *testing.T) {
		second := rerun
		second.RunAttempt, second.RunStartedAt = 2, secondStart
		postRun(t, "requested", second)
		requireSuiteFacts(t, records, folding, foldHead, rerun,
			cirecord.Attempt{Number: 1, StartedAt: firstStart}, cirecord.Attempt{Number: 2, StartedAt: secondStart})
	})

	t.Run("attempt 2's deliveries before attempt 1's leave both attempts, each with its own start", func(t *testing.T) {
		first := attemptsWorkflowRun(folding, 2, attemptsCI, "pull_request", 1, attemptsAt("09:05:00"))
		second := first
		second.RunAttempt, second.RunStartedAt = 2, attemptsAt("09:40:00")
		postRun(t, "requested", second)
		postRun(t, "completed", second)
		postRun(t, "requested", first)
		postRun(t, "completed", first)
		requireSuiteFacts(t, records, folding, foldHead, first,
			cirecord.Attempt{Number: 1, StartedAt: first.RunStartedAt}, cirecord.Attempt{Number: 2, StartedAt: second.RunStartedAt})
	})

	t.Run("a delivery with no run_started_at records its attempt with no start, and a later delivery with a start sets it", func(t *testing.T) {
		lint := attemptsWorkflowRun(folding, 3, attemptsLintFlow, "pull_request", 1, attemptsAt("09:10:00"))
		unstarted := rulesWorkflowRunWebhook(rulesRepo, foldHead, folding, "requested", lint)
		delete(unstarted["workflow_run"].(map[string]any), "run_started_at")
		postRunAs(t, "requested", lint, unstarted)
		requireSuiteFacts(t, records, folding, foldHead, lint, cirecord.Attempt{Number: 1})
		postRun(t, "in_progress", lint)
		requireSuiteFacts(t, records, folding, foldHead, lint, cirecord.Attempt{Number: 1, StartedAt: lint.RunStartedAt})
	})

	t.Run("each check_run delivery writes its run with its suite and start", func(t *testing.T) {
		runs := []map[string]any{
			attemptsCheckRun(folding, 1, attemptsBuild, "", 1, attemptsAt("09:00:10"), ""),
			attemptsCheckRun(folding, 2, attemptsBuild, "", 2, attemptsAt("09:05:10"), ""),
		}
		for _, run := range runs {
			post(t, "check_run", rulesCheckRunWebhook(rulesRepo, foldHead, folding, "created", run))
		}
		state, found := attemptsRecord(t, records, folding, foldHead)
		if !found {
			t.Fatalf("the bucket holds no record of #%d at %s", folding, foldHead)
		}
		for index, run := range runs {
			id := attemptsCheckRunID(folding, index+1)
			check, held := attemptsRecordedRun(state, attemptsBuild, id)
			suite, started := strconv.FormatInt(attemptsSuite(folding, index+1), 10), run["started_at"]
			t.Logf("the record of #%d holds check run %d: %+v (held %t)", folding, id, check, held)
			if !held || check.SuiteID != suite || check.StartedAt != started {
				t.Errorf("the record of #%d holds check run %d as %+v (held %t), want it of suite %s, started at %v", folding, id, check, held, suite, started)
			}
		}
	})

	t.Run("notifications.github.acme.widgets.> gets one envelope for the deliveries, that of the completed run on main", func(t *testing.T) {
		push := attemptsWorkflowRun(folding, 4, attemptsMainFlow, "push", 1, attemptsAt("09:50:00"))
		post(t, "workflow_run", rulesWorkflowRunWebhook(rulesRepo, foldHead, 0, "completed", push))
		published := attemptsPublished(t, server.natsURL)
		t.Logf("for %d deliveries the listener published %+v", posted, published)
		payload, err := json.Marshal(map[string]string{
			"kind": "workflow", "action": "completed", "status": "completed", "conclusion": "success", "event": "push",
			"repo": rulesRepo, "repository_id": strconv.FormatInt(rulesInstallations[rulesRepo], 10),
			"workflow": "main.yaml", "path": attemptsMainFlow, "branch": "main", "head_branch": "main", "head_sha": foldHead,
			"run_id": strconv.FormatInt(push.ID, 10), "run_attempt": "1", "run_started_at": push.RunStartedAt,
			"url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", rulesRepo, push.ID),
		})
		if err != nil {
			t.Fatal(err)
		}
		want := attemptsEnvelope{
			topic:   contracts.GithubWorkflowSubject(rulesOwner, rulesName, "main.yaml", "completed"),
			source:  "github",
			summary: fmt.Sprintf("workflow main.yaml main run %d completed/success", push.ID),
			payload: string(payload),
		}
		var got []attemptsEnvelope
		for _, envelope := range published {
			if contracts.IsGithubNamedOnlySubject(envelope.Topic) {
				continue
			}
			got = append(got, attemptsEnvelope{
				topic: envelope.Topic, source: envelope.Source, role: envelope.Role, urgency: envelope.Urgency,
				summary: envelope.PayloadSummary, payload: envelope.Payload,
			})
		}
		if !slices.Equal(got, []attemptsEnvelope{want}) {
			t.Errorf("for %d deliveries the listener published %+v, want only %+v", posted, got, want)
		}
	})

	t.Run("each workflow_run delivery that lists the pull request is on a subject that only a topic naming it takes", func(t *testing.T) {
		var got []attemptsRunCopy
		for _, envelope := range attemptsPublished(t, server.natsURL) {
			if !contracts.IsGithubNamedOnlySubject(envelope.Topic) {
				continue
			}
			var run struct {
				ID      string `json:"run_id"`
				Attempt string `json:"run_attempt"`
			}
			if err := json.Unmarshal([]byte(envelope.Payload), &run); err != nil {
				t.Fatalf("decode the payload of %s: %v: %s", envelope.Topic, err, envelope.Payload)
			}
			got = append(got, attemptsRunCopy{topic: envelope.Topic, runID: run.ID, attempt: run.Attempt})
		}
		if !slices.Equal(got, wantCopies) {
			t.Errorf("for %d deliveries the listener published on named-only subjects %+v, want %+v", posted, got, wantCopies)
		}
	})

	const rerunLate = 97
	rerunHead := attemptsHead(rerunLate)
	rerunFirst := attemptsWorkflowRun(rerunLate, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00"))
	rerunSecond := rerunFirst
	rerunSecond.RunAttempt, rerunSecond.RunStartedAt = 2, attemptsAt("09:30:00")
	rerunRuns := []map[string]any{
		attemptsCheckRun(rerunLate, 1, attemptsBuild, "failure", 1, attemptsAt("09:00:10"), attemptsAt("09:05:00")),
		attemptsCheckRun(rerunLate, 2, attemptsBuild, "success", 1, attemptsAt("09:30:10"), attemptsAt("09:35:00")),
	}

	t.Run("a one-job suite whose attempt-2 workflow_run delivery comes after attempt 2's runs completed reads ambiguous, then passes once it lands", func(t *testing.T) {
		server.github.setRuns(rulesRepo, rerunHead, rerunRuns...)
		server.github.setWorkflowRuns(rulesRepo, rerunHead, rerunSecond)
		issue := server.attemptsIssue(t, "A re-run whose attempt's delivery comes late", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, issue, rulesRepo, rerunLate, rerunHead, datedBack)
		server.listener.postWorkflowRun(t, rulesRepo, rerunHead, rerunLate, "requested", rerunFirst)
		server.listener.postWorkflowRun(t, rulesRepo, rerunHead, rerunLate, "completed", rerunFirst)
		for _, run := range rerunRuns {
			server.listener.postCheckRun(t, rulesRepo, rerunHead, rerunLate, "completed", run)
		}
		server.listener.postCheckSuites(t, rulesRepo, rerunHead, rerunLate, rerunRuns...)
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: rerunHead, Check: "c-build", Want: attemptsAmbiguous})

		server.attemptsSettled(t, records, issue, rerunLate, rerunHead)
		server.listener.postWorkflowRun(t, rulesRepo, rerunHead, rerunLate, "requested", rerunSecond)
		server.listener.postWorkflowRun(t, rulesRepo, rerunHead, rerunLate, "completed", rerunSecond)
		server.requireStoredAsResults(t, issue, "c-build", rerunHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(rerunLate, 2), 10))
	})

	const placedLate = 103
	placedHead := attemptsHead(placedLate)
	placedFirst := attemptsWorkflowRun(placedLate, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00"))
	placedSecond := placedFirst
	placedSecond.RunAttempt, placedSecond.RunStartedAt = 2, attemptsAt("09:30:00")
	placedRuns := []map[string]any{
		attemptsCheckRun(placedLate, 1, attemptsBuild, "failure", 1, attemptsAt("09:00:10"), attemptsAt("09:05:00")),
		attemptsCheckRun(placedLate, 2, attemptsBuild, "success", 1, attemptsAt("09:30:10"), attemptsAt("09:35:00")),
	}

	t.Run("a one-job suite whose attempt-2 job a workflow_job delivery placed, and whose check_suite counts one run, reads ambiguous, then passes once its late attempt-2 workflow_run lands", func(t *testing.T) {
		server.github.setRuns(rulesRepo, placedHead, placedRuns...)
		server.github.setWorkflowRuns(rulesRepo, placedHead, placedSecond)
		issue := server.attemptsIssue(t, "A re-run whose job's attempt is known before its workflow run's", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, issue, rulesRepo, placedLate, placedHead, datedBack)
		server.listener.postWorkflowRun(t, rulesRepo, placedHead, placedLate, "requested", placedFirst)
		server.listener.postWorkflowRun(t, rulesRepo, placedHead, placedLate, "completed", placedFirst)
		for _, run := range placedRuns {
			server.listener.postCheckRun(t, rulesRepo, placedHead, placedLate, "completed", run)
		}
		server.listener.postGitHubWebhook(t, "workflow_job", attemptsWorkflowJob(placedHead, placedSecond, placedRuns[1]))
		server.listener.postCheckSuites(t, rulesRepo, placedHead, placedLate, placedRuns[1])
		placed := attemptsCheckRunID(placedLate, 2)
		testwait.Until(t, fmt.Sprintf("the record of #%d to place run %d in attempt 2", placedLate, placed), func() (string, bool) {
			state, _ := attemptsRecord(t, records, placedLate, placedHead)
			for id, attempt := range state.JobAttempts {
				if int64(id) == placed && attempt == 2 {
					return "placed", true
				}
			}
			return fmt.Sprintf("job attempts %v", state.JobAttempts), false
		})
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: placedHead, Check: "c-build", Want: attemptsAmbiguous})

		server.attemptsSettled(t, records, issue, placedLate, placedHead)
		server.listener.postWorkflowRun(t, rulesRepo, placedHead, placedLate, "requested", placedSecond)
		server.listener.postWorkflowRun(t, rulesRepo, placedHead, placedLate, "completed", placedSecond)
		server.requireStoredAsResults(t, issue, "c-build", placedHead, "pass", "success", "ci-run:"+strconv.FormatInt(placed, 10))
	})

	const dispatched = 98
	dispatchedHead := attemptsHead(dispatched)
	dispatchedSuite := attemptsWorkflowRun(dispatched, 1, attemptsCI, "workflow_dispatch", 1, attemptsAt("09:00:00"))
	dispatchedRun := attemptsCheckRun(dispatched, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))

	t.Run("a head whose name's only runs are in one workflow_dispatch suite, whose delivery comes after its check runs, reads unread, never a pass, then absent once the delivery lands", func(t *testing.T) {
		server.github.setRuns(rulesRepo, dispatchedHead, dispatchedRun)
		server.github.setWorkflowRuns(rulesRepo, dispatchedHead, dispatchedSuite)
		issue := server.attemptsIssue(t, "A head of a dispatched run alone", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, issue, rulesRepo, dispatched, dispatchedHead, datedBack)
		server.listener.postCheckRun(t, rulesRepo, dispatchedHead, dispatched, "completed", dispatchedRun)
		server.listener.postCheckSuites(t, rulesRepo, dispatchedHead, dispatched, dispatchedRun)
		server.attemptsSettled(t, records, issue, dispatched, dispatchedHead)
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: dispatchedHead, Check: "c-build", Want: attemptsUnread})
		server.listener.postWorkflowRun(t, rulesRepo, dispatchedHead, dispatched, "completed", dispatchedSuite)
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: dispatchedHead, Check: "c-build", Want: attemptsAbsent})
		stored := server.attemptsStoredStates(t, issue, dispatchedHead, "c-build")
		t.Logf("the states the settler stored of c-build at %s, in order: %+v", dispatchedHead, stored)
		if !slices.ContainsFunc(stored, attemptsUnread.equal) || !stored[len(stored)-1].equal(attemptsAbsent) ||
			slices.ContainsFunc(stored, func(state rulesCheckState) bool { return state.Answer == "yes" }) {
			t.Errorf("the settler stored %+v of c-build at %s, whose one run is of a workflow_dispatch suite: want unread, absent last, and never a pass", stored, dispatchedHead)
		}
	})

	const unrecorded = 100
	unrecordedHead := attemptsHead(unrecorded)
	unrecordedSuite := attemptsWorkflowRun(unrecorded, 1, attemptsCI, "workflow_dispatch", 1, attemptsAt("09:00:00"))
	unrecordedRun := attemptsCheckRun(unrecorded, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))

	t.Run("dispatch results reads unread a head whose one run of the name, of a workflow_dispatch suite, GitHub lists before the listener has created its record, then absent once the record holds the suite's event", func(t *testing.T) {
		server.github.setRuns(rulesRepo, unrecordedHead, unrecordedRun)
		server.github.setWorkflowRuns(rulesRepo, unrecordedHead, unrecordedSuite)
		issue := server.attemptsIssue(t, "A head the listener has no record of yet", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, issue, rulesRepo, unrecorded, unrecordedHead, datedBack)
		if _, found := attemptsRecord(t, records, unrecorded, unrecordedHead); found {
			t.Fatalf("the bucket holds a record of #%d before any delivery of it", unrecorded)
		}
		check := server.results(t, issue, "c-build", "")
		requireCI(t, check, "unread", "read_failed", unrecordedHead, "")
		requireDetail(t, check, "holds no record")
		server.listener.postWorkflowRun(t, rulesRepo, unrecordedHead, unrecorded, "completed", unrecordedSuite)
		requireCI(t, server.results(t, issue, "c-build", ""), "no_result", "absent", unrecordedHead, "")
	})

	const heldOnto = 101
	heldOntoHead := attemptsHead(heldOnto)
	heldOntoSuites := []rulesWorkflowRun{
		attemptsWorkflowRun(heldOnto, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00")),
		attemptsWorkflowRun(heldOnto, 2, attemptsCI, "push", 1, attemptsAt("09:10:00")),
	}
	heldOntoRuns := []map[string]any{
		attemptsCheckRun(heldOnto, 1, attemptsBuild, "failure", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00")),
		attemptsCheckRun(heldOnto, 2, attemptsBuild, "success", 2, attemptsAt("09:11:00"), attemptsAt("09:16:00")),
	}

	t.Run("a head whose record gains a run of a second suite, and that suite's workflow_run, from deliveries that name no pull request decides from its record, with no whole read and no read of GitHub", func(t *testing.T) {
		before := len(server.github.served())
		server.github.setRuns(rulesRepo, heldOntoHead, heldOntoRuns...)
		server.github.setWorkflowRuns(rulesRepo, heldOntoHead, heldOntoSuites...)
		issue := server.attemptsIssue(t, "A head whose second suite's deliveries name no pull request", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, issue, rulesRepo, heldOnto, heldOntoHead, datedBack)
		server.listener.postWorkflowRun(t, rulesRepo, heldOntoHead, heldOnto, "completed", heldOntoSuites[0])
		server.listener.postCheckRun(t, rulesRepo, heldOntoHead, heldOnto, "completed", heldOntoRuns[0])
		server.listener.postCheckSuites(t, rulesRepo, heldOntoHead, heldOnto, heldOntoRuns[0])
		server.attemptsSettled(t, records, issue, heldOnto, heldOntoHead)
		server.listener.postWorkflowRun(t, rulesRepo, heldOntoHead, 0, "completed", heldOntoSuites[1])
		server.listener.postCheckRun(t, rulesRepo, heldOntoHead, 0, "completed", heldOntoRuns[1])
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: heldOntoHead, Check: "c-build", Want: attemptsPass})
		stored := server.attemptsStoredStates(t, issue, heldOntoHead, "c-build")
		t.Logf("the states the settler stored of c-build at %s, in order: %+v", heldOntoHead, stored)
		if !stored[len(stored)-1].equal(attemptsPass) {
			t.Errorf("the settler stored %+v of c-build at %s, want a pass last: its record holds the second suite's pass and that suite's workflow run", stored, heldOntoHead)
		}
		if _, whole := server.attemptsRow(t, heldOnto); whole != "" {
			t.Errorf("the whole-read request of #%d names %s, want none: its record holds both suites' facts", heldOnto, whole)
		}
		if reads := attemptsReadsOf(server.github.served(), heldOntoHead); len(reads) > 0 {
			t.Errorf("GitHub was asked for %q of #%d's head %s, want nothing: its record holds both suites' facts", reads, heldOnto, heldOntoHead)
		}
		if reads := attemptsCIReads(server.github.served()[before:]); len(reads) > 0 {
			t.Errorf("GitHub was sent %q while #%d's head %s decided, want no CI read, GraphQL rollups included: its record holds both suites' facts", reads, heldOnto, heldOntoHead)
		}
	})
}

func TestResultsRulesReadWholeAHeadWhoseRecordLacksASuite(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	records := ciStateBucket(t, server.natsURL)
	server.project(t, attemptsProject, "")
	datedBack := time.Now().Add(-2 * cireconcile.UnreadGrace)

	const stamped, firstRecord, unheld = 92, 95, 99
	stampedHead, firstHead, unheldHead := attemptsHead(stamped), attemptsHead(firstRecord), attemptsHead(unheld)
	stampedSuite := attemptsWorkflowRun(stamped, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00"))
	stampedBuild := attemptsCheckRun(stamped, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))
	stampedCodeQL := rulesCheckRun(attemptsCheckRunID(stamped, 2), attemptsCodeQL, "success", rulesOtherApp, rulesOtherAppSlug)
	stampedCodeQL["check_suite"], stampedCodeQL["started_at"] = map[string]any{"id": attemptsSuite(stamped, 2)}, attemptsAt("09:01:00")
	stampedLint := attemptsCheckRun(stamped, 3, attemptsLint, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:03:00"))
	stampedDocs := attemptsCheckRun(stamped, 4, attemptsDocs, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:02:00"))
	firstSuite := attemptsWorkflowRun(firstRecord, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00"))
	firstBuild := attemptsCheckRun(firstRecord, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))
	unheldLintSuite := attemptsWorkflowRun(unheld, 1, attemptsLintFlow, "pull_request", 1, attemptsAt("09:30:00"))
	unheldPushSuite := attemptsWorkflowRun(unheld, 2, attemptsCI, "push", 1, attemptsAt("09:00:00"))
	unheldLint := attemptsCheckRun(unheld, 1, attemptsLint, "success", 1, attemptsAt("09:31:00"), attemptsAt("09:33:00"))
	unheldBuild := attemptsCheckRun(unheld, 2, attemptsBuild, "success", 2, attemptsAt("09:01:00"), attemptsAt("09:06:00"))
	var stampedIssue, firstIssue, unheldIssue string

	t.Run("the head's listener creates the first record of three heads, and the settler settles each from its record", func(t *testing.T) {
		server.github.setRuns(rulesRepo, stampedHead, stampedBuild, stampedCodeQL, stampedLint, stampedDocs)
		server.github.setWorkflowRuns(rulesRepo, stampedHead, stampedSuite)
		server.github.setRuns(rulesRepo, firstHead, firstBuild)
		server.github.setWorkflowRuns(rulesRepo, firstHead, firstSuite)
		server.github.setRuns(rulesRepo, unheldHead, unheldLint, unheldBuild)
		server.github.setWorkflowRuns(rulesRepo, unheldHead, unheldLintSuite, unheldPushSuite)
		stampedIssue = server.attemptsIssue(t, "A head an older listener rewrites", attemptsCICheck("c-build", attemptsBuild)+attemptsCICheck("c-scan", attemptsCodeQL))
		firstIssue = server.attemptsIssue(t, "A head settled from its first record", attemptsCICheck("c-build", attemptsBuild))
		unheldIssue = server.attemptsIssue(t, "A head whose record holds no run of a listed suite", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, stampedIssue, rulesRepo, stamped, stampedHead, datedBack)
		server.openPullRequestAt(t, firstIssue, rulesRepo, firstRecord, firstHead, datedBack)
		server.openPullRequestAt(t, unheldIssue, rulesRepo, unheld, unheldHead, datedBack)
		server.listener.postWorkflowRun(t, rulesRepo, stampedHead, stamped, "completed", stampedSuite)
		server.listener.postCheckRun(t, rulesRepo, stampedHead, stamped, "completed", stampedBuild)
		server.listener.postCheckRun(t, rulesRepo, stampedHead, stamped, "completed", stampedCodeQL)
		server.listener.postCheckSuites(t, rulesRepo, stampedHead, stamped, stampedBuild, stampedCodeQL)
		server.listener.postWorkflowRun(t, rulesRepo, firstHead, firstRecord, "completed", firstSuite)
		server.listener.postCheckRun(t, rulesRepo, firstHead, firstRecord, "completed", firstBuild)
		server.listener.postCheckSuites(t, rulesRepo, firstHead, firstRecord, firstBuild)
		server.listener.postWorkflowRun(t, rulesRepo, unheldHead, unheld, "completed", unheldLintSuite)
		server.listener.postCheckRun(t, rulesRepo, unheldHead, unheld, "completed", unheldLint)
		server.listener.postCheckSuites(t, rulesRepo, unheldHead, unheld, unheldLint)
		server.requireStoredStates(t,
			rulesStateWant{Issue: stampedIssue, Repo: rulesRepo, Head: stampedHead, Check: "c-build", Want: attemptsPass},
			rulesStateWant{Issue: stampedIssue, Repo: rulesRepo, Head: stampedHead, Check: "c-scan", Want: attemptsAbsent},
			rulesStateWant{Issue: firstIssue, Repo: rulesRepo, Head: firstHead, Check: "c-build", Want: attemptsPass},
			rulesStateWant{Issue: unheldIssue, Repo: rulesRepo, Head: unheldHead, Check: "c-build", Want: attemptsAbsent},
		)
		for _, number := range []int{stamped, firstRecord, unheld} {
			if _, whole := server.attemptsRow(t, number); whole != "" {
				t.Errorf("the whole-read request of #%d names %s, want none: its record is whole and holds each suite's facts", number, whole)
			}
		}
	})

	t.Run("a released CI reconcile pass stamps the three heads whose records webhooks carry, and reads none of them", func(t *testing.T) {
		before := len(server.github.served())
		server.reconcileOnce(t)
		during := server.github.served()[before:]
		for number, head := range map[int]string{stamped: stampedHead, firstRecord: firstHead, unheld: unheldHead} {
			if read, _ := server.attemptsRow(t, number); read != head {
				t.Errorf("the pass left #%d stamped at %q, want at its head %s", number, read, head)
			}
			if reads := attemptsReadsOf(during, head); len(reads) > 0 {
				t.Errorf("the pass read #%d's head %s: %q, want no read of a head whose record webhooks carry", number, head, reads)
			}
		}
	})

	const late = 94
	lateHead := attemptsHead(late)
	lateSuites := []rulesWorkflowRun{
		attemptsWorkflowRun(late, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00")),
		attemptsWorkflowRun(late, 2, attemptsCI, "push", 1, attemptsAt("09:10:00")),
	}
	lateRuns := []map[string]any{
		attemptsCheckRun(late, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00")),
		attemptsCheckRun(late, 2, attemptsBuild, "success", 2, attemptsAt("09:11:00"), attemptsAt("09:16:00")),
	}
	var lateIssue string

	t.Run("a head whose workflow_run delivery for one of its two suites comes after its check runs reads unread, and the settler asks a whole read", func(t *testing.T) {
		server.github.setRuns(rulesRepo, lateHead, lateRuns...)
		server.github.setWorkflowRuns(rulesRepo, lateHead, lateSuites...)
		lateIssue = server.attemptsIssue(t, "A head whose suite's delivery comes late", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, lateIssue, rulesRepo, late, lateHead, datedBack)
		server.listener.postWorkflowRun(t, rulesRepo, lateHead, late, "completed", lateSuites[0])
		for _, run := range lateRuns {
			server.listener.postCheckRun(t, rulesRepo, lateHead, late, "completed", run)
		}
		server.listener.postCheckSuites(t, rulesRepo, lateHead, late, lateRuns...)
		server.attemptsSettled(t, records, lateIssue, late, lateHead)
		server.requireStoredStates(t, rulesStateWant{Issue: lateIssue, Repo: rulesRepo, Head: lateHead, Check: "c-build", Want: attemptsUnread})
		server.requireWholeRead(t, late, lateHead)
	})

	t.Run("once that delivery lands, with no pass released, the stored state follows dispatch results and the head's request is cleared", func(t *testing.T) {
		server.listener.postWorkflowRun(t, rulesRepo, lateHead, late, "completed", lateSuites[1])
		server.requireStoredAsResults(t, lateIssue, "c-build", lateHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(late, 2), 10))
		server.requireWholeRead(t, late, "")
	})

	t.Run("after a listener built before the record's runs member writes the stamped head's record, and the head's listener writes the suite's workflow_run once more, its stored states read unread, and the settler asks a whole read", func(t *testing.T) {
		server.listener.postCheckRun(t, rulesRepo, stampedHead, stamped, "completed", stampedLint)
		attemptsRewriteBeforeRuns(t, records, stamped, stampedHead)
		server.listener.postWorkflowRun(t, rulesRepo, stampedHead, stamped, "completed", stampedSuite)
		requireSuiteFacts(t, records, stamped, stampedHead, stampedSuite, cirecord.Attempt{Number: 1, StartedAt: attemptsAt("09:00:00")})
		if again, _ := attemptsRecord(t, records, stamped, stampedHead); again.RunsWhole {
			t.Errorf("after the head's listener wrote the record of #%d again it reads runs_whole, want not: the earlier write left the runs member holding none of the runs before it", stamped)
		}
		server.requireStoredStates(t,
			rulesStateWant{Issue: stampedIssue, Repo: rulesRepo, Head: stampedHead, Check: "c-build", Want: attemptsUnread},
			rulesStateWant{Issue: stampedIssue, Repo: rulesRepo, Head: stampedHead, Check: "c-scan", Want: attemptsUnread},
		)
		server.requireWholeRead(t, stamped, stampedHead)
	})

	const withheld = 93
	withheldHead := attemptsHead(withheld)
	withheldSuites := []rulesWorkflowRun{
		attemptsWorkflowRun(withheld, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00")),
		attemptsWorkflowRun(withheld, 2, attemptsCI, "push", 1, attemptsAt("09:10:00")),
	}
	withheldRuns := []map[string]any{
		attemptsCheckRun(withheld, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00")),
		attemptsCheckRun(withheld, 2, attemptsBuild, "success", 2, attemptsAt("09:11:00"), attemptsAt("09:16:00")),
	}
	var withheldIssue string

	t.Run("a head whose workflow_run and check_suite deliveries for one of its two suites the harness withholds reads unread, naming the suite, and the settler asks a whole read while the listener holds the record", func(t *testing.T) {
		server.github.setRuns(rulesRepo, withheldHead, withheldRuns...)
		server.github.setWorkflowRuns(rulesRepo, withheldHead, withheldSuites...)
		withheldIssue = server.attemptsIssue(t, "A head whose suite's delivery is withheld", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, withheldIssue, rulesRepo, withheld, withheldHead, datedBack)
		server.listener.postWorkflowRun(t, rulesRepo, withheldHead, withheld, "completed", withheldSuites[0])
		for _, run := range withheldRuns {
			server.listener.postCheckRun(t, rulesRepo, withheldHead, withheld, "completed", run)
		}
		server.listener.postCheckSuites(t, rulesRepo, withheldHead, withheld, withheldRuns[0])
		server.requireStoredStates(t, rulesStateWant{Issue: withheldIssue, Repo: rulesRepo, Head: withheldHead, Check: "c-build", Want: attemptsUnread})
		server.requireWholeRead(t, withheld, withheldHead)
		check := server.results(t, withheldIssue, "c-build", "")
		requireCI(t, check, "unread", "read_failed", withheldHead, "")
		requireDetail(t, check, fmt.Sprintf("check suite %d", attemptsSuite(withheld, 2)))
		if state, found := attemptsRecord(t, records, withheld, withheldHead); !found || state.SettledEmitted {
			t.Errorf("the record of #%d at %s is found %t, settled %t; want it held: suite %d's check_suite completion never came",
				withheld, withheldHead, found, state.SettledEmitted, attemptsSuite(withheld, 2))
		}
	})

	const shared = 96
	sharedHead := attemptsHead(shared)
	sharedSuites := []rulesWorkflowRun{
		attemptsWorkflowRun(shared, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00")),
		attemptsWorkflowRun(shared, 2, attemptsCI, "push", 1, attemptsAt("09:10:00")),
	}
	sharedRuns := []map[string]any{
		attemptsCheckRun(shared, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00")),
		attemptsCheckRun(shared, 2, attemptsBuild, "success", 2, attemptsAt("09:11:00"), attemptsAt("09:16:00")),
		attemptsCheckRun(shared, 3, attemptsLint, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:03:00")),
	}
	var needsWithheld, needsRecorded string

	t.Run("where two issues hold one pull request, the issue whose check needs the withheld suite settles first and asks a whole read, and the issue whose check needs a recorded suite settles after it and leaves the request", func(t *testing.T) {
		server.github.setRuns(rulesRepo, sharedHead, sharedRuns...)
		server.github.setWorkflowRuns(rulesRepo, sharedHead, sharedSuites...)
		needsWithheld = server.attemptsIssue(t, "An issue whose check needs the withheld suite", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, needsWithheld, rulesRepo, shared, sharedHead, datedBack)
		server.listener.postWorkflowRun(t, rulesRepo, sharedHead, shared, "completed", sharedSuites[0])
		for _, run := range sharedRuns {
			server.listener.postCheckRun(t, rulesRepo, sharedHead, shared, "completed", run)
		}
		server.listener.postCheckSuites(t, rulesRepo, sharedHead, shared, sharedRuns...)
		server.attemptsSettled(t, records, needsWithheld, shared, sharedHead)
		server.requireStoredStates(t, rulesStateWant{Issue: needsWithheld, Repo: rulesRepo, Head: sharedHead, Check: "c-build", Want: attemptsUnread})
		server.requireWholeRead(t, shared, sharedHead)
		needsRecorded = server.issue(t, attemptsProject, "An issue whose check needs a recorded suite", rulesOwnRepo, attemptsCICheck("c-lint", attemptsLint))
		server.process.call(t, http.MethodPatch, "/api/v1/issues/"+needsRecorded, encodedBody(t, map[string]any{
			"external_links": []map[string]string{{"url": fmt.Sprintf("https://github.com/%s/pull/%d", rulesRepo, shared)}},
		}), http.StatusOK)
		server.requireStoredStates(t, rulesStateWant{Issue: needsRecorded, Repo: rulesRepo, Head: sharedHead, Check: "c-lint", Want: attemptsPass})
		if _, whole := server.attemptsRow(t, shared); whole != sharedHead {
			t.Errorf("after the settle of %s, whose check needs only a recorded suite, the whole-read request of #%d names %q, want %s: the record still lacks the withheld suite %s's check needs",
				needsRecorded, shared, whole, sharedHead, needsWithheld)
		}
	})

	var unheldRequests []string

	t.Run("a read-only caller's read of the head whose record holds no run of a listed GitHub Actions suite, after its settles have finished, reads the check unread and leaves its whole-read request empty", func(t *testing.T) {
		server.attemptsSettled(t, records, unheldIssue, unheld, unheldHead)
		token := server.attemptsReadOnlyToken(t)
		check := server.attemptsReadOnlyResults(t, token, unheldIssue, "c-build")
		requireCI(t, check, "unread", "read_failed", unheldHead, "")
		if _, whole := server.attemptsRow(t, unheld); whole != "" {
			t.Errorf("after the read-only read the whole-read request of #%d names %s, want none", unheld, whole)
		}
	})

	t.Run("dispatch results, a writer's read, reads it unread and asks a whole read, with no GitHub request beyond the head's check-run listing", func(t *testing.T) {
		before := len(server.github.served())
		check := server.results(t, unheldIssue, "c-build", "")
		unheldRequests = server.github.served()[before:]
		requireCI(t, check, "unread", "read_failed", unheldHead, "")
		requireDetail(t, check, fmt.Sprintf("check suite %d", attemptsSuite(unheld, 2)))
		if _, whole := server.attemptsRow(t, unheld); whole != unheldHead {
			t.Errorf("after the writer's read the whole-read request of #%d names %q, want %s", unheld, whole, unheldHead)
		}
		t.Logf("the writer's read sent GitHub %q", unheldRequests)
		if attemptsCount(unheldRequests, "/repos/"+rulesRepo+"/commits/"+unheldHead+"/check-runs") == 0 {
			t.Errorf("the writer's read listed no check runs of %s: %q", unheldHead, unheldRequests)
		}
		if beyond := attemptsBeyondCheckRuns(unheldRequests, unheldHead); len(beyond) > 0 {
			t.Errorf("the writer's read sent GitHub %q beyond the listing of %s's check runs", beyond, unheldHead)
		}
	})

	t.Run("the reconcile's next pass reads each head whose request stands once and clears each request", func(t *testing.T) {
		before := len(server.github.served())
		server.reconcileOnce(t)
		during := server.github.served()[before:]
		for _, number := range []int{stamped, withheld, shared, unheld} {
			head := attemptsHead(number)
			runListings := attemptsCount(during, "/repos/"+rulesRepo+"/commits/"+head+"/check-runs")
			suiteListings := attemptsCount(during, "/repos/"+rulesRepo+"/commits/"+head+"/check-suites")
			workflowListings := len(attemptsReadsOf(during, head)) - runListings - suiteListings
			t.Logf("the pass read #%d's head: %q", number, attemptsReadsOf(during, head))
			if runListings != 1 || suiteListings != 1 || workflowListings > 1 {
				t.Errorf("the pass listed #%d's check runs %d times, its check suites %d times and its workflow runs %d times, want one whole read: each once, the workflow runs at most once",
					number, runListings, suiteListings, workflowListings)
			}
			server.requireWholeRead(t, number, "")
		}
	})

	t.Run("the stamped head that a listener built before the runs member wrote stores what dispatch results reads", func(t *testing.T) {
		server.requireStoredAsResults(t, stampedIssue, "c-build", stampedHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(stamped, 1), 10))
		server.requireStoredAsResults(t, stampedIssue, "c-scan", stampedHead, "no_result", "absent", "")
		if state, _ := attemptsRecord(t, records, stamped, stampedHead); !state.RunsWhole {
			t.Errorf("after the pass's whole read the record of #%d does not read runs_whole", stamped)
		}
	})

	t.Run("the head whose suite's deliveries were withheld settles in the listener once the whole read records the suite, and stores what dispatch results reads", func(t *testing.T) {
		server.attemptsSettled(t, records, withheldIssue, withheld, withheldHead)
		server.requireStoredAsResults(t, withheldIssue, "c-build", withheldHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(withheld, 2), 10))
	})

	t.Run("the issue whose check needs the withheld suite stores what dispatch results reads", func(t *testing.T) {
		server.requireStoredAsResults(t, needsWithheld, "c-build", sharedHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(shared, 2), 10))
	})

	t.Run("the head whose record held no run of the listed suite decides in its stored state and in dispatch results alike", func(t *testing.T) {
		server.requireStoredAsResults(t, unheldIssue, "c-build", unheldHead, "pass", "success", "ci-run:"+strconv.FormatInt(attemptsCheckRunID(unheld, 2), 10))
	})

	t.Run("the head whose first record the head's listener created was settled from it with no read of its check runs, check suites, statuses or workflow runs", func(t *testing.T) {
		if reads := attemptsReadsOf(server.github.served(), firstHead); len(reads) > 0 {
			t.Errorf("GitHub was asked for %q of #%d's head %s, want nothing: its record starts whole and holds its suite's facts", reads, firstRecord, firstHead)
		}
		server.requireStoredStates(t, rulesStateWant{Issue: firstIssue, Repo: rulesRepo, Head: firstHead, Check: "c-build", Want: attemptsPass})
	})
}

func TestResultsRulesRepairAMarkedAliasOfARunningHead(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	records := ciStateBucket(t, server.natsURL)
	server.project(t, attemptsProject, "")
	datedBack := time.Now().Add(-2 * cireconcile.UnreadGrace)

	t.Run("a whole read repairs a marked alias without stamping the canonical unmarked running record, which is scheduled to be read again", func(t *testing.T) {
		const number = 102
		const aliasOwner, aliasName = "Acme", "Widgets"
		head := attemptsHead(number)
		finishedSuite := attemptsWorkflowRun(number, 1, attemptsCI, "pull_request", 1, attemptsAt("09:00:00"))
		runningSuite := attemptsWorkflowRun(number, 2, attemptsCI, "push", 1, attemptsAt("09:10:00"))
		runningSuite.Status, runningSuite.Conclusion = "in_progress", ""
		finished := attemptsCheckRun(number, 1, attemptsBuild, "success", 1, attemptsAt("09:01:00"), attemptsAt("09:06:00"))
		running := attemptsCheckRun(number, 2, attemptsBuild, "", 2, attemptsAt("09:11:00"), "")
		server.github.setRuns(rulesRepo, head, running)
		server.github.setWorkflowRuns(rulesRepo, head, finishedSuite, runningSuite)
		deliveries := []attemptsDelivery{
			{event: "workflow_run", payload: rulesWorkflowRunWebhook(rulesRepo, head, number, "completed", finishedSuite)},
			{event: "check_run", payload: rulesCheckRunWebhook(rulesRepo, head, number, "completed", finished)},
		}
		for _, payload := range rulesActionsSuiteWebhooks(rulesRepo, head, number, finished) {
			deliveries = append(deliveries, attemptsDelivery{event: "check_suite", payload: payload})
		}
		for _, delivery := range deliveries {
			repository := delivery.payload["repository"].(map[string]any)
			repository["full_name"], repository["name"] = aliasOwner+"/"+aliasName, aliasName
			repository["owner"].(map[string]any)["login"] = aliasOwner
			server.listener.postGitHubWebhook(t, delivery.event, delivery.payload)
		}
		readAlias := func() cirecord.State {
			t.Helper()
			state, found := attemptsRecordOf(t, records, aliasOwner, aliasName, number, head)
			if !found {
				t.Fatalf("the bucket holds no CI record of #%d at %s under %s/%s", number, head, aliasOwner, aliasName)
			}
			return state
		}
		testwait.Eventually(t, "the marked alias's completed run to settle before its repair", func() bool {
			return readAlias().SettledEmitted
		})
		aliasBefore := readAlias()
		if check, held := attemptsRecordedRun(aliasBefore, attemptsBuild, attemptsCheckRunID(number, 1)); !aliasBefore.Webhook || aliasBefore.WebhookAt == 0 || !held || check.Status != "completed" {
			t.Fatalf("the alias before repair is %+v, want a webhook-marked record of the completed run", aliasBefore)
		}
		unmarkedRun := cirecord.Check{Name: attemptsBuild, URL: running["html_url"].(string), Status: "in_progress",
			ObservedAt: attemptsAt("09:11:00"), StartedAt: attemptsAt("09:11:00"), AppID: strconv.Itoa(rulesActionsApp),
			SuiteID: strconv.FormatInt(attemptsSuite(number, 2), 10)}
		attemptsSetRunID(&unmarkedRun.CheckRunID, attemptsCheckRunID(number, 2))
		unmarked := encodedBody(t, cirecord.State{
			Owner: rulesOwner, Repo: rulesName, Number: strconv.Itoa(number), SHA: head,
			Schema: 1, Generation: 1, LastEventAt: time.Now().UnixMilli(),
			Suites: map[string]cirecord.Suite{}, Checks: map[string]cirecord.Check{contracts.CheckNameKey(attemptsBuild): unmarkedRun},
		})
		if _, err := records.Put(cirecord.Key(rulesOwner, rulesName, strconv.Itoa(number), head), []byte(unmarked)); err != nil {
			t.Fatalf("seed the canonical unmarked running record: %v", err)
		}
		issue := server.attemptsIssue(t, "An unmarked running head with a marked completed alias", attemptsCICheck("c-build", attemptsBuild))
		server.openPullRequestAt(t, issue, rulesRepo, number, head, datedBack)
		server.requireStoredStates(t, rulesStateWant{Issue: issue, Repo: rulesRepo, Head: head, Check: "c-build", Want: attemptsUnread})
		server.requireWholeRead(t, number, head)
		if read, _ := server.attemptsRow(t, number); read != "" {
			t.Fatalf("before repair #%d is stamped at %q, want no stamp", number, read)
		}

		retryLine := logLine("ci reconcile reads a head again later: its record carries nothing on by itself",
			"repository", rulesRepo, "pr", strconv.Itoa(number), "sha", head,
			"retry_in", cireconcile.UnrecordedRetry.String())
		retriesBefore := len(server.process.linesMatching(retryLine))
		before := len(server.github.served())
		server.reconcileOnce(t)
		during := server.github.served()[before:]
		for _, suffix := range []string{"check-runs", "check-suites"} {
			if count := attemptsCount(during, "/repos/"+rulesRepo+"/commits/"+head+"/"+suffix); count != 1 {
				t.Errorf("the repair listed #%d's %s %d times, want once: %q", number, suffix, count, attemptsReadsOf(during, head))
			}
		}
		if count := attemptsCount(attemptsReadsOf(during, head), "/repos/"+rulesRepo+"/actions/runs"); count != 1 {
			t.Errorf("the repair listed workflow runs %d times, want once for #%d's missing suite facts: %q", count, number, attemptsReadsOf(during, head))
		}
		canonical, found := attemptsRecord(t, records, number, head)
		if !found || canonical.Webhook || canonical.WebhookAt != 0 || !canonical.RunsWhole {
			t.Errorf("the canonical record after repair is %+v (found %t), want whole runs and no invented webhook mark", canonical, found)
		}
		aliasAfter := readAlias()
		if !aliasAfter.Webhook || aliasAfter.WebhookAt != aliasBefore.WebhookAt || !aliasAfter.RunsWhole {
			t.Errorf("the alias after repair is %+v, want whole runs and its unchanged webhook mark at %d", aliasAfter, aliasBefore.WebhookAt)
		}
		for spelling, state := range map[string]cirecord.State{rulesRepo: canonical, aliasOwner + "/" + aliasName: aliasAfter} {
			if check, held := attemptsRecordedRun(state, attemptsBuild, attemptsCheckRunID(number, 2)); !held || check.Status != "in_progress" || check.SuiteID != strconv.FormatInt(attemptsSuite(number, 2), 10) {
				t.Errorf("the repaired record under %s holds the running run as %+v (held %t), want run %d in progress in suite %d",
					spelling, check, held, attemptsCheckRunID(number, 2), attemptsSuite(number, 2))
			}
		}
		requireSuiteFacts(t, records, number, head, runningSuite, cirecord.Attempt{Number: 1, StartedAt: runningSuite.RunStartedAt})
		server.requireWholeRead(t, number, "")
		if read, _ := server.attemptsRow(t, number); read != "" {
			t.Errorf("after the whole read #%d is stamped at %q, want no stamp: the canonical running record is unmarked even though its repaired alias is marked", number, read)
		}
		server.process.awaitLinesQueuedSoFar(t)
		if retries := len(server.process.linesMatching(retryLine)) - retriesBefore; retries != 1 {
			t.Errorf("the pass scheduled #%d to be read again %d times, want once after its whole read", number, retries)
		}
	})
}
