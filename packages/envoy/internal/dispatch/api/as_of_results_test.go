package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pastResultsGitHub struct {
	t      *testing.T
	shut   atomic.Bool
	asked  atomic.Int64
	mu     sync.Mutex
	pulls  func(repo, sha string) string
	record *ciRecordRig
}

func (g *pastResultsGitHub) serve(mux *http.ServeMux) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		g.asked.Add(1)
		if g.shut.Load() {
			g.t.Errorf("GitHub was asked %s %s while the test held it shut", r.Method, r.URL.Path)
		}
		mux.ServeHTTP(w, r)
	}
}

func newPastResultsRig(t *testing.T) (*brokerTokenRig, *pastResultsGitHub) {
	t.Helper()
	pemText := fixtureAppPEM(t)
	github := &pastResultsGitHub{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		github.mu.Lock()
		answer := github.pulls
		github.mu.Unlock()
		if answer == nil {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, answer(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"behind"}`)
	})
	github.record = newCIRecordRig(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.serve(mux)}),
		ciRecord:      github.record,
	})
	return rig, github
}

const pastResultsChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"default_branch\"}\n" +
	"The default branch answers at the merged commit.\n" +
	":::\n"

// TestADeployAfterTheCutLeavesAResultAsItWas: the result of a check of production, read at a cut,
// keeps its recorded facts and names not_counted as left out, once a later deploy of another commit
// makes the present answer stop counting it.
func TestADeployAfterTheCutLeavesAResultAsItWas(t *testing.T) {
	t.Parallel()
	rig, _ := newPastResultsRig(t)
	issue := issueInRepository(t, rig.handler, "RPST", "acme/widgets", "Deployed again").Key
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md",
		":::check{#c when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe running program answers.\n:::\n")
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 101, headCommit, issue, "main", mergeCommit)
	postDeploy(t, rig.handler, deployBody("renderer", mergeCommit), http.StatusCreated)
	if response := recordResult(t, rig.handler, issue, resultBody("c", "pass", mergeCommit, map[string]any{"role": "tester", "observed": "It answered."})); response.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", response.Code, response.Body.String())
	}
	results := "/api/v1/issues/" + issue + "/results"
	read := func(target string) (displaymodel.CheckResult, []string) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		check := checkOf(t, decodeBody[issueResults](t, response), "c")
		if len(check.Results) != 1 {
			t.Fatalf("GET %s holds %d results of the check, want 1", target, len(check.Results))
		}
		return check.Results[0], strings.Split(response.Header().Get(contracts.DispatchAsOfAbsentHeader), ",")
	}
	was, _ := read(results)
	cut := settledResultsCut(t, rig.database, rig.served)
	postDeploy(t, rig.handler, deployBody("renderer", newHeadCommit), http.StatusCreated)
	now, _ := read(results)
	if was.NotCounted != "" || now.NotCounted == "" {
		t.Fatalf("not_counted is %q before the second deploy and %q after it, want it given only after: the fixture proves nothing", was.NotCounted, now.NotCounted)
	}
	then, leftOut := read(withAsOf(t, results, cut))
	if then.NotCounted != "" || !slices.Contains(leftOut, "/checks/*/results/*/not_counted") {
		t.Errorf("at the cut not_counted is %q with %v left out, want it empty and named", then.NotCounted, leftOut)
	}
	if then.ID != was.ID || then.Role != was.Role || then.Verdict != was.Verdict || then.CommitSHA != was.CommitSHA || then.Observed != was.Observed || !then.CreatedAt.Equal(was.CreatedAt) {
		t.Errorf("the result at the cut is %+v, want the facts recorded before it: %+v", then, was)
	}
}

func TestPastTimeResultsWriteNothingAndAskGitHubNothing(t *testing.T) {
	t.Parallel()
	rig, github := newPastResultsRig(t)
	handler, database, served := rig.handler, rig.database, rig.served
	issue := issueInRepository(t, handler, "RPST", "acme/widgets", "Results read at a cut")
	verification := ciCheckBlock("c2", `negative_control="Make the fixture fail." ci_check="runme"`) + "\n" + pastResultsChecks + "\n" + ciCheckBlock("c1", ciCheckKept) +
		"\n" + ciCheckBlock("c3", `negative_control="Make the fixture fail." ci_check="runme-no-role"`) +
		"\n" + ciCheckBlock("c4", `negative_control="Make the fixture fail." ci_check="runme-acceptance"`)
	uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	ordinaryIDs := map[string]string{}
	for _, result := range []struct{ check, commit string }{{"k1", newHeadCommit}, {"k2", mergeCommit}} {
		recorded := recordResult(t, handler, issue.Key, resultBody(result.check, "pass", result.commit, nil))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result of %s: status=%d body=%s", result.check, recorded.Code, recorded.Body.String())
		}
		ordinaryIDs[result.check] = decodeBody[recordedResult](t, recorded).Result.ID
	}
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	github.mu.Lock()
	github.pulls = openPullAt(91, issue.Key)
	github.mu.Unlock()
	deliverCIRuns(t, github.record, "acme/widgets", headCommit, []map[string]any{completedRun(81, ciCheckRun, "success")})
	deliverCIRuns(t, github.record, "acme/widgets", newHeadCommit, []map[string]any{completedRun(82, ciCheckRun, "success")})
	putPlanRecordOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
		"actor": daemonSessionOf("RPST"), "generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer"}}},
	})
	fallbackResp := recordResult(t, handler, issue.Key, resultBody("c2", "pass", headCommit, map[string]any{"role": "reviewer"}))
	if fallbackResp.Code != http.StatusCreated {
		t.Fatalf("record an absent-job reviewer result of c2: status=%d body=%s", fallbackResp.Code, fallbackResp.Body.String())
	}
	fallbackID := decodeBody[recordedResult](t, fallbackResp).Result.ID
	var storedAbsent bool
	var storedRole, storedRepo string
	if err := database.Pool.QueryRow(t.Context(), `
		select ci_absent, role, commit_repo from check_results where id = $1::uuid
	`, fallbackID).Scan(&storedAbsent, &storedRole, &storedRepo); err != nil || !storedAbsent || storedRole != "reviewer" || storedRepo != "acme/widgets" {
		t.Fatalf("stored absent-job result: ci_absent=%t role=%q repo=%q err=%v", storedAbsent, storedRole, storedRepo, err)
	}
	type resultOnlyRole struct{ id, role string }
	resultOnly := map[string]resultOnlyRole{}
	for _, row := range []struct{ check, role string }{{"c3", ""}, {"c4", workflowstore.RoleAcceptance}} {
		session := "ses-" + row.check
		if row.role != "" {
			holdRole(t, handler, issue.Key, row.role, session)
		}
		body := resultBody(row.check, "pass", headCommit, map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
		delete(body, "role")
		recorded := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", body)
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record the absent-job result of %s held by %q: status=%d body=%s", row.check, row.role, recorded.Code, recorded.Body.String())
		}
		id := decodeBody[recordedResult](t, recorded).Result.ID
		if err := database.Pool.QueryRow(t.Context(), `
			select ci_absent, role, commit_repo from check_results where id = $1::uuid
		`, id).Scan(&storedAbsent, &storedRole, &storedRepo); err != nil || !storedAbsent || storedRole != row.role || storedRepo != "acme/widgets" {
			t.Fatalf("stored absent-job result of %s: ci_absent=%t role=%q repo=%q err=%v, want the stored role %q",
				row.check, storedAbsent, storedRole, storedRepo, err, row.role)
		}
		resultOnly[row.check] = resultOnlyRole{id: id, role: row.role}
	}
	beforeCutLoaded, err := loadCheckResults(t.Context(), database.Pool, uploaded.Artifact.ID)
	if err != nil {
		t.Fatalf("load check results before the cut: %v", err)
	}
	if got := beforeCutLoaded["c2"]; len(got) != 1 || got[0].ID != fallbackID || got[0].NotCounted != "" {
		t.Fatalf("c2 before the cut: %+v, want one counted reviewer fallback %s", got, fallbackID)
	}
	for check, wanted := range resultOnly {
		if got := beforeCutLoaded[check]; len(got) != 1 || got[0].ID != wanted.id || got[0].NotCounted != notCIResultRole {
			t.Fatalf("%s before the cut: %+v, want %s refused by its stored role %q", check, got, wanted.id, notCIResultRole)
		}
	}
	c4Reviewer := recordResult(t, handler, issue.Key, resultBody("c4", "pass", headCommit, map[string]any{"role": "reviewer"}))
	if c4Reviewer.Code != http.StatusCreated {
		t.Fatalf("record the mixed-role reviewer result: status=%d body=%s", c4Reviewer.Code, c4Reviewer.Body.String())
	}
	c4ReviewerID := decodeBody[recordedResult](t, c4Reviewer).Result.ID
	c4IDs := []string{resultOnly["c4"].id, c4ReviewerID}
	holdRole(t, handler, issue.Key, workflowstore.RoleAcceptance, "ses-c4")
	for range 2 {
		recorded := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results",
			resultBody("c4", "pass", headCommit, map[string]any{"actor": map[string]any{"kind": "session", "id": "ses-c4"}}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a newer acceptance result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		resultOnly["c4"] = resultOnlyRole{id: decodeBody[recordedResult](t, recorded).Result.ID, role: workflowstore.RoleAcceptance}
		c4IDs = append(c4IDs, resultOnly["c4"].id)
	}
	slices.Reverse(c4IDs)
	edited := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		strings.NewReplacer(`ci_check="runme-no-role"`, `when="after_merge" subject="production" program="dispatch"`,
			`ci_check="runme-acceptance"`, `when="after_merge" subject="production" program="dispatch"`).Replace(verification))
	if edited.Artifact.ID != uploaded.Artifact.ID {
		t.Fatalf("the edit replaced verification %s with another artifact %s", uploaded.Artifact.ID, edited.Artifact.ID)
	}
	cut := settledResultsCut(t, database, served)
	putPlanRecordOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
		"actor": daemonSessionOf("RPST"), "generation": 2, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester", "reviewer"}}},
	})
	settleServed(t, served)
	caller := newBrokerCaller(t)
	const token = "past-results-cut"
	sayCutToken(t, rig, caller, token, cut)
	results := "/api/v1/issues/" + issue.Key + "/results"
	read := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	before := countStoredRows(t, database)
	beforeRows := storedRowContents(t, database)
	github.shut.Store(true)
	asked := github.asked.Load()

	pinned := read(withAsOf(t, results+"?at="+headCommit, cut))
	var refusal refusalAnswer
	_ = json.Unmarshal(pinned.Body.Bytes(), &refusal)
	if pinned.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, "at:") {
		t.Errorf("a read at the cut that names a commit: status=%d body=%s, want 400 %s naming at", pinned.Code, pinned.Body.String(), contracts.DispatchAsOfNotServed)
	}

	response := read(withAsOf(t, results, cut))
	if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the read at the cut: status=%d %s=%q body=%s", response.Code, contracts.DispatchAsOfHeader,
			response.Header().Get(contracts.DispatchAsOfHeader), response.Body.String())
	}
	const absent = "/checks/*/ci,/checks/*/compared_nothing,/checks/*/compared_with,/checks/*/pass_stands,/checks/*/repo," +
		"/checks/*/results/*/check_words_moved,/checks/*/results/*/commit_stands,/checks/*/results/*/currency,/checks/*/results/*/not_counted," +
		"/checks/*/sha256,/checks/*/version"
	if named := response.Header().Get(contracts.DispatchAsOfAbsentHeader); named != absent {
		t.Errorf("the read at the cut names %s %q, want %q", contracts.DispatchAsOfAbsentHeader, named, absent)
	}
	var answer struct {
		Checks []map[string]any `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the read at the cut: %v", err)
	}
	if len(answer.Checks) != 6 {
		t.Fatalf("the read at the cut holds %d checks, want k1, k2, c1, c2, c3 and c4: %s", len(answer.Checks), response.Body.String())
	}
	for _, check := range answer.Checks {
		for _, member := range []string{"compared_with", "compared_nothing", "pass_stands", "ci", "version", "sha256", "repo"} {
			if value, given := check[member]; given {
				t.Errorf("check %v gives %s %v at the cut, want it left out", check["block_id"], member, value)
			}
		}
		held, _ := check["results"].([]any)
		want := map[string]int{"c1": 0, "c4": 4}
		expected, special := want[fmt.Sprint(check["block_id"])]
		if !special {
			expected = 1
		}
		if len(held) != expected {
			t.Errorf("check %v holds the results %v at the cut, want %d: the read at the cut derives no result from CI's run", check["block_id"], held, expected)
		}
		for _, element := range held {
			result, _ := element.(map[string]any)
			for _, member := range []string{"commit_stands", "currency", "check_words_moved"} {
				if value, given := result[member]; given {
					t.Errorf("a result of check %v gives %s %v at the cut, want it left out", check["block_id"], member, value)
				}
			}
			if check["block_id"] == "c2" {
				if result["id"] != fallbackID || result["role"] != "reviewer" {
					t.Errorf("c2 result at the cut = %v, want id %s role reviewer", result, fallbackID)
				}
				if value, given := result["not_counted"]; given {
					t.Errorf("absent-job result of check c2 gives not_counted %v at the cut, want it left out (post-cut plan must not qualify past-time results)", value)
				}
			}
			if wanted, held := resultOnly[fmt.Sprint(check["block_id"])]; held && result["role"] != "reviewer" {
				if (check["block_id"] != "c4" && result["id"] != wanted.id) || result["role"] != wanted.role {
					t.Errorf("%v result at the cut = %v, want id %s role %q", check["block_id"], result, wanted.id, wanted.role)
				}
				if value, given := result["not_counted"]; !given || value != notCIResultRole {
					t.Errorf("absent-job result of check %v gives not_counted %v (present=%t), want stored-role refusal %q", check["block_id"], value, given, notCIResultRole)
				}
			}
		}
	}
	explicit := asOfAnswer{status: response.Code, header: response.Header().Clone(), body: response.Body.Bytes()}
	tokenResponse := rig.serve(caller.presenting(t, http.MethodGet, results, token, nil))
	if difference := cutTokenAnswerDifference(explicit, asOfAnswer{
		status: tokenResponse.Code, header: tokenResponse.Header(), body: tokenResponse.Body.Bytes(),
	}); difference != "" {
		t.Errorf("the broker-token results read differs from the explicit cut: %s", difference)
	}
	expectedResults := map[string][]string{
		"k1": {ordinaryIDs["k1"]}, "k2": {ordinaryIDs["k2"]}, "c1": {},
		"c2": {fallbackID}, "c3": {resultOnly["c3"].id}, "c4": c4IDs,
	}
	expectedRoles := map[string]string{
		ordinaryIDs["k1"]: "implementer", ordinaryIDs["k2"]: "implementer",
		fallbackID: "reviewer", resultOnly["c3"].id: "",
	}
	for _, id := range c4IDs {
		expectedRoles[id] = workflowstore.RoleAcceptance
	}
	expectedRoles[c4ReviewerID] = "reviewer"
	for _, query := range []string{"?check=c2", "?check=c3", "?check=c4", "?results=standing"} {
		target := results + query
		projected := read(withAsOf(t, target, cut))
		if projected.Code != http.StatusOK {
			t.Fatalf("the projected cut read %s: status=%d body=%s", query, projected.Code, projected.Body.String())
		}
		expected := maps.Clone(expectedResults)
		if block, filtered := strings.CutPrefix(query, "?check="); filtered {
			expected = map[string][]string{block: expectedResults[block]}
		} else {
			expected["c4"] = []string{resultOnly["c4"].id, c4ReviewerID}
		}
		answer := decodeBody[struct {
			Checks []struct {
				BlockID     string           `json:"block_id"`
				When        string           `json:"when"`
				Subject     string           `json:"subject"`
				Program     string           `json:"program"`
				CICheck     string           `json:"ci_check"`
				ResultCount *int             `json:"result_count"`
				Results     []map[string]any `json:"results"`
			} `json:"checks"`
		}](t, projected)
		if len(answer.Checks) != len(expected) {
			t.Fatalf("%s: response holds %d checks, want %d: %s", query, len(answer.Checks), len(expected), projected.Body.String())
		}
		seen := map[string]bool{}
		for _, check := range answer.Checks {
			wantIDs, held := expected[check.BlockID]
			if !held || seen[check.BlockID] {
				t.Fatalf("%s: unexpected or repeated check %s: %s", query, check.BlockID, projected.Body.String())
			}
			seen[check.BlockID] = true
			if check.BlockID == "c3" || check.BlockID == "c4" {
				if check.When != "after_merge" || check.Subject != "production" || check.Program != "dispatch" || check.CICheck != "" {
					t.Errorf("%s: edited check %s is not a live production check at the cut: %+v", query, check.BlockID, check)
				}
			}
			var gotIDs []string
			for _, result := range check.Results {
				id, _ := result["id"].(string)
				gotIDs = append(gotIDs, id)
				wantRole, known := expectedRoles[id]
				if !known || result["role"] != wantRole {
					t.Errorf("%s: result %s role %v (known=%t), want %q", query, id, result["role"], known, wantRole)
				}
				refusal, present := result["not_counted"]
				if _, roleOnly := resultOnly[check.BlockID]; roleOnly && wantRole != "reviewer" {
					if !present || refusal != notCIResultRole {
						t.Errorf("%s: stored-role result %s lost its refusal: %v", query, id, result)
					}
				} else if wantRole == "reviewer" && present {
					t.Errorf("%s: reviewer result %s gives not_counted %v, want the member omitted", query, id, refusal)
				}
			}
			if !slices.Equal(gotIDs, wantIDs) {
				t.Errorf("%s: check %s result IDs %v, want %v", query, check.BlockID, gotIDs, wantIDs)
			}
			if query == "?results=standing" && check.BlockID == "c4" && (check.ResultCount == nil || *check.ResultCount != 4) {
				t.Errorf("standing must report the four mixed-role results before compaction: %+v", check)
			}
		}
		omitted := strings.Split(projected.Header().Get(contracts.DispatchAsOfAbsentHeader), ",")
		if got, want := slices.Contains(omitted, "/checks/*/results/*/not_counted"), query != "?check=c3"; got != want {
			t.Errorf("%s: not_counted omission pointer present=%t, want %t: %v", query, got, want, omitted)
		}
		projectedToken := rig.serve(caller.presenting(t, http.MethodGet, target, token, nil))
		if difference := cutTokenAnswerDifference(asOfAnswer{
			status: projected.Code, header: projected.Header(), body: projected.Body.Bytes(),
		}, asOfAnswer{
			status: projectedToken.Code, header: projectedToken.Header(), body: projectedToken.Body.Bytes(),
		}); difference != "" {
			t.Errorf("%s: broker-token projected cut differs: %s", query, difference)
		}
	}
	if rows := storedRowContents(t, database); rows != beforeRows {
		t.Errorf("the read at the cut changed the stored rows of pull_request_heads, branch_commits or events:\nbefore:\n%s\nafter:\n%s", beforeRows, rows)
	}
	if stored := countStoredRows(t, database); stored != before {
		t.Errorf("the read at the cut moved the stored rows from %+v to %+v, want none moved", before, stored)
	}
	if more := github.asked.Load() - asked; more != 0 {
		t.Errorf("the read at the cut asked GitHub %d times, want none", more)
	}

	github.shut.Store(false)
	present := read(results)
	if present.Code != http.StatusOK {
		t.Fatalf("the present read: status=%d body=%s", present.Code, present.Body.String())
	}
	presentC2 := checkOf(t, decodeBody[issueResults](t, present), "c2")
	if len(presentC2.Results) != 1 || presentC2.Results[0].ID != fallbackID || presentC2.Results[0].NotCounted != reviewerHasTester {
		t.Errorf("present read of c2 after generation-2 tester plan: %+v, want %s with not_counted %q", presentC2.Results, fallbackID, reviewerHasTester)
	}
	stored := countStoredRows(t, database)
	if github.asked.Load() == asked || stored.heads <= before.heads || stored.branches <= before.branches || stored.events <= before.events {
		t.Errorf("the present read asked GitHub %d times and moved the stored rows from %+v to %+v, want GitHub asked and a head, a branch answer and an event stored",
			github.asked.Load()-asked, before, stored)
	}
	github.shut.Store(true)
	fallback := beforeCutLoaded["c2"][0]
	fallbackCheck := displaymodel.CheckBlock{ArtifactID: uploaded.Artifact.ID, BlockID: "c2", Version: fallback.CheckVersion, SHA256: fallback.CheckSHA256}
	if err := markCISupersession(t.Context(), database.Pool, &fallbackCheck, "acme/widgets", headCommit,
		ciSupersedingRun{id: 83, outcome: ciSupersededFailure}); err != nil {
		t.Fatalf("mark the recorded fallback superseded after the cut: %v", err)
	}
	var superseded int16
	var supersedingRun int64
	if err := database.Pool.QueryRow(t.Context(), `
		select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid
	`, fallbackID).Scan(&superseded, &supersedingRun); err != nil || superseded != int16(ciSupersededFailure) || supersedingRun != 83 {
		t.Fatalf("stored supersession: outcome=%d run=%d err=%v, want failure from run 83", superseded, supersedingRun, err)
	}
	afterSupersession := read(withAsOf(t, results, cut))
	if afterSupersession.Code != http.StatusOK || afterSupersession.Body.String() != response.Body.String() ||
		afterSupersession.Header().Get(contracts.DispatchAsOfAbsentHeader) != response.Header().Get(contracts.DispatchAsOfAbsentHeader) {
		t.Errorf("post-cut supersession changed the cut answer: status=%d body=%s, want status=%d body=%s",
			afterSupersession.Code, afterSupersession.Body.String(), response.Code, response.Body.String())
	}
	tokenAfterSupersession := rig.serve(caller.presenting(t, http.MethodGet, results, token, nil))
	if difference := cutTokenAnswerDifference(explicit, asOfAnswer{
		status: tokenAfterSupersession.Code, header: tokenAfterSupersession.Header(), body: tokenAfterSupersession.Body.Bytes(),
	}); difference != "" {
		t.Errorf("post-cut supersession changed the broker-token cut answer: %s", difference)
	}

}

// A result of a check whose CI job did not run counts by the step its session worked, which the
// issue's plan and role holders give. Both change after the cut: another session takes the role, so
// the present read says why the result does not count today. The read at the cut gives the result as
// it was recorded and names not_counted as left out.
func TestAPastTimeResultGivesNoReasonOfTodaysPlanAndHolders(t *testing.T) {
	t.Parallel()
	rig, github := newPastResultsRig(t)
	handler, database := rig.handler, rig.database
	const role, session = "checker", "ses-checker"
	issue := issueInRepository(t, handler, "RPSC", "acme/widgets", "A role changes hands").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		ciCheckBlock("c", `negative_control="Make the fixture fail." ci_check="runme"`))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue)
	github.mu.Lock()
	github.pulls = openPullAt(91, issue)
	github.mu.Unlock()
	deliverCIRuns(t, github.record, "acme/widgets", headCommit, []map[string]any{completedRun(81, ciCheckRun, "success")})
	daemon, agent := daemonSessionOf("RPSC"), claimTokenOf(issue, role)
	plan := func(generation int, steps ...string) {
		putPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
			"actor": daemon, "generation": generation, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": steps}},
		})
	}
	plan(1, "implementer", role, "reviewer")
	putStepOK(t, handler, issue, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "task": "default", "step": 2, "kind": "step",
		"role": role, "type": "testing", "agent": agent, "started_at": stepStart,
	})
	publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{{Role: role, Session: session, Claim: agent, WorksStep: true}})
	body := resultBody("c", "pass", headCommit, map[string]any{"actor": map[string]string{"kind": "session", "id": session}})
	delete(body, "role")
	recorded := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the checker's result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	id := decodeBody[recordedResult](t, recorded).Result.ID
	read := func(when, target, refusal string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the read %s: status=%d body=%s", when, response.Code, response.Body.String())
		}
		held := checkOf(t, decodeBody[issueResults](t, response), "c").Results
		if len(held) != 1 || held[0].ID != id || held[0].Role != role || held[0].Verdict != "pass" || held[0].NotCounted != refusal {
			t.Errorf("the read %s gives %+v, want the checker's pass %s with not_counted %q", when, held, id, refusal)
		}
		return response
	}
	target := "/api/v1/issues/" + issue + "/results"
	read("before the change", target, "")
	cut := settledResultsCut(t, database, rig.served)
	publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{{Role: role, Session: "ses-other", Claim: agent, WorksStep: true}})
	read("once another session holds the role", target, notCIResultRole)
	plan(2, "implementer", "tester", "reviewer")
	read("once the plan changed too", target, notCIResultRole)
	response := read("at the cut", withAsOf(t, target, cut), "")
	if absent := strings.Split(response.Header().Get(contracts.DispatchAsOfAbsentHeader), ","); !slices.Contains(absent, "/checks/*/results/*/not_counted") {
		t.Errorf("the read at the cut leaves out %v, want not_counted named", absent)
	}
}

