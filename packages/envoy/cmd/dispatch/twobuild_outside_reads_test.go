//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// outsideReads are reads that a server answers only with these settings.
type outsideReads struct {
	settings map[string]string
	caller   readHeader
	reads    []outsideRead
}

// outsideRead is a read whose answer has to hold a text, since several of these routes answer 200 with a reason where they
// could not ask.
type outsideRead struct{ route, target, holds string }

func (r outsideRead) versionRead() versionRead {
	return versionRead{subject: "the stored rows", route: "GET " + r.route, target: r.target}
}

// windowRows are what the merge window of the previous build stored of its last look at GitHub.
var windowRows = []rolloutRow{
	{"delivery/window_facts", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/rollout', 'main', repeat('c', 40), '{merge-window}', now())`},
	{"delivery/window_queue", `insert into merge_window_queues (repo, read_at, entries) values ('acme/rollout', now(),
		'[{"number": 3, "head": "head-3", "group": "group-3", "position": 1, "state": "AWAITING_CHECKS"}, {"number": 4, "head": "head-4", "position": 2, "state": "QUEUED"}]')`},
}

// The rest of a server with an App polls GitHub too, and what it stores would differ between two readings. So these reads have
// a database of their own, and their GitHub answers them alone.
func TestEachReadThatAsksGitHubAnswersAsThePreviousBuildWhileTheKeyFillIsPaused(t *testing.T) {
	t.Parallel()
	skipBesideThisSourcesOwnBuild(t)
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 1)
	storeRollout(t, builds.database, slices.Concat(rolloutRows, windowRows))
	from, to := strings.Repeat("a", 40), strings.Repeat("b", 40)
	storeCIVerification(t, builds.nats, cistore.State{Owner: "acme", Repo: "rollout", Number: "3", SHA: to, VerifiedRev: 7, VerifiedStream: 9})
	repository, window := "/api/v2/repositories/"+rolloutRepo, "/api/v1/merge-window/repos/"+rolloutRepo
	today := migrateRead[time.Time](t, builds.database, `select now()`).UTC().Format(time.DateOnly)
	verification := "?" + url.Values{"issue": {"ROLL-1"}, "owner": {"acme"}, "repo": {"rollout"}, "number": {"3"}, "sha": {to}}.Encode()
	requireOutsideReadsAnswerAsThePreviousBuild(t, builds, readWithGitHub, []outsideReads{{
		settings: startGitHubOfTheReads(t),
		caller:   sameHeader(asUser(dispatchTestLogin)),
		reads: []outsideRead{
			{"/api/v1/github/app-installation/{owner}/{repo}", "/api/v1/github/app-installation/" + rolloutRepo, `"installed":true`},
			{"/api/v2/repositories/{owner}/{repo}/app-installation", repository + "/app-installation", `"installed":true`},
			{"/api/v2/repositories/{owner}/{repo}/forward-merge", repository + "/forward-merge?" + url.Values{"base": {"main"}, "from": {from}, "to": {to}}.Encode(), `"read":true`},
			{"/api/v2/repositories/{owner}/{repo}/snippet", repository + "/snippet?" + url.Values{"blob": {to + "/README.md"}, "from": {"1"}, "to": {"2"}}.Encode(), "The second line."},
			{"/api/v2/merge-bot/shadow", "/api/v2/merge-bot/shadow?" + url.Values{"repo": {rolloutRepo}, "day": {today}}.Encode(), `"head-3"`},
			{"/api/v1/merge-window/repos/{owner}/{name}/tail", window + "/tail", `"head-4"`},
			{"/api/v1/ci-verification", "/api/v1/ci-verification" + verification, `"9"`},
			{"/api/v2/ci-verification", "/api/v2/ci-verification" + verification, `"9"`},
		},
	}})
}

