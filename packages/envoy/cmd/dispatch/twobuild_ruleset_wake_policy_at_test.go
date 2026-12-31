//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The release before this one (legion-envoy-v67.4.1) answers a workflow task's GitHub readiness
// of a pull request YES only where the rules of its GitHub facts hold, as policy_at, the latest
// time of the repository's rows in merge_window_readiness_policy_fences
// (workflowstore/task_pull_evidence.go there), and this build's ruleset wake writes such a row.
// While the two releases run side by side, and after a roll back, the facts this build read after
// a wake must answer YES there as the facts that release reads itself do.
//
// This build reads #7's facts in the test's own process (ReadGitHubReadinessForTwoBuilds); the
// release before runs with no merge window repository, so it reads and stores no facts, and
// answers on this build's alone.
//
// Fails where the facts this build stored after a ruleset wake hold no policy_at, or another time
// than the latest fence's: the release before then answers UNKNOWN for a pull request whose every
// other fact is ready, until it reads the facts again itself.
func TestTheReleaseBeforeAnswersYesOnFactsThisReleaseReadAfterARulesetWake(t *testing.T) {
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
		t.Fatalf("seed the issue of the task: %v", err)
	}
	previous := b.startPrevious(t, map[string]string{"DISPATCH_PPROF_PORT": "0"})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the release before's output:\n%s", previous.Output.String())
		}
	})
	t.Logf("the release before is %s", shortCommit(build.commit))

	github := &policyAtGitHub{pulls: &windowOffGitHub{t: t}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("GitHub requests the fixture did not answer: %v", github.unanswered())
		}
	})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.policy-at", PEM: pem},
		githubtest.Server(t, githubtest.Spec{Handle: http.HandlerFunc(github.serve)}))
	if err != nil {
		t.Fatal(err)
	}
	reader := delivery.NewWindowReconcile(pool, client, cievents.StoreReader{Queryer: pool}, []string{windowOffRepo}, slog.Default()).
		WithGitHubReadiness([]string{windowOffRepo}).WithHeads(delivery.NewAttributor(), nil)
	if err := reader.Pass(ctx); err != nil {
		t.Fatalf("this build's merge window pass: %v", err)
	}
	// The release before recorded the repositories it watches, none, at its start: this build's
	// record comes after it.
	if err := delivery.ConfigureTaskReadinessRepositories(ctx, pool, []string{windowOffRepo}); err != nil {
		t.Fatal(err)
	}
	// ACME-1 selects a plan of tasks, and #7 is bound to its task work (default/work), as the plan's
	// selection and its bind record them. The release before lists an issue's pull requests with
	// their GitHub readiness only where the issue's plan is a plan of tasks (readTaskPulls in
	// workflowstore/task_pull_evidence.go there); its plan route takes such a plan only from the
	// project's broker-proven daemon, so this build's store writes it, as this build's route does.
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:ACME", Proven: true}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: uuid.NewString(), Issue: "ACME-1", Project: new("ACME"), Generation: new(int64(1)),
			Source: new(workflowstore.PlanSourceDefault), Tasks: []workflowstore.PlanTask{{ID: "work", Role: "implementer"}},
		}, daemon, time.Now())
		if err != nil {
			return fmt.Errorf("write the plan: %w", err)
		}
		if err := workflowstore.SyncTaskPlan(ctx, tx, "ACME-1", nil, &plan, nil); err != nil {
			return fmt.Errorf("select the plan's tasks: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			values ($1, 7, 'ACME-1', 'default/work')`, windowOffRepo); err != nil {
			return fmt.Errorf("bind #7 to the task: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("setup: ACME-1's plan of tasks and #7's bind: %v", err)
	}
	// #7's head is its repository's own, as the head's verification records it.
	tag, err := pool.Exec(ctx, `update pull_request_heads set event_at = now(), verified_repository_head_sha = head_sha,
		verified_head_repository = repo, verified_repository_event_at = now()
		where lower(repo) = $1 and number = 7 and head_sha = $2`, windowOffRepo, windowOffHead)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("setup: record #7's head as its repository's own: %v (%d rows)", err, tag.RowsAffected())
	}

	read := func(when string) policyAtFacts {
		t.Helper()
		if err := reader.ReadGitHubReadinessForTwoBuilds(ctx); err != nil {
			t.Logf("this build's readiness read %s: %v", when, err)
		}
		facts := readPolicyAtFacts(t, pool)
		if !facts.current {
			t.Fatalf("setup: %s this build stored no current facts with rules for #7: %s", when, facts)
		}
		return facts
	}
	before := read("before any ruleset wake")
	if state, answer := previousReadinessOfSeven(t, previous); state != "YES" {
		t.Fatalf("control: before any ruleset wake the release before answers %q for #7 on the facts this build read, want YES: %s; its answer %s",
			state, before, answer)
	}

	wake, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "repository_ruleset",
		Delivery: "policy-at-wake-delivery", EventID: "policy-at-wake-event", TraceID: "policy-at-wake-trace",
		Body: map[string]any{"action": "edited", "repository_ruleset": map[string]any{"id": float64(71), "target": "branch"},
			"repository": map[string]any{"full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}}})
	if !ok {
		t.Fatal("the ruleset delivery made no readiness envelope")
	}
	if err := delivery.ApplyWindowEnvelope(ctx, pool, []string{windowOffRepo}, wake); err != nil {
		t.Fatalf("apply the ruleset delivery: %v", err)
	}
	// The wake's settle margin passes: its fence moves an hour back, so the next read stores facts.
	if tag, err := pool.Exec(ctx, `update merge_window_readiness_policy_fences set recorded_at = recorded_at - interval '1 hour'
		where repo = $1`, windowOffRepo); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("setup: the wake recorded no fence to settle: %v (%d rows)", err, tag.RowsAffected())
	}
	after := read("after the ruleset wake")
	if after.latestFence == nil {
		t.Fatalf("setup: after the wake the repository holds no fence: %s", after)
	}
	if state, answer := previousReadinessOfSeven(t, previous); state != "YES" {
		t.Fatalf("after a ruleset wake the release before answers %q for #7 on the facts this build read again, want YES: %s; its answer %s",
			state, after, answer)
	}
}

// policyAtFacts is what #7's stored GitHub facts hold of their read and their rules.
type policyAtFacts struct {
	current     bool
	policyAt    *time.Time
	latestFence *time.Time
	raw         string
}

func (f policyAtFacts) String() string {
	return fmt.Sprintf("facts current %t, rules policy_at %v, latest fence %v, facts %s", f.current, f.policyAt, f.latestFence, f.raw)
}

// readPolicyAtFacts reads #7's facts: current where they hold rules and a read after their last
// invalidation and after the latest fence of the repository.
func readPolicyAtFacts(t *testing.T, pool *store.Pool) policyAtFacts {
	t.Helper()
	var f policyAtFacts
	if err := pool.QueryRow(t.Context(), `select
			coalesce(jsonb_typeof(f.github_readiness->'rules') = 'object'
				and (f.github_readiness->>'read_at')::timestamptz > coalesce(f.github_readiness_invalidated_at, '-infinity')
				and (f.github_readiness->>'read_at')::timestamptz > coalesce(fence.at, '-infinity'), false),
			(f.github_readiness#>>'{rules,policy_at}')::timestamptz, fence.at, coalesce(f.github_readiness::text, '')
		from pull_request_window_facts f
		cross join lateral (select max(p.recorded_at) as at from merge_window_readiness_policy_fences p where p.repo = f.repo) fence
		where f.repo = $1 and f.number = 7`, windowOffRepo).Scan(&f.current, &f.policyAt, &f.latestFence, &f.raw); err != nil {
		t.Fatalf("read #7's facts: %v", err)
	}
	return f
}

// previousReadinessOfSeven is the GitHub readiness the release before answers for #7 in ACME-1's
// workflow (GET /api/v2/issues/{key}/workflow), and the whole answer.
func previousReadinessOfSeven(t *testing.T, previous *dispatchProcess) (string, string) {
	t.Helper()
	var answer any
	raw := getJSON(t, previous, "/api/v2/issues/ACME-1/workflow", &answer)
	pull := workflowPullOf(answer, windowOffRepo, 7)
	if pull == nil {
		return "", string(raw)
	}
	readiness, _ := pull["github_readiness"].(map[string]any)
	state, _ := readiness["state"].(string)
	return state, string(raw)
}

// workflowPullOf finds the pull request number of repo in an answer's pull_requests, at any depth.
func workflowPullOf(value any, repo string, number int) map[string]any {
	switch v := value.(type) {
	case map[string]any:
		if pulls, ok := v["pull_requests"].([]any); ok {
			for _, p := range pulls {
				pull, _ := p.(map[string]any)
				if n, _ := pull["number"].(float64); int(n) == number && strings.EqualFold(fmt.Sprint(pull["repository"]), repo) {
					return pull
				}
			}
		}
		for _, child := range v {
			if pull := workflowPullOf(child, repo, number); pull != nil {
				return pull
			}
		}
	case []any:
		for _, child := range v {
			if pull := workflowPullOf(child, repo, number); pull != nil {
				return pull
			}
		}
	}
	return nil
}

// policyAtGitHub answers this build's reads of acme/window, whose one open pull request #7 is
// ready: its default branch main requires the check build, which passed at the head, and an
// approval at the head meets its review rules (windowOffGitHub). It answers a request it does not
// know with 404 and records it.
type policyAtGitHub struct {
	pulls *windowOffGitHub
	mu    sync.Mutex
	other []string
}

// policyAtPullIDs are GitHub's ids of #7 and its repository, as windowOffGitHub's readiness read
// answers them.
const policyAtPullIDs = `"fullDatabaseId":"9007199254740993","repository":{"fullDatabaseId":"1"}`

func (g *policyAtGitHub) unanswered() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.other)
}