// Which result of a check stands can rest on what is current: the issue's plan, for a check whose CI
// job did not run, the deploy, for a check of the running program, or the head a check before the
// merge must pass at. In each row the older result stands and a newer one hides it from a reader who
// takes the newest, so the present's standing read keeps both. A read at a cut reads none of the
// three, so it keeps both too, and where one of them gives the present its reason not to count a
// result, it names not_counted as left out.
func TestAStandingReadAtACutKeepsEachVerdictThatMayStand(t *testing.T) {
	t.Parallel()
	rig, github := newPastResultsRig(t)
	handler, database := rig.handler, rig.database
	type recording struct{ role, verdict, commit string }
	keepsBoth := func(t *testing.T, issue, refusal string, older, newer recording) {
		t.Helper()
		var want []string
		for _, result := range []recording{older, newer} {
			response := recordResult(t, handler, issue, resultBody("c", result.verdict, result.commit, map[string]any{"role": result.role}))
			if response.Code != http.StatusCreated {
				t.Fatalf("record the %s's result at %s: status=%d body=%s", result.role, result.commit, response.Code, response.Body.String())
			}
			want = append([]string{decodeBody[recordedResult](t, response).Result.ID}, want...)
		}
		standing := func(when, target string) (check displaymodel.CheckBlock, leftOut []string) {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("the standing read %s: status=%d body=%s", when, response.Code, response.Body.String())
			}
			leftOut = strings.Split(response.Header().Get(contracts.DispatchAsOfAbsentHeader), ",")
			check = checkOf(t, decodeBody[issueResults](t, response), "c")
			var held []string
			for _, result := range check.Results {
				held = append(held, result.ID)
			}
			if !slices.Equal(held, want) {
				t.Fatalf("the standing read %s holds the results %v, want the newer and the older, %v", when, held, want)
			}
			return check, leftOut
		}
		target := "/api/v1/issues/" + issue + "/results?results=standing"
		present, _ := standing("of the present", target)
		if present.Results[0].NotCounted != refusal || present.Results[1].NotCounted != "" {
			t.Fatalf("the present counts the newer result as %q and the older as %q, want %q and a result that counts",
				present.Results[0].NotCounted, present.Results[1].NotCounted, refusal)
		}
		then, leftOut := standing("at the cut", withAsOf(t, target, settledResultsCut(t, database, rig.served)))
		if then.Results[0].NotCounted != "" || then.Results[1].NotCounted != "" {
			t.Errorf("the read at the cut counts the newer result as %q and the older as %q, want no reason of the present",
				then.Results[0].NotCounted, then.Results[1].NotCounted)
		}
		if refusal != "" && !slices.Contains(leftOut, "/checks/*/results/*/not_counted") {
			t.Errorf("the read at the cut leaves out %v, want not_counted named", leftOut)
		}
	}

	t.Run("a check whose CI job did not run", func(t *testing.T) {
		issue := issueInRepository(t, handler, "RPSV", "acme/widgets", "The plan has a tester").Key
		uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
			ciCheckBlock("c", `negative_control="Make the fixture fail." ci_check="runme"`))
		writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue)
		github.mu.Lock()
		github.pulls = openPullAt(91, issue)
		github.mu.Unlock()
		deliverCIRuns(t, github.record, "acme/widgets", headCommit, []map[string]any{completedRun(81, ciCheckRun, "success")})
		putPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
			"actor": daemonSessionOf("RPSV"), "generation": 1, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester", "reviewer"}}},
		})
		keepsBoth(t, issue, reviewerHasTester, recording{"tester", "pass", headCommit}, recording{"reviewer", "pass", headCommit})
	})
	t.Run("a check of the running program", func(t *testing.T) {
		issue := issueInRepository(t, handler, "RPSL", "acme/widgets", "The program is deployed").Key
		uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
			":::check{#c when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe running program answers.\n:::\n")
		writeKnownMergeOnBase(t, database, "acme/widgets", 101, headCommit, issue, "main", mergeCommit)
		postDeploy(t, handler, deployBody("renderer", mergeCommit), http.StatusCreated)
		keepsBoth(t, issue, "it names a commit that the current deploy of the program this check reads does not run",
			recording{"tester", "pass", mergeCommit}, recording{"tester", "pass", newHeadCommit})
	})
	t.Run("a check before the merge", func(t *testing.T) {
		issue := issueInRepository(t, handler, "RPSH", "acme/widgets", "The pull request has a head").Key
		uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
			":::check{#c surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\nThe server records a result against a check.\n:::\n")
		writeHead(t, database, "acme/widgets", 8, newHeadCommit, "open", issue)
		github.mu.Lock()
		github.pulls = nil
		github.mu.Unlock()
		keepsBoth(t, issue, "", recording{"tester", "pass", newHeadCommit}, recording{"tester", "fail", mergeCommit})
	})
}

