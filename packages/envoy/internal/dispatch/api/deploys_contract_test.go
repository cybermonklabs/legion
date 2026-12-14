package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestADeployRecordNamesItsWriter(t *testing.T) {
	t.Parallel()
	for _, actor := range []model.Actor{
		{Kind: "user", ID: "alice", Proven: true},
		{Kind: "session", ID: "personal", Owner: new("alice"), Credential: &model.Credential{TokenID: "token"}},
		{Kind: "session", ID: "pod", Service: new("system:serviceaccount:acme:worker")},
		{Credential: &model.Credential{}},
		{Kind: "session", ID: "broker", Owner: new("alice"), Proven: true, Credential: &model.Credential{Session: "broker", Scopes: []string{model.ScopePerson}}},
		{Kind: "session", ID: "job", Service: new("acme/release/.github/workflows/deploy.yml@refs/heads/main"), Proven: true},
	} {
		if got, want := deployWriterOf(actor), actor.Recorded(); !reflect.DeepEqual(got, want) {
			t.Errorf("writer for %+v = %+v, want %+v", actor, got, want)
		}
	}
}

func TestALiveCheckCountsOnlyTheDeployOfTheProgramItNames(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A named program", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
	unnamed := rig.issue(t, "An unnamed program", ":::check{#live when=\"after_merge\" subject=\"production\"}\nThe program answers.\n:::\n")
	for index, key := range []string{issue, unnamed} {
		writeKnownMergeOnBase(t, rig.database, "acme/widgets", 200+index, headCommit, key, "main", afterMergeM)
	}
	rig.github.carry("main", afterMergeM, afterMergeC1, afterMergeC2, afterMergeC0)
	rig.github.hold(afterMergeM, afterMergeC1, afterMergeC2, afterMergeC0)
	postDeploy(t, rig.handler, deployBody("renderer", afterMergeC1), http.StatusCreated)
	worker := postDeploy(t, rig.handler, deployBody("worker", afterMergeC2), http.StatusCreated)
	wrong := rig.record(t, issue, "live", "tester", "pass", afterMergeC1)
	read := readLiveCheck(t, rig.handler, issue, "")
	requireLiveDecision(t, "another program's commit", read, "unknown", "no_result_from_deploy", "", &worker)
	requireNotCounted(t, read, wrong, "it names a commit that the current deploy of the program this check reads does not run")
	rig.record(t, issue, "live", "tester", "pass", afterMergeC2)
	requireLiveDecision(t, "the named program's result", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC2, &worker)
	postDeploy(t, rig.handler, deployBody("renderer", afterMergeC0), http.StatusCreated)
	requireLiveDecision(t, "another program's deploy changes nothing", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC2, &worker)
	rig.record(t, unnamed, "live", "tester", "pass", afterMergeC2)
	read = readLiveCheck(t, rig.handler, unnamed, "")
	requireLiveDecision(t, "two programs and no name", read, "unknown", "program_not_named", "", nil)
	if read.PassStands.Deploy != nil {
		t.Fatalf("an unnamed program chose a deploy: %+v", read.PassStands.Deploy)
	}
	fail := rig.record(t, issue, "live", "reviewer", "fail", afterMergeC2)
	read = readLiveCheck(t, rig.handler, issue, "")
	requireLiveDecision(t, "the newest live result is a fail", read, "no", "fail", afterMergeC2, &worker)
	if !slices.Equal(read.PassStands.Results, []string{fail}) {
		t.Fatalf("the live fail is decided by %v, want %s", read.PassStands.Results, fail)
	}
	pass := rig.record(t, issue, "live", "tester", "pass", afterMergeC2)
	read = readLiveCheck(t, rig.handler, issue, "")
	requireLiveDecision(t, "the newest live pass ends the failure", read, "yes", "", afterMergeC2, &worker)
	if !slices.Equal(read.PassStands.Results, []string{pass}) {
		t.Fatalf("the live pass is decided by %v, want %s", read.PassStands.Results, pass)
	}
}

func TestAnUnnamedLiveCheckReadsTheOnlyProgram(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "One program", ":::check{#live when=\"after_merge\" subject=\"graph\"}\nThe graph answers.\n:::\n")
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 300, headCommit, issue, "main", afterMergeM)
	rig.github.carry("main", afterMergeM, afterMergeC1)
	rig.github.hold(afterMergeM, afterMergeC1)
	deploy := postDeploy(t, rig.handler, deployBody("worker", afterMergeC1), http.StatusCreated)
	rig.record(t, issue, "live", "tester", "pass", afterMergeC1)
	requireLiveDecision(t, "the only program is unambiguous", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC1, &deploy)
}