func (g *policyAtGitHub) serve(w http.ResponseWriter, r *http.Request) {
	const installation = `{"id":1,"permissions":{"checks":"write","contents":"read","metadata":"read","pull_requests":"read"}}`
	label := r.Method + " " + r.URL.Path
	status, answer := http.StatusOK, ""
	switch {
	case label == "GET /app/installations", label == "GET /app/hook/deliveries":
		answer = `[]`
	case label == "GET /app":
		answer = `{"id":1,"slug":"policy-at"}`
	case label == "GET "+windowOffRepoPath+"/installation", label == "GET /app/installations/1":
		answer = installation
	case label == windowOffMetadataRead:
		answer = `{"id":1,"full_name":"` + windowOffRepo + `","default_branch":"main"}`
	case label == "POST /app/installations/1/access_tokens":
		var grant struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&grant)
		body, err := json.Marshal(map[string]any{"token": "ghs_policy_at", "expires_at": time.Now().Add(time.Hour), "permissions": grant.Permissions,
			"repositories": []map[string]any{{"id": 1, "full_name": windowOffRepo}}})
		if err == nil {
			status, answer = http.StatusCreated, string(body)
		}
	case label == "POST /graphql":
		var query struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err == nil && policyAtKnownQuery(query.Query, query.Variables) {
			kind, data := g.pulls.graphQL(query.Query, query.Variables)
			if kind == "open pull request list" && strings.Contains(query.Query, "fullDatabaseId") {
				// GitHub answers each field a query names. The readiness census names the ids, and
				// for a pull request bound to a task compares the ids its list answers with the ids
				// its batch read answers (censusHead), so the list answers the batch's ids.
				listed := strings.Replace(data, `{"number":7,`, `{"number":7,`+policyAtPullIDs+`,`, 1)
				if listed == data {
					g.pulls.t.Errorf("the open pull request list holds no #7 to answer its ids: %s", data)
				}
				data = listed
			}
			label += " (" + kind + ")"
			answer = `{"data":{` + data + `,"rateLimit":{"cost":1}}}`
		}
	case label == "GET "+windowOffRepoPath+"/pulls/7":
		// The reconcile records #7's head row from this read, in the shape the pull request intake
		// reads (windowOffPullRequestEnvelope).
		repo := map[string]any{"full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
		body, err := json.Marshal(map[string]any{"number": 7, "state": "open", "title": "ACME-1: Policy at",
			"user": map[string]any{"login": "octocat"}, "body": "Dispatch: ACME-1",
			"head": map[string]any{"sha": windowOffHead, "ref": "feature", "repo": repo},
			"base": map[string]any{"ref": "main", "repo": repo}})
		if err == nil {
			answer = string(body)
		}
	case label == "GET "+windowOffRepoPath+"/rules/branches/main":
		answer = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build"}]}}]`
	case label == "GET "+windowOffRepoPath+"/branches/main":
		answer = `{"name":"main","protected":false,"protection":{"enabled":false}}`
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs"):
		answer = `{"total_count":0,"check_runs":[]}`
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

// policyAtKnownQuery reports whether windowOffGitHub.graphQL answers query: the open list, the
// merge queue, or a read of #7 alone.
func policyAtKnownQuery(query string, variables map[string]any) bool {
	if variables["owner"] != windowOffOwner || variables["name"] != windowOffName {
		return false
	}
	if strings.Contains(query, "pullRequests(states:OPEN") || strings.Contains(query, "mergeQueue") {
		return true
	}
	_, more := variables["n1"]
	return strings.Contains(query, "p0:pullRequest(") && variables["n0"] == float64(7) && !more
}