func TestARespelledChecksWordsAreLeftOutAtACut(t *testing.T) {
	t.Parallel()
	handler, database, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := issueInRepository(t, handler, "RSPC", "acme/widgets", "Respelled at a cut")
	owner := "/api/v1/issues/" + issue.Key
	uploaded := uploadDocument(t, handler, owner, "verification.md", respelledCheck)
	writeHead(t, database, "acme/widgets", 65, headCommit, "open", issue.Key)
	respellVerification(t, database, uploaded.Artifact.ID, uploaded.Version.Number)
	record := func(what string) displaymodel.CheckResult {
		t.Helper()
		recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a pass of k1 %s: status=%d body=%s", what, recorded.Code, recorded.Body.String())
		}
		return decodeBody[recordedResult](t, recorded).Result
	}
	earlier := record("against the other renderer's spelling")
	uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(respelledCheck, "A sibling check nobody reworded.", "A sibling check, reworded.", 1))
	later := record("against this build's spelling")
	if earlier.CheckVersion != uploaded.Version.Number || later.CheckVersion != uploaded.Version.Number ||
		earlier.CheckSHA256 != refs.BlockTextSum(respelledCheckBlock) || later.CheckSHA256 == earlier.CheckSHA256 {
		t.Fatalf("the passes recorded version %d digest %s and version %d digest %s, want version %d for both, the first under the digest of %q and the second under another",
			earlier.CheckVersion, earlier.CheckSHA256, later.CheckVersion, later.CheckSHA256, uploaded.Version.Number, respelledCheckBlock)
	}

	results := owner + "/results"
	wordsMoved := func(t *testing.T, read issueResults) map[string]string {
		t.Helper()
		moved := map[string]string{}
		for _, result := range checkOf(t, read, "k1").Results {
			moved[result.ID] = "absent"
			if result.CheckWordsMoved != nil {
				moved[result.ID] = strconv.FormatBool(*result.CheckWordsMoved)
			}
		}
		return moved
	}
	both := func(moved string) map[string]string {
		return map[string]string{earlier.ID: moved, later.ID: moved}
	}
	takeCut := func() asof.Cut { return settledResultsCut(t, database, served) }
	requireLeftOut := func(t *testing.T, when string, cut asof.Cut) {
		t.Helper()
		checks, absent := readChecksAtTheCut(t, handler, results, cut)
		k1 := checks["k1"]
		passes := map[string]bool{}
		for _, result := range k1.results {
			id, _ := result["id"].(string)
			passes[id] = true
		}
		if !maps.Equal(passes, map[string]bool{earlier.ID: true, later.ID: true}) {
			t.Fatalf("%s, the read at the cut holds no check k1 with both passes: %v", when, checks)
		}
		requireTheDigestLeftOut(t, when, k1, absent)
	}

	if then := wordsMoved(t, readResults(t, handler, issue.Key)); !maps.Equal(then, both("false")) {
		t.Fatalf("the present read after the respelling answers check_words_moved %v, want false for both passes", then)
	}
	respelled := takeCut()
	requireLeftOut(t, "at a cut after the respelling", respelled)

	uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(respelledCheck, respelledCheckParagraph, "The server records a result against a check, reworded.", 1))
	if now := wordsMoved(t, readResults(t, handler, issue.Key)); !maps.Equal(now, both("true")) {
		t.Fatalf("the present read after the rewording answers check_words_moved %v, want true for both passes", now)
	}
	reworded := takeCut()
	requireLeftOut(t, "at a cut after the rewording", reworded)
	requireLeftOut(t, "at the cut after the respelling, read after the rewording", respelled)
}