// A server that lists a service account for one route refuses it on the others, so the two reads need a server each.
func TestEachReadOfAServiceAnswersAsThePreviousBuildWhileTheKeyFillIsPaused(t *testing.T) {
	t.Parallel()
	skipBesideThisSourcesOwnBuild(t)
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 1)
	storeRollout(t, builds.database, rolloutRows)
	const service, audience = "system:serviceaccount:cipher:cipherd", "dispatch"
	issuer := oidctest.New(t)
	claims := issuer.Claims(service, audience)
	claims["exp"] = time.Now().Add(15 * time.Minute).Unix()
	caller := sameHeader(http.Header{"Authorization": {"Bearer " + issuer.Mint(t, issuer.PublishKey(t, "signing-key"), claims)}})
	requireOutsideReadsAnswerAsThePreviousBuild(t, builds, readByAService, []outsideReads{
		{
			settings: map[string]string{"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": audience, "DISPATCH_PROJECT_REPOSITORY_READERS": service},
			caller:   caller,
			reads:    []outsideRead{{"/api/v2/access/projects/{key}/repositories", "/api/v2/access/projects/ROLL/repositories", rolloutRepo}},
		},
		{
			settings: map[string]string{"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": audience},
			caller:   caller,
			reads:    []outsideRead{{"/api/v2/covered-repositories", "/api/v2/covered-repositories", rolloutRepo}},
		},
	})
}

// A run's report is for the session that sent it, which proves itself with a token of the secrets broker.
func TestEachReadOfARunsReportAnswersAsThePreviousBuildWhileTheKeyFillIsPaused(t *testing.T) {
	t.Parallel()
	skipBesideThisSourcesOwnBuild(t)
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 1)
	storeRollout(t, builds.database, rolloutRows)
	const origin, token, report = "https://dispatch.example", "a-worker-of-the-run", "The step is done."
	broker, worker := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	broker.Says(token, ciphertoken.Introspection{
		Active: true, Person: dispatchTestLogin, Session: "rollout-one", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"ROLL"},
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: ciphertoken.ExchangeClientID, Thumbprint: worker.JKT(),
	})
	run := "/api/v2/issues/ROLL-1/runs/" + storedRun
	requireOutsideReadsAnswerAsThePreviousBuild(t, builds, readByTheWorker, []outsideReads{{
		settings: map[string]string{
			"DISPATCH_SERVER_URL": origin, "DISPATCH_AGENT_SECRETS_URL": broker.Server.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account", "dispatch-account-token\n"),
		},
		caller: func(target string) http.Header {
			signed := worker.Signed(t, http.MethodGet, origin+target, token)
			return http.Header{"Authorization": signed.Header.Values("Authorization"), "Dpop": signed.Header.Values("DPoP")}
		},
		reads: []outsideRead{
			{"/api/v2/issues/{key}/runs/{run}/report", run + "/report", report},
			{"/api/v2/issues/{key}/runs/{run}/reports/{receipt}", run + "/reports/" + storedReport, report},
		},
	}})
}

// requireOutsideReadsAnswerAsThePreviousBuild reads each group through a previous build with the group's settings, migrates
// without the key fill, and compares the answers of both builds there. The groups have to read each route that unreadRoutes
// leaves out for this reason.
func requireOutsideReadsAnswerAsThePreviousBuild(t *testing.T, builds *twoBuilds, reason string, groups []outsideReads) {
	t.Helper()
	var paths []string
	reads := make([][]versionRead, len(groups))
	for index, group := range groups {
		for _, read := range group.reads {
			paths = append(paths, versionedPath(read.route))
			reads[index] = append(reads[index], read.versionRead())
		}
	}
	for path, given := range unreadRoutes {
		if given == reason && !slices.Contains(paths, path) {
			t.Errorf("no read asks for %s, which the comparison of every read leaves out because %s", path, reason)
		}
	}

	manifests := make([]versionManifest, len(groups))
	for index, group := range groups {
		previous := builds.startPrevious(t, group.settings)
		awaitOutside(t, previous)
		manifests[index] = recordManifest(t, readWithoutClocks(t, previous, group.caller), reads[index])
		stopProcess(t, previous)
		for _, read := range group.reads {
			if answer := manifests[index].answers[read.versionRead().key()]; answer.status != http.StatusOK || !strings.Contains(string(answer.body), read.holds) {
				t.Errorf("GET %s: the %s answers %d %s, want 200 with %s", read.target, builds.previousName(), answer.status, abbreviatedBody(answer.body), read.holds)
			}
		}
	}

	keys := keysToCome(t, builds, "deploys.target_project_keys", "pull_request_heads.target_project_keys", "merge_bot_outcomes.target_project_keys", "workflow_run_reports.project_key")
	migrateWithoutFill(t, builds)
	for index, group := range groups {
		previous := builds.startPrevious(t, group.settings)
		awaitOutside(t, previous)
		requirePreviousBuildKeepsItsAnswers(t, builds, manifests[index], readEvery(reads[index], readWithoutClocks(t, previous, group.caller)))
		stopProcess(t, previous)

		current := builds.startCurrent(t, group.settings)
		awaitOutside(t, current)
		reading := readEvery(reads[index], readWithoutClocks(t, current, group.caller))
		requireRowsWithoutKeys(t, builds, keys)
		stopProcess(t, current)
		lines, additions := manifests[index].differences(reading, acrossBuilds)
		if len(lines) > 0 {
			t.Errorf("%d of %d reads differ from the %s:\n%s", len(lines), len(reads[index]), builds.previousName(), strings.Join(lines, "\n"))
		}
		for _, addition := range additions {
			t.Logf("%s: the previous build does not send this member, and the comparison does not compare it", addition)
		}
		changed := reads[index][len(reads[index])-1]
		if line, _ := manifests[index].withOneByteChanged(t, changed).difference(changed, reading, acrossBuilds); line == "" {
			t.Errorf("control: the comparison passes with one byte of the previous answer to %s changed", changed)
		}
	}
}

