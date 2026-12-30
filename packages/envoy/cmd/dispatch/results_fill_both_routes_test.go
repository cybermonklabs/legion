package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestBothResultsRoutesAnswerAnOlderIssueFromTheFill(t *testing.T) {
	t.Parallel()
	const repo, prefix = "acme/fill", "/repos/acme/fill"
	ctx := t.Context()
	database := storetest.Open(t)
	cieventstest.ServeForTest(t, database.Pool)
	if _, err := database.Pool.Exec(ctx, `insert into projects(key, name, default_assignee) values ('FILL', 'FILL', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	keyless, err := appContextFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database, Lifetime: ctx})
	if err != nil {
		t.Fatalf("build the server with no App key: %v", err)
	}
	seed := censusAPI(t, keyless)
	var issue struct{ Key string }
	if raw := seed(t, http.MethodPost, "/api/v1/issues", `{"project":"FILL","title":"Work merged before the facts were stored","spec":"A spec\n","repo":"acme/fill"}`, http.StatusCreated); json.Unmarshal(raw, &issue) != nil || issue.Key == "" {
		t.Fatalf("decode the seeded issue: %s", raw)
	}
	path := "/api/v1/issues/" + issue.Key
	seed(t, http.MethodPost, path+"/artifacts",
		`{"name":"verification.md","content":":::check{#k1 when=\"after_merge\"}\nProduction answers at the merged commit.\n:::\n"}`, http.StatusCreated)
	sha := func(n int) string { return fmt.Sprintf("%040d", n) }
	before, head, merge, after, tip := sha(1), sha(2), sha(3), sha(4), sha(5)
	recorded := map[string]string{}
	for _, commit := range []string{before, after} {
		var answer struct{ Result struct{ ID string } }
		raw := seed(t, http.MethodPost, path+"/results",
			fmt.Sprintf(`{"check":"k1","verdict":"pass","commit":%q,"negative_control":"The broken build failed."}`, commit), http.StatusCreated)
		if json.Unmarshal(raw, &answer) != nil || answer.Result.ID == "" {
			t.Fatalf("decode the result at %s: %s", commit, raw)
		}
		recorded[commit] = answer.Result.ID
	}
	repositoryID, pullID := apitest.TestPullIDs(repo, 51)
	if _, err := database.Pool.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		values ('FILL', $1, $2) on conflict (project, repo) do update set repository_id = excluded.repository_id`, repo, repositoryID); err != nil {
		t.Fatalf("seed the project's GitHub repository ID: %v", err)
	}
	merged := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -30)
	if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 51, PullRepositoryID: repositoryID, PullRequestID: pullID, HeadSHA: head, HeadRef: "legion/" + issue.Key, BaseRef: "main", State: "merged", IssueKey: &issue.Key,
		AttributionSource: "branch", AttributionComplete: true, Title: issue.Key + ": the work",
		URL: "https://github.com/" + repo + "/pull/51", MergeCommitSHA: merge, MergedAt: &merged, EventAt: &merged, CheckedAt: &merged,
	}); err != nil {
		t.Fatalf("seed the stored merge: %v", err)
	}

	answers := map[string]string{
		prefix:                         fmt.Sprintf(`{"id":%d,"full_name":%q,"default_branch":"main"}`, repositoryID, repo),
		prefix + "/git/ref/heads/main": fmt.Sprintf(`{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, tip),
	}
	line := []string{before, merge, after, tip}
	for base := range line {
		answers[prefix+"/commits/"+line[base]+"/pulls"] = `[]`
		for compared := range line {
			status := "ahead"
			if compared < base {
				status = "behind"
			}
			answers[prefix+"/compare/"+line[base]+"..."+line[compared]] = fmt.Sprintf(`{"status":%q,"total_commits":0,"commits":[]}`, status)
		}
	}
	reset := time.Now().Add(time.Hour).Unix()
	fake := &serverRateGitHub{coreReset: reset, graphQLReset: reset, coreResetReady: make(chan struct{})}
	github := githubtest.NewCounter(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if answer, held := answers[r.URL.Path]; held {
			_, _ = fmt.Fprint(w, answer)
			return
		}
		fake.serve(w, r)
	}})
	_, pem := githubtest.Key(t)
	keyed, err := appContextFor(t, resolveWith(t, map[string]string{"DISPATCH_GITHUB_API_BASE": github.URL()}), routes.AppContextOptions{
		Store: database, App: &auth.AppConfig{ID: 4242, ClientID: "Iv1.fill", PEM: pem}, Lifetime: ctx,
	})
	if err != nil {
		t.Fatalf("build the server with the App key: %v", err)
	}
	get := censusAPI(t, keyed)
	want := func(when string, pass displaymodel.CheckPassStands, stands map[string]model.ResultCommitStands) {
		t.Helper()
		for _, route := range []string{path + "/results", "/api/v2/issues/" + issue.Key + "/checks"} {
			sent := len(github.Requests())
			var body struct{ Checks, Items []displaymodel.CheckBlock }
			raw := get(t, http.MethodGet, route, "", http.StatusOK)
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("decode %s %s: %v (%s)", route, when, err, raw)
			}
			if took := github.Requests()[sent:]; len(took) != 0 {
				t.Errorf("GET %s %s sent GitHub %+v, want nothing", route, when, took)
			}
			checks := slices.Concat(body.Checks, body.Items)
			if len(checks) != 1 || len(checks[0].Results) != len(stands) {
				t.Fatalf("GET %s %s holds %+v, want k1 with %d results", route, when, checks, len(stands))
			}
			if got := checks[0].PassStands; got.Answer != pass.Answer || got.Reason != pass.Reason {
				t.Errorf("GET %s %s: k1's pass stands %s (%q), want %s (%q)", route, when, got.Answer, got.Reason, pass.Answer, pass.Reason)
			}
			for _, result := range checks[0].Results {
				held := stands[result.CommitSHA]
				if result.ID != recorded[result.CommitSHA] || result.CommitStands == nil ||
					result.CommitStands.Answer != held.Answer || result.CommitStands.Reason != held.Reason {
					t.Errorf("GET %s %s: the result %s at %s stands %+v, want %s (%q)",
						route, when, result.ID, result.CommitSHA, result.CommitStands, held.Answer, held.Reason)
				}
			}
		}
	}
	unrecorded := model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonNotRecorded}
	want("before the fill", displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonNotRecorded},
		map[string]model.ResultCommitStands{before: unrecorded, after: unrecorded})

	var out bytes.Buffer
	if code := runResultsFill(ctx, nil, envGetter(map[string]string{
		"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_GITHUB_API_BASE": github.URL(),
		"DISPATCH_APP_ID": "4242", "DISPATCH_APP_CLIENT_ID": "Iv1.fill", "DISPATCH_APP_PEM_B64": pem,
	}), &out, &out, clock.Real()); code != 0 {
		t.Fatalf("results-fill answered %d, want 0; it printed:\n%s", code, out.String())
	}
	want("after the fill", displaymodel.CheckPassStands{Answer: model.PassStandsYes}, map[string]model.ResultCommitStands{
		before: {Answer: model.CommitOtherCommit}, after: {Answer: model.CommitAtBasis},
	})
}