func TestAChecksDigestThatAReindexChangedInPlaceIsLeftOutAtACut(t *testing.T) {
	t.Parallel()
	handler, database, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := issueInRepository(t, handler, "RIDX", "acme/widgets", "Re-indexed in place")
	owner := "/api/v1/issues/" + issue.Key
	uploaded := uploadDocument(t, handler, owner, "verification.md", respelledCheck)
	document, number := uploaded.Artifact.ID, uploaded.Version.Number
	writeHead(t, database, "acme/widgets", 65, headCommit, "open", issue.Key)
	respellVerification(t, database, document, number)
	recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a pass of k1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	pass := decodeBody[recordedResult](t, recorded).Result
	then := readResults(t, handler, issue.Key)
	k1, k3 := checkOf(t, then, "k1"), checkOf(t, then, "k3")
	if k1.Version != number || k1.SHA256 != refs.BlockTextSum(respelledCheckBlock) || pass.CheckSHA256 != k1.SHA256 {
		t.Fatalf("before the cut check k1 reads version %d and sha256 %s and its pass sha256 %s, want version %d and the digest of %q",
			k1.Version, k1.SHA256, pass.CheckSHA256, number, respelledCheckBlock)
	}
	cut := settledResultsCut(t, database, served)

	requireLeftOut := func(t *testing.T, when string) {
		t.Helper()
		checks, absent := readChecksAtTheCut(t, handler, owner+"/results", cut)
		if _, held := checks["k3"]; !held || len(checks["k1"].results) != 1 {
			t.Fatalf("%s, the read at the cut holds no check k3, or no check k1 with the one pass recorded before the cut: %v", when, checks)
		}
		requireTheDigestLeftOut(t, when, checks["k1"], absent)
		requireTheDigestLeftOut(t, when, checks["k3"], absent)
	}

	requireLeftOut(t, "before the re-index")

	if _, err := database.Pool.Exec(t.Context(), `update document_block_versions set version = null where artifact_id = $1`, document); err != nil {
		t.Fatalf("owe the document its block index: %v", err)
	}
	requireLeftOut(t, "while the document is owed its block index")

	reconcileBlockIndexPass(t, served.deps)
	requireIndexedAt(t, database, document, number)
	if latest := latestVersion(t, database, document).Number; latest != number {
		t.Fatalf("the re-index wrote version %d, want none past version %d", latest, number)
	}
	var kept string
	if err := database.Pool.QueryRow(t.Context(), `
		select text from document_block_texts where artifact_id = $1 and block_id = 'k1' and version = $2
	`, document, number).Scan(&kept); err != nil || kept != respelledCheckBlock {
		t.Fatalf("after the re-index the text recorded of check k1 at version %d is %q (%v), want the other renderer's %q kept",
			number, kept, err, respelledCheckBlock)
	}
	reindexed := readResults(t, handler, issue.Key)
	if now := checkOf(t, reindexed, "k1"); now.Version != number || now.SHA256 == k1.SHA256 {
		t.Fatalf("after the re-index the present read gives check k1 version %d and sha256 %s, want version %d under a sha256 other than %s",
			now.Version, now.SHA256, number, k1.SHA256)
	}
	if now := checkOf(t, reindexed, "k3"); now.SHA256 != k3.SHA256 {
		t.Fatalf("after the re-index the present read gives check k3 sha256 %s, want %s, which the re-index left alone", now.SHA256, k3.SHA256)
	}

	requireLeftOut(t, "after the re-index")

	later := uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(respelledCheck, "A sibling check nobody reworded.", "A sibling check, reworded.", 1))
	requireIndexedAt(t, database, document, later.Version.Number)
	if now := checkOf(t, readResults(t, handler, issue.Key), "k1"); now.Version != number || now.SHA256 == k1.SHA256 {
		t.Fatalf("after the later version the present read gives check k1 version %d and sha256 %s, want version %d under a sha256 other than %s",
			now.Version, now.SHA256, number, k1.SHA256)
	}
	requireLeftOut(t, "once the block index holds a later version")
}