// awaitOutside waits for the bus and for the discovery of the issuer. A healthy server may still lack both, and then refuses
// the reads that need them.
func awaitOutside(t *testing.T, p *dispatchProcess) {
	t.Helper()
	testwait.Until(t, "the server to have its bus and, where it takes any, to verify service tokens", func() (healthBody, bool) {
		_, health := p.healthUnder(t, testwait.Context(t))
		return health, health.NATS != nil && *health.NATS && (health.ServiceTokens == nil || *health.ServiceTokens)
	})
}

func storeCIVerification(t *testing.T, natsURL string, head cistore.State) {
	t.Helper()
	t.Cleanup(makeCIStateBucket(t, natsURL).StopWatch)
	if _, err := ciStateBucket(t, natsURL).Put(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), []byte(jsonBody(t, head))); err != nil {
		t.Fatalf("store a CI head record: %v", err)
	}
}

func startGitHubOfTheReads(t *testing.T) map[string]string {
	t.Helper()
	const file = "The first line.\nThe second line.\n"
	path, commit := "/repos/"+rolloutRepo, strings.Repeat("b", 40)
	repository := map[string]any{"id": 7, "full_name": rolloutRepo}
	granted := map[string]string{"actions": "read", "checks": "read", "contents": "read", "pull_requests": "read"}
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Permissions map[string]string `json:"permissions"`
			Query       string            `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		status, answer := http.StatusOK, map[string]any{}
		switch {
		case r.URL.Path == path+"/installation":
			answer = map[string]any{"id": 1, "app_slug": "reads", "permissions": granted}
		case r.URL.Path == "/app/installations/1/access_tokens":
			if asked.Permissions == nil {
				asked.Permissions = granted
			}
			status = http.StatusCreated
			answer = map[string]any{
				"token": "ghs_reads", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": asked.Permissions,
				"repository_selection": "selected", "repositories": []any{repository},
			}
		case r.URL.Path == path:
			answer = repository
		case r.URL.Path == path+"/git/ref/heads/main":
			answer = map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": commit}}
		case r.URL.Path == path+"/actions/workflows/.github/workflows/ci.yaml/runs":
			answer = map[string]any{"total_count": 0, "workflow_runs": []any{}}
		case r.URL.Path == "/graphql" && strings.HasPrefix(asked.Query, "query GitHubSnippet"):
			blob := map[string]any{"byteSize": len(file), "isBinary": false, "isTruncated": false, "text": file}
			answer = map[string]any{"data": map[string]any{"repository": map[string]any{
				"databaseId": 7, "visibility": "PUBLIC", "c0": map[string]any{"oid": commit, "file": map[string]any{"object": blob}},
			}}}
		default:
			status, answer["message"] = http.StatusNotFound, "Not Found"
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(answer)
	}})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var asked conflicts.ForwardMergeRequest
		if r.URL.Path != "/v1/forward-merges" || json.NewDecoder(r.Body).Decode(&asked) != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		answer := conflicts.ForwardMergeResponse{}
		for _, pair := range asked.Pairs {
			answer.Answers = append(answer.Answers, conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{pair.To}})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(worker.Close)
	_, pemText := githubtest.Key(t)
	return map[string]string{
		"DISPATCH_APP_CLIENT_ID": "Iv1.reads", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": github,
		"DISPATCH_MERGE_WINDOW_REPOS": rolloutRepo, "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": rolloutRepo + "=2", "DISPATCH_MERGE_WINDOW_WORKER_URL": worker.URL,
	}
}