func TestARecordedDeployWakesEachOpenIssueThatHoldsALiveResult(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	var issues []string
	for index, attributes := range []string{
		`subject="production"`, `subject="code"`, `subject="graph" program="renderer"`,
		`subject="production"`, `subject="production"`, `subject="graph" program="worker"`,
	} {
		issues = append(issues, rig.issue(t, fmt.Sprintf("Event recipient %d", index+1), ":::check{#live when=\"after_merge\" "+attributes+"}\nThe system answers.\n:::\n"))
	}
	for index, issue := range issues {
		if index != 4 {
			rig.record(t, issue, "live", "tester", "pass", afterMergeC1)
		}
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `update issues set status = 'done', closed_at = now() where key = $1`, issues[3]); err != nil {
		t.Fatal(err)
	}
	postDeploy(t, rig.handler, deployBody("renderer", afterMergeC1), http.StatusCreated)
	// The route's commit wakes the fan-out worker, which this rig does not run: its pass is run here.
	if _, err := delivery.FanOutDeploys(context.Background(), rig.database.Pool, events.NewBroker()); err != nil {
		t.Fatalf("fan the deploy out: %v", err)
	}
	rows, err := rig.database.Pool.Query(context.Background(), `select issue_key from events where type = 'deploy.recorded' order by issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var recipients []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			t.Fatal(err)
		}
		recipients = append(recipients, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recipients, []string{issues[0], issues[2]}) {
		t.Fatalf("deploy recipients = %v, want only %s and %s", recipients, issues[0], issues[2])
	}
}

func TestADeployWriteRefusesAProjectScopedTokenBeforeItsBody(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-project-scoped-token-that-may-not-record-a-deploy"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	refused := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/deploys", token, map[string]any{"program": false}))
	if refused.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, refused).Code != apicode.ProjectScopeDeployment.V1Name() {
		t.Fatalf("project scope must precede invalid body parsing: %d %s", refused.Code, refused.Body)
	}
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from deploys`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the refused scope wrote %d deploys, %v", count, err)
	}
}