const indexedAfterTheCutBlockBound = 20

func TestAVersionFirstIndexedAfterTheCutGivesNoCheckDigestAtTheCut(t *testing.T) {
	t.Parallel()
	options := resultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.deferBlockIndexBlocks = indexedAfterTheCutBlockBound
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "RLTX", "acme/widgets", "Indexed after the cut")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", pastResultsChecks).Artifact.ID
	writeHead(t, database, "acme/widgets", 65, headCommit, "open", issue.Key)
	recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a pass of k1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	pass := decodeBody[recordedResult](t, recorded).Result

	reworded := strings.Replace(pastResultsChecks, "The server records a result against a check.",
		"The server records a result against a check, reworded.", 1)
	number := uploadDocument(t, handler, owner, "verification.md",
		reworded+"\n"+strings.Repeat("- x\n", indexedAfterTheCutBlockBound)).Version.Number
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("the write of version %d indexed its blocks at version %d, want them owed to the reconciliation", number, *indexed)
	}
	cut := settledResultsCut(t, database, served)

	requireLeftOut := func(t *testing.T, when string) {
		t.Helper()
		checks, absent := readChecksAtTheCut(t, handler, owner+"/results", cut)
		if _, held := checks["k2"]; !held || len(checks["k1"].results) != 1 {
			t.Fatalf("%s, the read at the cut holds no check k2, or no check k1 with the one pass recorded before the cut: %v", when, checks)
		}
		for _, id := range []string{"k1", "k2"} {
			requireTheDigestLeftOut(t, when, checks[id], absent)
		}
	}
	requireLeftOut(t, fmt.Sprintf("while version %d is owed its block index", number))

	reconcileBlockIndexPass(t, served.deps)
	requireIndexedAt(t, database, document, number)
	if now := checkOf(t, readResults(t, handler, issue.Key), "k1"); now.Version != number || now.SHA256 == pass.CheckSHA256 {
		t.Fatalf("after the reconciliation the present read gives check k1 version %d and sha256 %s, want version %d under a sha256 other than its pass's %s",
			now.Version, now.SHA256, number, pass.CheckSHA256)
	}
	requireLeftOut(t, fmt.Sprintf("after the reconciliation indexed version %d", number))
}

