package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func newPastResultsRig(t *testing.T) (http.Handler, *pastResultsGitHub, *server) {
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
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.serve(mux)}),
		ciRecord:      github.record,
	})
	return handler, github, served
}

const pastResultsChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"default_branch\"}\n" +
	"The default branch answers at the merged commit.\n" +
	":::\n"

func TestPastTimeResultsWriteNothingAndAskGitHubNothing(t *testing.T) {
	t.Parallel()
	handler, github, served := newPastResultsRig(t)
	database := served.deps.Store
	issue := issueInRepository(t, handler, "RPST", "acme/widgets", "Results read at a cut")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", pastResultsChecks+"\n"+ciCheckBlock("c1", ciCheckKept))
	for _, result := range []struct{ check, commit string }{{"k1", newHeadCommit}, {"k2", mergeCommit}} {
		if recorded := recordResult(t, handler, issue.Key, resultBody(result.check, "pass", result.commit, nil)); recorded.Code != http.StatusCreated {
			t.Fatalf("record a result of %s: status=%d body=%s", result.check, recorded.Code, recorded.Body.String())
		}
	}
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	github.mu.Lock()
	github.pulls = openPullAt(91, issue.Key)
	github.mu.Unlock()
	deliverCIRuns(t, github.record, "acme/widgets", headCommit, []map[string]any{completedRun(81, ciCheckRun, "success")})
	deliverCIRuns(t, github.record, "acme/widgets", newHeadCommit, []map[string]any{completedRun(82, ciCheckRun, "success")})
	cut := settledResultsCut(t, database, served)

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
		"/checks/*/results/*/check_words_moved,/checks/*/results/*/commit_stands,/checks/*/results/*/currency," +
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
	if len(answer.Checks) != 3 {
		t.Fatalf("the read at the cut holds %d checks, want k1, k2 and c1: %s", len(answer.Checks), response.Body.String())
	}
	for _, check := range answer.Checks {
		for _, member := range []string{"compared_with", "compared_nothing", "pass_stands", "ci", "version", "sha256", "repo"} {
			if value, given := check[member]; given {
				t.Errorf("check %v gives %s %v at the cut, want it left out", check["block_id"], member, value)
			}
		}
		held, _ := check["results"].([]any)
		if want := map[bool]int{true: 0, false: 1}[check["block_id"] == "c1"]; len(held) != want {
			t.Errorf("check %v holds the results %v at the cut, want %d: the read at the cut derives no result from CI's run", check["block_id"], held, want)
		}
		for _, element := range held {
			result, _ := element.(map[string]any)
			for _, member := range []string{"commit_stands", "currency", "check_words_moved"} {
				if value, given := result[member]; given {
					t.Errorf("a result of check %v gives %s %v at the cut, want it left out", check["block_id"], member, value)
				}
			}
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
	if present := read(results); present.Code != http.StatusOK {
		t.Fatalf("the present read: status=%d body=%s", present.Code, present.Body.String())
	}
	stored := countStoredRows(t, database)
	if github.asked.Load() == asked || stored.heads <= before.heads || stored.branches <= before.branches || stored.events <= before.events {
		t.Errorf("the present read asked GitHub %d times and moved the stored rows from %+v to %+v, want GitHub asked and a head, a branch answer and an event stored",
			github.asked.Load()-asked, before, stored)
	}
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
	projected := checkOf(t, readResults(t, handler, issue.Key), "k1").SHA256
	const otherCheck = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" when=\"before_merge\"}\n" + respelledCheckParagraph + "\n:::"
	stored := refs.BlockTextSum(otherCheck)
	if projected == "" || projected == stored {
		t.Fatalf("the original projection digest %s must differ from the other renderer's %s", projected, stored)
	}
	written := versionText(t, database, document, number)
	// Only k1 changes spelling in this fixture. Preserve k3's exact bytes from the
	// actual upload, including how the renderer terminates the last directive.
	otherMarkdown := strings.Replace(written, checkParagraph, respelledCheckParagraph, 1)
	if otherMarkdown == written {
		t.Fatal("the original writer did not render the expected check paragraph")
	}
	storeVersionAs(t, database, document, number, otherMarkdown, new(pmdoc.RendererVersion-1))
	// A previous release's projection can describe the local spelling while the immutable
	// document and its historical text record keep the writer's actual spelling.
	tag, err := database.Pool.Exec(t.Context(), `
		update document_block_texts set text = $3 where artifact_id = $1 and version = $2 and block_id = 'k1'
	`, document, number, otherCheck)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("keep the historical writer's bytes for k1: %v (%d rows)", err, tag.RowsAffected())
	}
	recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a pass of k1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	pass := decodeBody[recordedResult](t, recorded).Result
	then := readResults(t, handler, issue.Key)
	k1, k3 := checkOf(t, then, "k1"), checkOf(t, then, "k3")
	if k1.Version != number || k1.SHA256 != projected || pass.CheckSHA256 != k1.SHA256 {
		t.Fatalf("before the cut check k1 reads version %d and sha256 %s and its pass sha256 %s, want version %d and projected digest %s",
			k1.Version, k1.SHA256, pass.CheckSHA256, number, projected)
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
	`, document, number).Scan(&kept); err != nil || kept != otherCheck {
		t.Fatalf("after the re-index the text recorded of check k1 at version %d is %q (%v), want the other renderer's %q kept",
			number, kept, err, otherCheck)
	}
	reindexed := readResults(t, handler, issue.Key)
	if now := checkOf(t, reindexed, "k1"); now.Version != number || now.SHA256 != stored {
		t.Fatalf("after the re-index the present read gives check k1 version %d and sha256 %s, want version %d and the digest of its stored bytes %s",
			now.Version, now.SHA256, number, stored)
	}
	if now := checkOf(t, reindexed, "k3"); now.SHA256 != k3.SHA256 {
		t.Fatalf("after the re-index the present read gives check k3 sha256 %s, want %s, which the re-index left alone", now.SHA256, k3.SHA256)
	}

	requireLeftOut(t, "after the re-index")

	later := uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(respelledCheck, "A sibling check nobody reworded.", "A sibling check, reworded.", 1))
	requireIndexedAt(t, database, document, later.Version.Number)
	if now := checkOf(t, readResults(t, handler, issue.Key), "k1"); now.Version != number || now.SHA256 != projected {
		t.Fatalf("after the later version the present read gives check k1 version %d and sha256 %s, want version %d and the inline writer's spelling digest %s",
			now.Version, now.SHA256, number, projected)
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
