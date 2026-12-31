//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// rulesetWakeRefusal is the error the release before this one (legion-envoy-v67.4.1) logs where a
// row of merge_window_readiness_policy_fences is a policy the branch's effective rules do not show.
const rulesetWakeRefusal = "do not show the delivered policy of ruleset"

// releaseBeforeRuleset is the id of the ruleset whose row the release before stored in production
// (recorded at 2026-12-31 01:34:44Z, the table's only row when read at 10:50:55Z).
const releaseBeforeRuleset = 30826390

// A ruleset delivery to this build records a wake of its repository in
// merge_window_readiness_policy_fences. The release before this one reads each row of that table
// as a ruleset policy GitHub delivered, and leaves each pull request's GitHub facts without rules
// until the branch's effective rules show that policy. After a roll back to that release, the row
// of this build's wake must be one it reads as met: the release reads the rules of #7 again after
// the wake, as it does where no wake was recorded.
//
// That release also stored its own row for each ruleset it was delivered, under the ruleset's id
// and with the ruleset's rules whole, and fails each read where those rules are not the rules GitHub
// applies now. Here it stored the row of ruleset 30826390 requiring build; the ruleset then comes to
// require build and lint, the edit this build's wake follows. After the wake the release reads #7's
// rules, build and lint, as current.
//
// Fails where the release before leaves #7's facts without the rules GitHub applies after this
// build's wake, or logs after the wake that the effective rules do not show the wake's policy or the
// policy of ruleset 30826390, which this build's wake left in the table.
func TestTheReleaseBeforeReadsTheRulesOverARulesetWakesFence(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	b := &twoBuilds{dispatchPair: newPair(t), build: build}
	ctx := t.Context()
	pool := b.database.Pool
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', 'acme/window');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACME-1', 'ACME', 1, 'Window test', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the issue for pull request attribution: %v", err)
	}
	github := &rulesetWakeGitHub{pulls: &windowOffGitHub{t: t}, required: []string{"build"}}
	// The row the release before stores for a delivery of the ruleset (recordReadinessPolicy there):
	// the ruleset's id, and its rules as the delivery's body gave them, the rules GitHub applies now.
	witness, err := json.Marshal(map[string]any{"action": "edited", "id": releaseBeforeRuleset, "target": "branch", "enforcement": "active",
		"updated_at": "2026-12-31T01:34:44Z", "rules": github.rules()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		values ($1, $2, clock_timestamp() - interval '1 hour', $3::jsonb)`, windowOffRepo, releaseBeforeRuleset, witness); err != nil {
		t.Fatalf("record the release before's row of ruleset %d: %v", releaseBeforeRuleset, err)
	}
	_, pemText := githubtest.Key(t)
	previous := b.startPrevious(t, map[string]string{
		"DISPATCH_GITHUB_API_BASE":                  githubtest.Server(t, githubtest.Spec{Handle: http.HandlerFunc(github.serve)}),
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": windowOffDeliveryReconcileInterval.String(),
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
		"DISPATCH_TEST_RECONCILE_AT_START":          "1",
		"DISPATCH_PPROF_PORT":                       "0",
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.ruleset-wake",
		"DISPATCH_APP_PEM_B64":                      pemText,
		"DISPATCH_MERGE_WINDOW_REPOS":               windowOffRepo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL":          listenWindowOffWorker(t, cleanConflictWorker()),
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("GitHub requests the fixture did not answer: %v", github.unanswered())
			t.Logf("the release before's output:\n%s", previous.Output.String())
		}
	})
	t.Logf("the release before is %s", shortCommit(build.commit))

	publisher := connectEventPublisher(t, b.nats)
	acknowledged := func() (bool, uint64) {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return false, 0
		}
		return info.PushBound, info.AckFloor.Stream
	}
	testwait.Eventually(t, "the release before's delivery intake to bind", func() bool {
		bound, _ := acknowledged()
		return bound
	})
	envelope := windowOffPullRequestEnvelope(t, github.pulls, 7, "opened", "ACME-1", "feature", windowOffHead)
	ack, err := publisher.PublishAckWithin(ctx, envelope)
	if err != nil {
		t.Fatalf("publish %s: %v", envelope.Topic, err)
	}
	testwait.Until(t, "the release before to acknowledge the pull request", func() (uint64, bool) {
		_, floor := acknowledged()
		return floor, floor >= ack.Sequence
	})
	testwait.Until(t, "the open head of #7 and the record of the default branch main", func() (string, bool) {
		var state, branch string
		err := pool.QueryRow(ctx, `select coalesce((select state from pull_request_heads where repo = $1 and number = 7 and head_sha = $2), ''),
			coalesce((select default_branch from merge_window_repositories where repo = $1), '')`, windowOffRepo, windowOffHead).Scan(&state, &branch)
		return fmt.Sprintf("head %q, default branch %q, %v", state, branch, err), err == nil && state == "open" && branch == "main"
	})
	if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ($1, 7, $2) on conflict do nothing`,
		windowOffRepo, windowOffHead); err != nil {
		t.Fatalf("record #7's facts row: %v", err)
	}

	// The ruleset changes: it requires lint too. This build's intake then applies the ruleset
	// delivery: it drops the rules of #7's facts, records the repository's wake and wakes the release
	// before's readiness repair.
	github.require("build", "lint")
	wake, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "repository_ruleset",
		Delivery: "ruleset-wake-delivery", EventID: "ruleset-wake-event", TraceID: "ruleset-wake-trace",
		Body: map[string]any{"action": "edited", "repository_ruleset": map[string]any{"id": float64(releaseBeforeRuleset), "target": "branch"},
			"repository": map[string]any{"full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}}})
	if !ok {
		t.Fatal("the ruleset delivery made no readiness envelope")
	}
	if err := delivery.ApplyWindowEnvelope(ctx, pool, []string{windowOffRepo}, wake); err != nil {
		t.Fatalf("apply the ruleset delivery: %v", err)
	}
	woken := len(previous.Output.String())
	var fences int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_readiness_policy_fences where repo = $1`, windowOffRepo).Scan(&fences); err != nil || fences == 0 {
		t.Fatalf("control: the wake recorded %d fence rows (%v), want its own", fences, err)
	}

	type rules struct {
		kind     string
		current  bool
		required []string
		refused  string
	}
	got := testwait.Until(t, "the release before to read #7's rules, build and lint, after the wake", func() (rules, bool) {
		if after := previous.Output.String()[woken:]; strings.Contains(after, rulesetWakeRefusal) {
			_, refusal, _ := strings.Cut(after, rulesetWakeRefusal)
			refusal, _, _ = strings.Cut(refusal, "\n")
			return rules{refused: rulesetWakeRefusal + refusal}, true
		}
		var r rules
		err := pool.QueryRow(ctx, `select coalesce(jsonb_typeof(github_readiness->'rules'), ''),
			coalesce((github_readiness->>'read_at')::timestamptz > github_readiness_invalidated_at, false),
			array(select jsonb_array_elements_text(case when jsonb_typeof(github_readiness#>'{rules,required}') = 'array'
				then github_readiness#>'{rules,required}' else '[]' end) order by 1)
			from pull_request_window_facts where repo = $1 and number = 7`, windowOffRepo).Scan(&r.kind, &r.current, &r.required)
		return r, err == nil && r.kind == "object" && r.current && slices.Equal(r.required, []string{"build", "lint"})
	})
	if got.refused != "" {
		t.Fatalf("after the wake the release before refused a row of the fence table: its output says the effective rules %s", got.refused)
	}
}

// rulesetWakeGitHub answers the GitHub reads of one open pull request, #7 of acme/window, whose
// default branch main has the rules of ruleset 30826390, which require the checks named in required.
// It answers a request it does not know with 404 and records it, since the release before may read
// more than this build does.
type rulesetWakeGitHub struct {
	pulls    *windowOffGitHub
	mu       sync.Mutex
	other    []string
	required []string
}

// require makes the ruleset require the checks named.
func (g *rulesetWakeGitHub) require(checks ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.required = checks
}

// rules is the ruleset's rules as GitHub gives them, a required_status_checks rule of the checks it
// requires.
func (g *rulesetWakeGitHub) rules() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	checks := make([]map[string]any, 0, len(g.required))
	for _, name := range g.required {
		checks = append(checks, map[string]any{"context": name})
	}
	return []map[string]any{{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": checks}}}
}

func (g *rulesetWakeGitHub) unanswered() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.other)
}

func (g *rulesetWakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	const installation = `{"id":1,"permissions":{"checks":"write","contents":"read","metadata":"read","pull_requests":"read"}}`
	label := r.Method + " " + r.URL.Path
	status, answer := http.StatusOK, ""
	switch {
	case label == "GET /app/installations", label == "GET /app/hook/deliveries":
		answer = `[]`
	case label == "GET /app":
		answer = `{"id":1,"slug":"ruleset-wake"}`
	case label == "GET "+windowOffRepoPath+"/installation", label == "GET /app/installations/1":
		answer = installation
	case label == windowOffMetadataRead:
		answer = `{"id":1,"full_name":"` + windowOffRepo + `","default_branch":"main"}`
	case label == "POST /app/installations/1/access_tokens":
		var grant struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&grant)
		body, err := json.Marshal(map[string]any{"token": "ghs_ruleset_wake", "expires_at": time.Now().Add(time.Hour), "permissions": grant.Permissions,
			"repositories": []map[string]any{{"id": 1, "full_name": windowOffRepo}}})
		if err == nil {
			status, answer = http.StatusCreated, string(body)
		}
	case label == "POST /graphql":
		var query struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err == nil && rulesetWakeKnownQuery(query.Query, query.Variables) {
			kind, data := g.pulls.graphQL(query.Query, query.Variables)
			label += " (" + kind + ")"
			answer = `{"data":{` + data + `,"rateLimit":{"cost":1}}}`
		}
	case label == "GET "+windowOffRepoPath+"/pulls/7":
		answer = g.pulls.pull(r.URL.Path)
	case label == "GET "+windowOffRepoPath+"/rules/branches/main":
		rules := g.rules()
		for _, rule := range rules {
			rule["ruleset_id"], rule["ruleset_source"], rule["ruleset_source_type"] = releaseBeforeRuleset, windowOffRepo, "Repository"
		}
		if body, err := json.Marshal(rules); err == nil {
			answer = string(body)
		}
	case label == "GET "+windowOffRepoPath+"/branches/main":
		answer = `{"name":"main","protected":false,"protection":{"enabled":false}}`
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs"):
		answer = `{"total_count":0,"check_runs":[]}`
	case r.Method == http.MethodPost && r.URL.Path == windowOffRepoPath+"/check-runs":
		status, answer = http.StatusCreated, `{"id":1}`
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, windowOffRepoPath+"/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
		answer = `{"total_count":0,"workflow_runs":[]}`
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, windowOffRepoPath+"/actions/workflows/"):
		answer = `{"state":"active"}`
	}
	if answer == "" {
		g.mu.Lock()
		g.other = append(g.other, label)
		g.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, answer)
}

// rulesetWakeKnownQuery reports whether windowOffGitHub.graphQL answers query: the open list, the
// merge queue, or a read of #7 alone.
func rulesetWakeKnownQuery(query string, variables map[string]any) bool {
	if variables["owner"] != windowOffOwner || variables["name"] != windowOffName {
		return false
	}
	if strings.Contains(query, "pullRequests(states:OPEN") || strings.Contains(query, "mergeQueue") {
		return true
	}
	_, more := variables["n1"]
	return strings.Contains(query, "p0:pullRequest(") && variables["n0"] == float64(7) && !more
}

// cleanConflictWorker answers each conflict question clean.
func cleanConflictWorker() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		answers := make([]conflicts.Answer, len(request.Questions))
		for i, question := range request.Questions {
			answers[i] = conflicts.Answer{Question: question, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(conflicts.Response{Answers: answers})
	})
}