func TestPastTimeResultsUseVerificationApprovedAtTheCut(t *testing.T) {
	t.Parallel()
	const (
		project = "RAPV"
		v1Words = "The command exits successfully."
		v2Words = "The command exits successfully and prints a receipt."
		added   = "The receipt identifies the command."
	)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, project, "Results at the approval cut", "A spec\n")
	publishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", checkStatesBlock("k1", ciCheckOrdinary, v1Words)).Artifact.ID
	approveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
	approveVersion(t, handler, document, "alice", 1)
	record := func(verdict, commit string) string {
		t.Helper()
		response := recordResult(t, handler, issue.Key, resultBody("k1", verdict, commit, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s for k1: status=%d body=%s", verdict, response.Code, response.Body.String())
		}
		return decodeBody[recordedResult](t, response).Result.ID
	}
	pass := record("pass", headCommit)
	firstApproval := settledResultsCut(t, database, served)

	uploadDocument(t, handler, owner, "verification.md", checkStatesBlock("k1", ciCheckOrdinary, v2Words)+"\n"+
		checkStatesBlock("k2", ciCheckOrdinary, added))
	draft := settledResultsCut(t, database, served)
	approveVersion(t, handler, document, "alice", 2)
	fail := record("fail", newHeadCommit)
	secondApproval := settledResultsCut(t, database, served)

	publishGatedSteps(t, handler, project, []string{})
	for _, stage := range []struct {
		name      string
		cut       asof.Cut
		checks    map[string]string
		resultIDs map[string]bool
	}{
		{"before drafting v2", firstApproval, map[string]string{"k1": v1Words}, map[string]bool{pass: true}},
		{"after drafting v2 before approving it", draft, map[string]string{"k1": v1Words}, map[string]bool{pass: true}},
		{"after approving v2", secondApproval, map[string]string{"k1": v2Words, "k2": added}, map[string]bool{pass: true, fail: true}},
	} {
		t.Run(stage.name, func(t *testing.T) {
			checks, absent := readChecksAtTheCut(t, handler, owner+"/results", stage.cut)
			words := make(map[string]string, len(checks))
			for id, check := range checks {
				words[id], _ = check.members["text"].(string)
				requireTheDigestLeftOut(t, stage.name, check, absent)
			}
			if !maps.Equal(words, stage.checks) {
				t.Errorf("checks at the cut = %v, want %v", words, stage.checks)
			}
			k1 := checks["k1"]
			resultIDs := make(map[string]bool, len(k1.results))
			for _, result := range k1.results {
				id, _ := result["id"].(string)
				resultIDs[id] = true
			}
			if len(k1.results) != len(stage.resultIDs) || !maps.Equal(resultIDs, stage.resultIDs) {
				t.Errorf("k1 results at the cut = %v, want IDs %v", resultIDs, stage.resultIDs)
			}
		})
	}
}