func TestADeployRouteRefusesACommitGitHubSaysTheRepositoryDoesNotHold(t *testing.T) {
	t.Parallel()
	options := resultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, map[string]bool{afterMergeC1: true}, "main",
		func(string, string) (int, string) { return http.StatusOK, "ahead" }, nil)
	handler, database, _ := newTestServer(t, options)
	refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/deploys", deployBody("worker", afterMergeC2), "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "DEPLOY_COMMIT_UNKNOWN") {
		t.Fatalf("an absent commit: %d %s", refused.Code, refused.Body)
	}
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from deploys`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the absent commit wrote %d deploys, %v", count, err)
	}
	postDeploy(t, handler, deployBody("worker", afterMergeC1), http.StatusCreated)
}

// TestADeployAsksGitHubOnlyAboutARepositoryItsCallerSees: a deploy's commit read (recordDeploy)
// asks GitHub about the deploy's repository on the caller's behalf, so it is made only for a
// caller who may read that repository (repositoryVisible). While acme/widgets is public, bob's
// deploy of a commit GitHub proves it does not hold is refused 400 DEPLOY_COMMIT_UNKNOWN. Once it
// is the repository of HUSH alone and HUSH is private, a hidden full member (bob) and a limited
// member (una) each ask GitHub nothing and answer what a deploy of a held commit answers: the
// deploys policy's refusal, read as a row they do not see. Alice, who sees HUSH, is still refused
// the absent commit and records the held one. Each row runs on both versions of POST deploys.
func TestADeployAsksGitHubOnlyAboutARepositoryItsCallerSees(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	var mu sync.Mutex
	var asked []string
	askedAbout := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
	upstream := githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, r.Method+" "+r.URL.Path)
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/" + repo + "/installation":
				fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
			case "POST /app/installations/77/access_tokens":
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
			case "GET /repos/" + repo + "/commits/" + afterMergeC1:
				fmt.Fprintf(w, `{"sha":%q}`, afterMergeC1)
			case "GET /repos/" + repo + "/commits/" + afterMergeC2:
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, afterMergeC2)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	world := newActorSightWorldWith(t, rlsServerConfig{app: &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}, githubAPIBase: upstream})
	if _, err := world.database.Pool.Exec(t.Context(), `update projects set default_repo = $1 where key = $2`, repo, rlsHush); err != nil {
		t.Fatal(err)
	}
	createdIssue(t, "file the repository's issue", world.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsHush, "title": "The repository's issue", "force": true,
	}))
	held, absent := deployBody("worker", afterMergeC1), deployBody("worker", afterMergeC2)
	for _, version := range deployVersions {
		before := len(askedAbout())
		refused := world.asOK(t, rlsMember, http.MethodPost, "/api/"+version+"/deploys", absent, http.StatusBadRequest)
		if code := decodeBody[refusalAnswer](t, refused).Code; code != "DEPLOY_COMMIT_UNKNOWN" || len(askedAbout()) == before {
			t.Fatalf("bob's %s deploy of a commit public %s does not hold answered %s after asking GitHub %v, want DEPLOY_COMMIT_UNKNOWN from its commit read",
				version, repo, code, askedAbout()[before:])
		}
	}
	world.hush(t)
	if _, err := world.database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'restricted')`, rlsUnlisted); err != nil {
		t.Fatal(err)
	}
	for _, version := range deployVersions {
		path := "/api/" + version + "/deploys"
		for _, caller := range []string{rlsMember, rlsUnlisted} {
			before := len(askedAbout())
			refused := world.as(t, caller, http.MethodPost, path, absent)
			hidden := world.as(t, caller, http.MethodPost, path, held)
			if got := askedAbout()[before:]; len(got) != 0 {
				t.Fatalf("%s's %s deploys to hidden %s asked GitHub %v, want nothing", caller, version, repo, got)
			}
			if hidden.Code != http.StatusNotFound || decodeBody[refusalAnswer](t, hidden) != (refusalAnswer{Code: "NOT_FOUND", Error: "not found"}) ||
				refused.Code != hidden.Code || refused.Body.String() != hidden.Body.String() {
				t.Fatalf("%s's %s deploys to hidden %s answered %d %s for an absent commit and %d %s for a held one, want the deploys policy's 404 NOT_FOUND for both",
					caller, version, repo, refused.Code, refused.Body, hidden.Code, hidden.Body)
			}
		}
		mine := world.asOK(t, rlsOwner, http.MethodPost, path, absent, http.StatusBadRequest)
		if code := decodeBody[refusalAnswer](t, mine).Code; code != "DEPLOY_COMMIT_UNKNOWN" {
			t.Fatalf("alice's %s deploy of a commit %s does not hold answered %s, want DEPLOY_COMMIT_UNKNOWN", version, repo, code)
		}
		world.asOK(t, rlsOwner, http.MethodPost, path, deployBody("worker-"+version, afterMergeC1), http.StatusCreated)
	}
	if recorded := world.text(t, `select string_agg(program, ',' order by program) from deploys where repo = $1`, repo); recorded != "worker-v1,worker-v2" {
		t.Fatalf("the deploys of %s are of the programs %q, want alice's worker-v1,worker-v2 alone", repo, recorded)
	}
}

func TestADeployedCommitBeforeTheMergeCannotDecideALiveCheck(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "The deployed commit predates the merge", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 400, headCommit, issue, "main", afterMergeM)
	rig.github.carry("main", afterMergeM, afterMergeC0, afterMergeC1)
	rig.github.hold(afterMergeM, afterMergeC1)
	before := postDeploy(t, rig.handler, deployBody("worker", afterMergeC0), http.StatusCreated)
	rig.record(t, issue, "live", "tester", "pass", afterMergeC0)
	requireLiveDecision(t, "a current build that does not hold the merge", readLiveCheck(t, rig.handler, issue, ""), "unknown", "deploy_not_merged", "", &before)
	after := postDeploy(t, rig.handler, deployBody("worker", afterMergeC1), http.StatusCreated)
	rig.record(t, issue, "live", "tester", "pass", afterMergeC1)
	requireLiveDecision(t, "a result of a build that holds the merge", readLiveCheck(t, rig.handler, issue, ""), "yes", "", afterMergeC1, &after)
}