type checkReadAtTheCut struct {
	place   string
	members map[string]any
	results []map[string]any
}

func readChecksAtTheCut(t *testing.T, handler http.Handler, results string, cut asof.Cut) (map[string]checkReadAtTheCut, string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, results, cut), nil, "alice")
	if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the read at the cut %s: status=%d %s=%q body=%s", cut, response.Code, contracts.DispatchAsOfHeader,
			response.Header().Get(contracts.DispatchAsOfHeader), response.Body.String())
	}
	var answer struct {
		Checks []map[string]any `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the read at the cut %s: %v", cut, err)
	}
	checks := map[string]checkReadAtTheCut{}
	for index, members := range answer.Checks {
		check := checkReadAtTheCut{place: "/checks/" + strconv.Itoa(index), members: members}
		held, _ := members["results"].([]any)
		for _, element := range held {
			result, _ := element.(map[string]any)
			check.results = append(check.results, result)
		}
		id, _ := members["block_id"].(string)
		checks[id] = check
	}
	return checks, response.Header().Get(contracts.DispatchAsOfAbsentHeader)
}

func requireTheDigestLeftOut(t *testing.T, when string, check checkReadAtTheCut, absent string) {
	t.Helper()
	if check.place == "" {
		t.Errorf("%s, the read at the cut holds no such check", when)
		return
	}
	id := check.members["block_id"]
	if version, given := check.members["version"]; given {
		t.Errorf("%s, check %v reads version %v at the cut, want it left out", when, id, version)
	}
	if sha256, given := check.members["sha256"]; given {
		t.Errorf("%s, check %v reads sha256 %v at the cut, want it left out", when, id, sha256)
	}
	places := []string{check.place + "/version", check.place + "/sha256"}
	for number, result := range check.results {
		if moved, given := result["check_words_moved"]; given {
			t.Errorf("%s, result %d of check %v reads check_words_moved %v at the cut, want it left out with the version and the digest it compares",
				when, number, id, moved)
		}
		places = append(places, check.place+"/results/"+strconv.Itoa(number)+"/check_words_moved")
	}
	named := absentPointers(absent)
	for _, place := range places {
		if !namedAbsent(named, place) {
			t.Errorf("%s, %s %q does not name %s", when, contracts.DispatchAsOfAbsentHeader, absent, place)
		}
	}
}

func settlePendingDocuments(t *testing.T, database *store.Store, served *server) {
	t.Helper()
	documents := routedDocuments(t, served)
	owed := pendingSettlementIDs(t, database)
	for _, id := range owed {
		documents.SettleNow(id)
	}
	if len(owed) == 0 {
		return
	}
	testwait.Until(t, "pending document settlements to commit (artifact ids still owed)", func() ([]string, bool) {
		remaining := pendingSettlementIDs(t, database)
		return remaining, len(remaining) == 0
	})
}

func pendingSettlementIDs(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select artifact_id::text from doc_settlements_pending order by artifact_id`)
	if err != nil {
		t.Fatalf("read pending document settlements: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect pending document settlements: %v", err)
	}
	return ids
}

func settledResultsCut(t *testing.T, database *store.Store, served *server) asof.Cut {
	t.Helper()
	settlePendingDocuments(t, database, served)
	settleServed(t, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	return cut
}

func storedRowContents(t *testing.T, database *store.Store) string {
	t.Helper()
	var contents string
	if err := database.Pool.QueryRow(t.Context(), `select concat_ws(E'\n--\n',
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from pull_request_heads r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from branch_commits r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from events r))`).Scan(&contents); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return contents
}
