package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const twoChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n"

const afterMergeAndDefaultChecks = ":::check{#k4 when=\"after_merge\"}\n" +
	"The branch the work merged into answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#k5 when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

const siblingChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
	"A sibling check nobody reworded.\n" +
	":::\n"

const siblingChecksReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check, named by its block id.\n" +
	":::\n\n" +
	":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
	"A sibling check nobody reworded.\n" +
	":::\n"

const siblingChecksRewordedAgain = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check, named by its block id or its reference.\n" +
	":::\n\n" +
	":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
	"A sibling check nobody reworded.\n" +
	":::\n"

const (
	headCommit        = "1111111111111111111111111111111111111111"
	newHeadCommit     = "2222222222222222222222222222222222222222"
	mergeCommit       = "3333333333333333333333333333333333333333"
	integrationCommit = "4444444444444444444444444444444444444444"
	strayCommit       = "5555555555555555555555555555555555555555"
	baseMergeCommit   = "6666666666666666666666666666666666666666"
	nearHeadCommit    = "111111111111aaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type recordedResult struct {
	Result displaymodel.CheckResult `json:"result"`
	Line   string                   `json:"line"`
}

type issueResults struct {
	Issue                  string                    `json:"issue"`
	VerificationArtifactID string                    `json:"verification_artifact_id"`
	Checks                 []displaymodel.CheckBlock `json:"checks"`
}

func resultBody(check, verdict, commit string, fields map[string]any) map[string]any {
	body := map[string]any{
		"check": check, "role": "implementer", "verdict": verdict, "commit": commit,
		"negative_control": "Broke what the check proves and the run failed.",
	}
	for name, value := range fields {
		body[name] = value
	}
	return body
}

func recordResult(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	role, _ := body["role"].(string)
	if !slices.Contains(legionclaim.Roles, role) {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, "alice")
	}
	session := "ses-" + role
	holdRole(t, handler, issue, role, session)
	body["actor"] = map[string]any{"kind": "session", "id": session}
	return bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
}

func holdRole(t *testing.T, handler http.Handler, issue, role, session string) {
	t.Helper()
	holders := []issueRoleHolder{{Role: role, Session: session}}
	for _, stored := range readRoleHolders(t, handler, issue).Holders {
		if stored.Role == role && stored.Session == session {
			return
		}
		if stored.Role != role && stored.Session != session {
			holders = append(holders, issueRoleHolder{Role: stored.Role, Session: stored.Session})
		}
	}
	response := putRoleHoldersAs(t, handler, issue, map[string]any{
		"holders": holders, "actor": map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue)},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("give %s the role %s on %s: status=%d body=%s", session, role, issue, response.Code, response.Body.String())
	}
}

// Dispatch reads issue_role_session_holders, so a result the second session of a role records —
// the session the fold drops — stores that role. The fold, issue_role_holders, keeps one session
// per role, so a reader of the fold would store "" for the dropped session.
func TestAResultTakesItsRoleFromTheBySessionSet(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	tok := claimTokenOf(issue, "tester")
	publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
		{Role: "tester", Session: "ses-keyed", Claim: tok, WorksStep: true},
		{Role: "tester", Session: "ses-own"},
	})
	for _, session := range []string{"ses-own", "ses-keyed"} {
		role, err := readIssueActorRole(context.Background(), database.Pool, issue, model.Actor{Kind: "session", ID: session})
		if err != nil {
			t.Fatalf("read role for %s: %v", session, err)
		}
		if role.role != "tester" {
			t.Fatalf("a result of %s stores role %q, want tester", session, role.role)
		}
	}
}

func readResults(t *testing.T, handler http.Handler, issue string) issueResults {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return decodeBody[issueResults](t, response)
}

func checkOf(t *testing.T, read issueResults, blockID string) displaymodel.CheckBlock {
	t.Helper()
	for _, check := range read.Checks {
		if check.BlockID == blockID {
			return check
		}
	}
	t.Fatalf("the read holds no check %s: %+v", blockID, read.Checks)
	return displaymodel.CheckBlock{}
}

func writeHead(t *testing.T, database *store.Store, repo string, number int, sha, state, issueKey string) {
	t.Helper()
	writeHeadOnBase(t, database, repo, number, sha, state, issueKey, "main")
}

func testPullIDs(repo string, number int) (int64, int64) {
	repo = strings.ToLower(repo)
	repositoryID := int64(crc32.ChecksumIEEE([]byte(repo))) + 1
	switch repo {
	case closeRepo:
		repositoryID = inclusionRepoID
	case inclusionRepo:
		repositoryID = inclusionRepoID + 1
	}
	return repositoryID, testPullID(repositoryID, number)
}

// testRepositoryIDOf is GitHub's id of repo as the fixtures give it (testPullIDs): a fake's
// repository read answers it, so a default-repository write records it for the project as
// production does (recordProjectRepository).
func testRepositoryIDOf(repo string) int64 {
	repositoryID, _ := testPullIDs(repo, 0)
	return repositoryID
}

func testPullID(repositoryID int64, number int) int64 {
	return repositoryID*1_000_000_000 + int64(number)
}

// withTestPullIDs gives head GitHub's ids of its pull request (testPullIDs) where it names none, as
// every head row production writes carries them from GitHub's read (R34): a head without them is
// credited to no issue (attributionHeld) and delivers no task.
func withTestPullIDs(head delivery.PullRequestHead) delivery.PullRequestHead {
	if head.PullRepositoryID == 0 && head.PullRequestID == 0 {
		head.PullRepositoryID, head.PullRequestID = testPullIDs(head.Repo, head.Number)
	}
	return head
}

func writeHeadOnBase(t *testing.T, database *store.Store, repo string, number int, sha, state, issueKey, baseRef string) {
	t.Helper()
	var attributed *string
	if issueKey != "" {
		attributed = &issueKey
	}
	var mergedAt *time.Time
	rule := 0
	if state == "merged" {
		at := mergedHeadsAt.Add(time.Duration(number) * time.Second)
		mergedAt, rule = &at, delivery.AttributionRuleVersion
	}
	repositoryID, pullID := testPullIDs(repo, number)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			merged_at, attribution_rule, pull_repository_id, pull_request_id)
		values ($1, $2, $3, 'legion/work', $4, $5, $6, now(), now(), $7, $8, $9, $10)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			state = excluded.state, issue_key = excluded.issue_key, merged_at = excluded.merged_at,
			pull_repository_id = excluded.pull_repository_id, pull_request_id = excluded.pull_request_id,
			attribution_rule = case when excluded.state = 'merged'
				then excluded.attribution_rule else pull_request_heads.attribution_rule end
	`, repo, number, sha, baseRef, state, attributed, mergedAt, rule, repositoryID, pullID); err != nil {
		t.Fatalf("store the head of %s#%d on %s: %v", repo, number, baseRef, err)
	}
}

var mergedHeadsAt = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func recordMerge(t *testing.T, database *store.Store, repo string, number int, issueKey, baseRef string) {
	t.Helper()
	attributed := issueKey
	repositoryID, pullID := testPullIDs(repo, number)
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: headCommit, HeadRef: "legion/work",
		PullRepositoryID: repositoryID, PullRequestID: pullID,
		BaseRef: baseRef, State: "merged", IssueKey: &attributed, AttributionSource: "title",
		AttributionComplete: true, Title: "A change",
		URL:            fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		MergeCommitSHA: baseMergeCommit,
	}); err != nil {
		t.Fatalf("record the merge of %s#%d into %s: %v", repo, number, baseRef, err)
	}
}

func writeKnownMergeOnBase(t *testing.T, database *store.Store, repo string, number int, head, issue, base, merge string) {
	t.Helper()
	writeHeadOnBase(t, database, repo, number, head, "merged", issue, base)
	if _, err := database.Pool.Exec(context.Background(),
		`update pull_request_heads set merge_commit_sha = $3, merged_at = $4,
		 attribution_rule = $5, checked_at = clock_timestamp()
		 where repo = $1 and number = $2`, repo, number, merge,
		time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC), delivery.AttributionRuleVersion); err != nil {
		t.Fatalf("fill the merge of %s#%d: %v", repo, number, err)
	}
}

func writeKnownBranchLanding(t *testing.T, database *store.Store, number int, from, to, head, merge string) {
	t.Helper()
	writeKnownMergeOnBase(t, database, "acme/widgets", number, head, "", to, merge)
	if _, err := database.Pool.Exec(context.Background(),
		`update pull_request_heads set head_ref = $2 where repo = 'acme/widgets' and number = $1`, number, from); err != nil {
		t.Fatalf("name the branch landing in pull request %d: %v", number, err)
	}
}

func writeBranchAnswer(t *testing.T, database *store.Store, repo, branch, sha string, onBranch bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, $4, now())
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
	`, repo, branch, sha, onBranch); err != nil {
		t.Fatalf("store whether %s@%s is on %s: %v", repo, sha, branch, err)
	}
}

// The pull-request body line carries the reading the role recorded, because that is the record
// a reader of the pull request cannot see anywhere else: the check's own words are on the
// issue, and a pass and a fail would carry them alike. A reading over the budget is cut at a
// word boundary and marked, a short one prints whole, and a result with no reading says so.
// If this test fails because it is brittle, delete it.
func TestThePullRequestLineCarriesTheReading(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESL", "Line", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	long := "The rig drove the command against a local Dispatch and the refusal named the flag it wanted, which is the whole of the case."
	for _, row := range []struct {
		name     string
		observed string
		want     string
	}{
		{
			name:     "a reading over the budget is cut at a word boundary",
			observed: long,
			want:     "The rig drove the command against a local Dispatch and the refusal named the…",
		},
		{
			name:     "a reading under the budget prints whole",
			observed: "Every one of the twenty runs printed its listing.",
			want:     "Every one of the twenty runs printed its listing.",
		},
		{
			name:     "a result with no reading says so",
			observed: "",
			want:     "The role recorded no reading.",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{"surface": "cli"}
			if row.observed != "" {
				body["observed"] = row.observed
			}
			recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, body))
			if recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
			}
			line := decodeBody[recordedResult](t, recorded).Line
			want := "- Check k1 (before_merge): pass at " + headCommit + ", recorded by implementer. " + row.want
			if line != want {
				t.Fatalf("line = %q, want %q", line, want)
			}
			if strings.Contains(line, "The server records a result against a check") {
				t.Fatalf("the line carries the check's own words: %q", line)
			}
		})
	}
}

func TestAResultFromASessionThatHoldsARoleWithADigitIsRecorded(t *testing.T) {
	t.Parallel()
	handler, db, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESROLE", "Result role", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", twoChecks)
	const role, session = "qa2", "ses-qa2"
	holdRole(t, handler, issue.Key, role, session)
	body := resultBody("k1", "pass", headCommit, map[string]any{
		"role": role, "actor": map[string]any{"kind": "session", "id": session},
	})
	recorded := bearerRequest(t, handler, http.MethodPost, owner+"/results", body)
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result naming %s: status=%d body=%s", role, recorded.Code, recorded.Body.String())
	}
	id := decodeBody[recordedResult](t, recorded).Result.ID
	var storedRole string
	if err := db.Pool.QueryRow(t.Context(), `select role from check_results where id = $1`, id).Scan(&storedRole); err != nil {
		t.Fatalf("read the stored result role: %v", err)
	}
	if storedRole != role {
		t.Fatalf("stored role = %q, want %q", storedRole, role)
	}

	body["role"] = "Qa"
	refused := bearerRequest(t, handler, http.MethodPost, owner+"/results", body)
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "RESULT_INPUT" {
		t.Fatalf("record a result naming Qa: status=%d body=%s, want 400 RESULT_INPUT", refused.Code, refused.Body.String())
	}
}

// A result is recorded against a check of the issue's own Verification document and against a
// check of an ancestor's; the event goes on the check's issue either way, and the answer carries
// the pull-request body line. An id neither holds is refused, and one two of them share is
// refused until the caller names which document it means.
func TestResultRecordsAgainstAChecksOfTheIssueAndOfAnAncestor(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	parent := createInteractionIssue(t, handler, "RES", "Parent", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", twoChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RES", "title": "Child", "parent": parent.Key, "force": true}, "alice"))

	const run = "go test ./... -run 'Before|After' -count=1"
	const observed = "--- PASS: TestBefore (0.00s)\nok\n"
	const control = "-run 'A|B' with the guard taken out: 2 tests fail"
	own := recordResult(t, handler, parent.Key, resultBody("k1", "pass", headCommit, map[string]any{
		"surface": "cli", "run": run, "observed": observed, "negative_control": control,
	}))
	if own.Code != http.StatusCreated {
		t.Fatalf("record a result on the check's own issue: status=%d body=%s", own.Code, own.Body.String())
	}
	recorded := decodeBody[recordedResult](t, own)
	if recorded.Result.CheckIssueKey != parent.Key || recorded.Result.IssueKey != parent.Key {
		t.Fatalf("result = recorded on %s against %s, want both %s", recorded.Result.IssueKey, recorded.Result.CheckIssueKey, parent.Key)
	}

	fromChild := recordResult(t, handler, child.Key, resultBody("k1", "fail", newHeadCommit, map[string]any{
		"failed": 2, "observed": "-", "negative_control": "-",
	}))
	if fromChild.Code != http.StatusCreated {
		t.Fatalf("record a result against an ancestor's check: status=%d body=%s", fromChild.Code, fromChild.Body.String())
	}
	childResult := decodeBody[recordedResult](t, fromChild)
	if childResult.Result.IssueKey != child.Key || childResult.Result.CheckIssueKey != parent.Key {
		t.Fatalf("child's result = recorded on %s against %s, want %s against %s",
			childResult.Result.IssueKey, childResult.Result.CheckIssueKey, child.Key, parent.Key)
	}
	event := lastIssueEventPayload(t, database, parent.Key)
	if event["result_id"] != childResult.Result.ID || event["issue"] != child.Key || event["check_issue"] != parent.Key {
		t.Fatalf("result.recorded payload = %+v, want the child's result on the parent's check", event)
	}
	read := readResults(t, handler, parent.Key)
	if read.VerificationArtifactID == "" || len(read.Checks) != 2 {
		t.Fatalf("the parent's results read = %+v, want its Verification document and two checks", read)
	}
	results := checkOf(t, read, "k1").Results
	if len(results) != 2 || results[0].ID != childResult.Result.ID || results[1].ID != recorded.Result.ID {
		t.Fatalf("k1's results = %+v, want the child's newest of two", results)
	}
	if result := results[1]; result.Run != run || result.Observed != observed || result.NegativeControl != control {
		t.Fatalf("the parent's stored evidence = %q, %q, %q; want %q, %q, %q",
			result.Run, result.Observed, result.NegativeControl, run, observed, control)
	}
	if result := results[0]; result.Run != "" || result.Observed != "-" || result.NegativeControl != "-" {
		t.Fatalf("the child's stored evidence = %q, %q, %q; want empty run and literal dashes",
			result.Run, result.Observed, result.NegativeControl)
	}

	unknown := recordResult(t, handler, child.Key, resultBody("k9", "pass", headCommit, nil))
	if code, _ := refusalOf(t, unknown); unknown.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
		t.Fatalf("an unknown check: status=%d body=%s", unknown.Code, unknown.Body.String())
	}

	childVerification := uploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md", twoChecks)
	ambiguous := recordResult(t, handler, child.Key, resultBody("k1", "pass", headCommit, nil))
	if code, _ := refusalOf(t, ambiguous); ambiguous.Code != http.StatusConflict || code != "CHECK_AMBIGUOUS" {
		t.Fatalf("an ambiguous check: status=%d body=%s", ambiguous.Code, ambiguous.Body.String())
	}
	named := recordResult(t, handler, child.Key, resultBody(
		"dispatch://"+child.Key+"/artifact/"+childVerification.Artifact.Slug+"#b-k1", "pass", headCommit, nil))
	if named.Code != http.StatusCreated {
		t.Fatalf("record against the named document: status=%d body=%s", named.Code, named.Body.String())
	}
	if against := decodeBody[recordedResult](t, named).Result.CheckIssueKey; against != child.Key {
		t.Fatalf("the named result was recorded against %s, want the child's own document", against)
	}
}

// The shape the incident had: one check with three results, the first recorded at a commit
// whose first twelve characters are the pull request head's and whose remainder is not, then
// two at the head itself. The read answers a check's results newest first, so a reader that
// takes one result per check — `dispatch results` prints results[0] — takes the last recorded
// rather than the first.
func TestCheckResultsComeBackNewestFirst(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESN", "Newest first", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	near := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key,
		resultBody("k1", "fail", nearHeadCommit, map[string]any{"failed": 1})))
	earlier := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key,
		resultBody("k1", "fail", headCommit, map[string]any{"failed": 1})))
	last := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key,
		resultBody("k1", "pass", headCommit, nil)))

	results := checkOf(t, readResults(t, handler, issue.Key), "k1").Results
	if len(results) != 3 {
		t.Fatalf("k1's results = %+v, want the three recorded", results)
	}
	for position, want := range []displaymodel.CheckResult{last.Result, earlier.Result, near.Result} {
		if results[position].ID != want.ID {
			t.Fatalf("results[%d] = %s recorded at %s, want %s recorded at %s: the read answers newest first",
				position, results[position].ID, results[position].CreatedAt, want.ID, want.CreatedAt)
		}
	}
	if results[0].Verdict != "pass" {
		t.Fatalf("results[0].verdict = %q, want the last recorded result's pass", results[0].Verdict)
	}
}

func TestResultsStandingKeepsEachRulesNewestResult(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "STAND", "Standing results", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	for range 12 {
		recordResult(t, handler, issue.Key, resultBody("k1", "fail", headCommit, map[string]any{"failed": 1}))
	}
	recordResult(t, handler, issue.Key, resultBody("k2", "pass", headCommit, nil))
	path := "/api/v1/issues/" + issue.Key + "/results"
	read := func(query string) (*httptest.ResponseRecorder, issueResults) {
		t.Helper()
		res := dispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice")
		if res.Code != http.StatusOK {
			t.Fatalf("results %s: %d %s", query, res.Code, res.Body)
		}
		return res, decodeBody[issueResults](t, res)
	}
	full, all := read("")
	small, standing := read("?results=standing")
	first := checkOf(t, all, "k1")
	kept := checkOf(t, standing, "k1")
	if len(first.Results) != 12 || first.ResultCount != nil {
		t.Fatalf("control: wanted twelve results, got %d", len(first.Results))
	}
	if kept.ResultCount == nil || *kept.ResultCount != 12 || len(kept.Results) != 1 ||
		kept.Results[0].ID != first.Results[0].ID || small.Body.Len() >= full.Body.Len() {
		t.Fatalf("standing returned %d results and %d bytes, default returned %d bytes", len(kept.Results), small.Body.Len(), full.Body.Len())
	}
	_, history := read("?check=k1")
	if len(history.Checks) != 1 || len(checkOf(t, history, "k1").Results) != 12 ||
		!slices.EqualFunc(first.Results, checkOf(t, history, "k1").Results,
			func(left, right displaymodel.CheckResult) bool { return left.ID == right.ID }) {
		t.Fatalf("check history must return only the requested check and all its results: %+v", history)
	}
	t.Logf("result response bytes: full=%d standing=%d", full.Body.Len(), small.Body.Len())
}

func TestResultsStandingKeepsPassStands(t *testing.T) {
	t.Parallel()
	check := displaymodel.CheckBlock{
		PassStands: displaymodel.CheckPassStands{
			Results:  []string{"by-overall"},
			Subjects: []model.PassStandsSubject{{Results: []string{"by-subject"}}},
		},
		Results: []displaymodel.CheckResult{
			{ID: "newest", NotCounted: "wrong_commit"},
			{ID: "newest-counted-retracted", Retracted: &model.CheckResultRetracted{}},
			{ID: "newest-standing", CheckWordsMoved: new(true)},
			{ID: "newest-naming-commit", CommitSHA: headCommit},
			{ID: "newest-at-basis", CommitStands: &model.ResultCommitStands{Answer: model.CommitAtBasis}},
			{ID: "dropped"},
			{ID: "by-overall"},
			{ID: "by-subject"},
		},
	}
	keepStandingResults(&check)
	var kept []string
	for _, result := range check.Results {
		kept = append(kept, result.ID)
	}
	want := []string{"newest", "newest-counted-retracted", "newest-standing", "newest-naming-commit", "newest-at-basis", "by-overall", "by-subject"}
	if !slices.Equal(kept, want) || check.ResultCount == nil || *check.ResultCount != 8 {
		t.Fatalf("kept %v, want %v and full count of eight", kept, want)
	}
}

func TestResultsStandingPropertyFixture(t *testing.T) {
	var seed uint32 = 0xb917c4
	next := func() uint32 {
		seed = 1664525*seed + 1013904223
		return seed >> 8
	}
	const checks = 3000
	masks := make([]byte, checks)
	for i := range masks {
		check := displaymodel.CheckBlock{}
		for row := range 8 {
			bits := next()
			result := displaymodel.CheckResult{
				CreatedAt: time.Unix(int64(8-row), 0),
				ID:        strconv.Itoa(row),
				Verdict:   "pass",
			}
			if bits&1 != 0 {
				result.Verdict = "fail"
			}
			if bits&2 != 0 {
				result.NotCounted = "other_deploy"
			}
			if bits&4 != 0 {
				result.CheckWordsMoved = new(true)
			}
			if bits&8 != 0 {
				result.Retracted = &model.CheckResultRetracted{}
			}
			if bits&16 != 0 {
				result.CommitSHA = strconv.Itoa(int((bits >> 6) & 3))
			}
			if bits&32 != 0 {
				result.CommitStands = &model.ResultCommitStands{Answer: model.CommitAtBasis}
			}
			check.Results = append(check.Results, result)
		}
		check.PassStands.Results = []string{strconv.Itoa(int(next() & 7))}
		keepStandingResults(&check)
		for _, result := range check.Results {
			row, err := strconv.Atoi(result.ID)
			if err != nil {
				t.Fatal(err)
			}
			masks[i] |= 1 << row
		}
	}
	t.Logf("standing-fixture: %s", base64.StdEncoding.EncodeToString(masks))
}

// A pass that counts a skipped case contradicts itself.
func TestResultRefusesAPassThatCountsASkippedCase(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESC", "Contradiction", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	refused := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{"skipped": 1}))
	code, message := refusalOf(t, refused)
	if refused.Code != http.StatusBadRequest || code != "RESULT_CONTRADICTS" || !strings.Contains(message, "1 skipped") {
		t.Fatalf("a pass counting a skipped case: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if accepted := recordResult(t, handler, issue.Key, resultBody("k1", "fail", headCommit, map[string]any{"skipped": 1})); accepted.Code != http.StatusCreated {
		t.Fatalf("a fail counting a skipped case: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
}

// A closed issue takes a result for an after-merge check — the production check runs only once
// the merge has closed the issue — and refuses a pre-merge one, while a document write on it
// stays refused. A comment is no such write: a closed issue takes one, and this states that the
// result route's exemption is not what lets it through.
func TestClosedIssueTakesAnAfterMergeResultAndStillRefusesADocumentWrite(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESX", "Closed", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", twoChecks)
	closed := dispatchRequest(t, handler, http.MethodPatch, owner,
		map[string]any{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close the issue: status=%d body=%s", closed.Code, closed.Body.String())
	}

	after := recordResult(t, handler, issue.Key, resultBody("k2", "pass", mergeCommit, nil))
	if after.Code != http.StatusCreated {
		t.Fatalf("record an after-merge result on a closed issue: status=%d body=%s", after.Code, after.Body.String())
	}
	before := recordResult(t, handler, issue.Key, resultBody("k1", "pass", mergeCommit, nil))
	if code, _ := refusalOf(t, before); before.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Fatalf("a pre-merge result on a closed issue: status=%d body=%s", before.Code, before.Body.String())
	}
	write := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n"}, "alice")
	if code, _ := refusalOf(t, write); write.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Fatalf("a document write on a closed issue: status=%d body=%s", write.Code, write.Body.String())
	}
	comment := dispatchRequest(t, handler, http.MethodPost, owner+"/comments", map[string]any{"body": "A note."}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("a comment on a closed issue: status=%d body=%s, want 201", comment.Code, comment.Body.String())
	}
}

// A pre-merge result stands at the head of an open pull request of its check's issue. A push
// that moves that head leaves the result at another commit with no write of Dispatch's, and a
// result at the new head stands at it. Rewording one check moves its own words and leaves its
// sibling's alone, and restoring the words moves them back.
//
// The two facts are asserted apart at every step, which is what the surface states apart: a
// result of the reworded check still stands at the head Dispatch holds, and what changed is
// its check's words. One word for the two would hide which of them a reader is looking at.
//
// The issue resolves to a repository the App can read, which is what makes "this commit heads
// no pull request I know" another commit rather than an unknown.
func TestBeforeMergeResultFollowsTheHeadAndTheChecksWords(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESH", "acme/widgets", "Heads")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)

	first := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	stands := standsAt(t, readResults(t, handler, issue.Key), "k1", first.Result.ID,
		"a result at the open head", model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.Kind != model.CheckBasisPullRequest || stands.Basis.Commit != headCommit {
		t.Fatalf("a result at the open head stands at %+v, want the pull request's head %s", stands.Basis, headCommit)
	}

	writeHead(t, database, "acme/widgets", 7, newHeadCommit, "open", issue.Key)
	standsAt(t, readResults(t, handler, issue.Key), "k1", first.Result.ID,
		"a result at the old head", model.CommitOtherCommit, false)
	moved := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", newHeadCommit, nil)))
	standsAt(t, readResults(t, handler, issue.Key), "k1", moved.Result.ID,
		"a result at the new head", model.CommitAtBasis, false)

	writeHead(t, database, "acme/widgets", 8, mergeCommit, "open", "")
	stranger := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", mergeCommit, nil)))
	standsAt(t, readResults(t, handler, issue.Key), "k1", stranger.Result.ID,
		"a result at another issue's head", model.CommitOtherCommit, false)

	sibling := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k3", "pass", newHeadCommit, nil)))
	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	read := readResults(t, handler, issue.Key)
	standsAt(t, read, "k1", moved.Result.ID, "a result of a reworded check", model.CommitAtBasis, true)
	standsAt(t, read, "k3", sibling.Result.ID, "the sibling check's result", model.CommitAtBasis, false)
	if check, result := checkOf(t, read, "k1"), resultRead(t, read, "k1", moved.Result.ID); check.Version == result.CheckVersion {
		t.Fatalf("the reworded check is at version %d and its result recorded version %d, want two versions",
			check.Version, result.CheckVersion)
	}
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	standsAt(t, readResults(t, handler, issue.Key), "k1", moved.Result.ID,
		"a result of a check whose words were restored", model.CommitAtBasis, false)
}

func TestResultsStandingMayOmitComparisonsWithoutChangingVerdict(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESS", "acme/widgets", "Standing")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key,
		resultBody("k1", "pass", headCommit, nil)))
	read := func(query string) displaymodel.CheckBlock {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, owner+"/results?results=standing"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", query, response.Code, response.Body)
		}
		return checkOf(t, decodeBody[issueResults](t, response), "k1")
	}
	with := read("")
	if len(with.ComparedWith) != 1 || len(with.PassStands.Subjects) != 1 || with.PassStands.Answer != "yes" {
		t.Fatalf("control: the pass must stand at the fixture head; got %+v", with)
	}
	without := read("&comparisons=none")
	if len(without.ComparedWith) != 0 || len(without.PassStands.Subjects) != 0 ||
		without.PassStands.Answer != with.PassStands.Answer ||
		len(without.Results) != 1 || without.Results[0].ID != recorded.Result.ID {
		t.Fatalf("summary must omit the lists and keep the same pass and evidence, got %+v", without)
	}
}

func TestBeforeMergePassStaysCurrentUntilTheCheckChangeIsApproved(t *testing.T) {
	t.Parallel()
	const (
		repo        = "acme/widgets"
		branch      = "legion/work"
		pullRequest = 7
		checkID     = "receipt"
		firstWords  = "The command exits successfully."
		newWords    = "The command exits successfully and prints a receipt."
	)
	handler, database := resultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESV", repo, "Approve a check change")
	publishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		`:::check{#`+checkID+` when="before_merge" branches="`+branch+`" surface="cli" run="go test ./..." negative_control="Break the command and watch the check fail."}`+
			"\n"+firstWords+"\n:::\n")
	document := verification.Artifact.ID
	approveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
	approveVersion(t, handler, document, "alice", 1)
	writeHead(t, database, repo, pullRequest, headCommit, "open", issue.Key)

	recorded := recordResult(t, handler, issue.Key, resultBody(checkID, "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the pass of Verification v1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	original := decodeBody[recordedResult](t, recorded).Result
	if original.ID == "" || original.CheckVersion != 1 || original.CheckSHA256 == "" {
		t.Fatalf("recorded result = %+v, want a pass pinned to the check's first version", original)
	}

	assertStanding := func(stage, answer string, moved bool, counted []string) {
		t.Run(stage, func(t *testing.T) {
			read := readResults(t, handler, issue.Key)
			check := checkOf(t, read, checkID)
			stands := check.PassStands
			if !slices.Equal(check.Branches, []string{branch}) || len(stands.Subjects) != 1 {
				t.Fatalf("check branches = %v, subjects = %+v; want one subject on %s", check.Branches, stands.Subjects, branch)
			}
			subject := stands.Subjects[0]
			if basis := subject.Basis; basis.Kind != model.CheckBasisPullRequest || basis.Commit != headCommit ||
				basis.PullRequest == nil || *basis.PullRequest != pullRequest || basis.Merged {
				t.Fatalf("basis = %+v, want open pull request %d at unchanged head %s", basis, pullRequest, headCommit)
			}
			if stands.Answer != answer || subject.Answer != answer || !slices.Equal(subject.Results, counted) {
				t.Errorf("pass_stands = %q, head = %q (%s) from results %v; want %q at both from %v",
					stands.Answer, subject.Answer, subject.Reason, subject.Results, answer, counted)
			}
			result := resultRead(t, read, checkID, original.ID)
			if result.CheckVersion != 1 || result.CheckSHA256 != original.CheckSHA256 ||
				result.Verdict != "pass" || result.CommitSHA != headCommit || result.Retracted != nil ||
				result.CommitStands == nil || result.CommitStands.Answer != model.CommitAtBasis {
				t.Errorf("result = %+v, want the original unretracted v1 pass still at the same head", result)
			}
			if result.CheckWordsMoved == nil {
				t.Fatal("the result did not say whether the check's words moved")
			}
			if *result.CheckWordsMoved != moved {
				t.Errorf("check_words_moved = %t, want %t", *result.CheckWordsMoved, moved)
			}
		})
	}
	assertStanding("approved-v1", model.PassStandsYes, false, []string{original.ID})

	reviseDocument(t, handler, document, firstWords, newWords, 2)
	if markdown := versionMarkdown(t, handler, document, 2); !strings.Contains(markdown, newWords) {
		t.Fatalf("Verification v2 = %q, want the changed check %q", markdown, newWords)
	}
	if reviews := listReviews(t, handler, document); len(reviews) != 1 || reviews[0].Version != 1 || reviews[0].State != "approved" {
		t.Fatalf("reviews after drafting Verification v2 = %+v, want only the approval of v1", reviews)
	}
	assertStanding("draft-v2", model.PassStandsYes, false, []string{original.ID})

	approveVersion(t, handler, document, "alice", 2)
	assertStanding("approved-v2", model.PassStandsNo, true, nil)
}

func TestVerificationResultsWithAndWithoutAnApprovalRequirement(t *testing.T) {
	t.Parallel()
	const (
		repo       = "acme/widgets"
		check      = "receipt"
		added      = "new-check"
		firstWords = "The command exits successfully."
		liveWords  = "The command exits successfully and prints a receipt."
	)
	for _, test := range []struct {
		name     string
		steps    []string
		approved bool
	}{
		{"no steps", []string{}, false},
		{"only the retired decisions step", []string{"decisions"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database := resultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
			issue := issueInRepository(t, handler, "RESN", repo, "Checks without an approval gate")
			if _, err := database.Pool.Exec(t.Context(), `update projects set gated_steps = $1 where key = 'RESN'`, test.steps); err != nil {
				t.Fatalf("set the project's gated steps: %v", err)
			}
			owner := "/api/v1/issues/" + issue.Key
			document := uploadDocument(t, handler, owner, "verification.md", checkStatesBlock(check, ciCheckOrdinary, firstWords)).Artifact.ID
			approveVersion(t, handler, document, "alice", 1)
			writeHead(t, database, repo, 7, headCommit, "open", issue.Key)
			initial := recordResult(t, handler, issue.Key, resultBody(check, "pass", headCommit, nil))
			if initial.Code != http.StatusCreated {
				t.Fatalf("record the original pass: status=%d body=%s", initial.Code, initial.Body.String())
			}
			original := decodeBody[recordedResult](t, initial).Result
			draft := uploadDocument(t, handler, owner, "verification.md", checkStatesBlock(check, ciCheckOrdinary, liveWords)+"\n"+
				checkStatesBlock(added, ciCheckOrdinary, "The receipt identifies the command."))
			if draft.Version.Number != 2 {
				t.Fatalf("draft version = %d, want 2", draft.Version.Number)
			}

			if test.approved {
				read := readResults(t, handler, issue.Key)
				if len(read.Checks) != 1 || read.Checks[0].BlockID != check || read.Checks[0].Version != 1 {
					t.Fatalf("checks with stored gated steps %v = %+v, want only the approved check at v1", test.steps, read.Checks)
				}
				standsAt(t, read, check, original.ID, "the approved check while the draft changes it", model.CommitAtBasis, false)
				return
			}

			t.Run("read", func(t *testing.T) {
				read := readResults(t, handler, issue.Key)
				standsAt(t, read, check, original.ID, "the pass before the live check changed", model.CommitAtBasis, true)
				if got := checkOf(t, read, added).Version; got != 2 {
					t.Errorf("added check version = %d, want 2", got)
				}
			})
			for _, id := range []string{check, added} {
				t.Run("record "+id, func(t *testing.T) {
					response := recordResult(t, handler, issue.Key, resultBody(id, "pass", headCommit, nil))
					if response.Code != http.StatusCreated {
						t.Fatalf("record a pass for %s at v2: status=%d body=%s", id, response.Code, response.Body.String())
					}
					got := decodeBody[recordedResult](t, response).Result
					if got.CheckVersion != 2 || got.CheckSHA256 == "" || got.CheckSHA256 == original.CheckSHA256 {
						t.Errorf("pass for %s = %+v, want a v2 pass with a new digest", id, got)
					}
				})
			}
		})
	}
}

func resultRead(t *testing.T, read issueResults, blockID, resultID string) displaymodel.CheckResult {
	t.Helper()
	for _, result := range checkOf(t, read, blockID).Results {
		if result.ID == resultID {
			return result
		}
	}
	t.Fatalf("check %s holds no result %s", blockID, resultID)
	return displaymodel.CheckResult{}
}

func standsAt(
	t *testing.T, read issueResults, blockID, resultID, what, stands string, moved bool,
) model.ResultCommitStands {
	t.Helper()
	result := resultRead(t, read, blockID, resultID)
	if result.CommitStands == nil || result.CheckWordsMoved == nil {
		t.Fatalf("%s carries commit_stands=%+v and check_words_moved=%v, want both",
			what, result.CommitStands, result.CheckWordsMoved)
	}
	if result.CommitStands.Answer != stands || *result.CheckWordsMoved != moved {
		t.Fatalf("%s stands %q with the check's words moved=%v, want %q and moved=%v",
			what, result.CommitStands.Answer, *result.CheckWordsMoved, stands, moved)
	}
	return *result.CommitStands
}

func comparedNothing(t *testing.T, read issueResults, blockID, reason, passStands string) {
	t.Helper()
	check := checkOf(t, read, blockID)
	if len(check.ComparedWith) != 0 || check.ComparedNothing != reason {
		t.Fatalf("check %s compared with %+v for the reason %q, want nothing compared for %q",
			blockID, check.ComparedWith, check.ComparedNothing, reason)
	}
	if check.PassStands.Answer != passStands {
		t.Fatalf("check %s answers pass_stands %q, want %q", blockID, check.PassStands.Answer, passStands)
	}
}

func issueInRepository(t *testing.T, handler http.Handler, project, repo, title string) model.Issue {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": title}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	setDefaultRepository(t, handler, project, repo)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": "A spec\n"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

func resultsGitHub(t *testing.T, repos map[string]bool, compare func(base, head string) string) (http.Handler, *store.Store) {
	t.Helper()
	return resultsGitHubHolding(t, repos, nil, compare)
}

// drives `GET /repos/{owner}/{repo}/commits/{sha}`, the read refuseUnknownCommit turns on. A
func resultsGitHubHolding(t *testing.T, repos, held map[string]bool, compare func(base, head string) string) (http.Handler, *store.Store) {
	t.Helper()
	return resultsGitHubWithDefaultBranch(t, repos, held, "main", compare)
}

func resultsGitHubWithDefaultBranch(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	compare func(base, head string) string,
) (http.Handler, *store.Store) {
	t.Helper()
	return resultsGitHubWithDeletedBranch(t, repos, held, defaultBranch, noDeletedBranch, compare)
}

const noDeletedBranch = ""

func resultsGitHubWithDeletedBranch(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch, deletedBranch string,
	compare func(base, head string) string,
) (http.Handler, *store.Store) {
	t.Helper()
	return resultsGitHubAnswering(t, repos, held, defaultBranch, func(base, head string) (int, string) {
		if deletedBranch != noDeletedBranch && base == deletedBranch {
			return http.StatusNotFound, ""
		}
		return http.StatusOK, compare(base, head)
	})
}

func resultsGitHubAnswering(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	answer func(base, head string) (int, string),
) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := resultsGitHubServed(t, repos, held, defaultBranch, answer)
	return handler, database
}

func resultsGitHubServed(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	answer func(base, head string) (int, string),
	routes ...gitHubRoute,
) (http.Handler, *store.Store, *server) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, resultsGitHubOptions(t, repos, held, defaultBranch, answer, routes...))
	return handler, database, served
}

func standingResultsClock(served *server) *clocktest.Fake {
	stamps := clocktest.New(time.Now().UTC().Truncate(time.Second))
	served.resultsClock = stamps.Now
	return stamps
}

type gitHubRoute struct {
	pattern string
	handler http.HandlerFunc
}

var fixtureAppKey = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

func fixtureAppPEM(t testing.TB) string {
	t.Helper()
	pemText, err := fixtureAppKey()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	return pemText
}

func resultsGitHubOptions(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	answer func(base, head string) (int, string),
	routes ...gitHubRoute,
) testServerOptions {
	t.Helper()
	options, _ := resultsGitHubCountedOptions(t, repos, held, defaultBranch, answer, routes...)
	return options
}

func resultsGitHubCountedOptions(
	t *testing.T,
	repos, held map[string]bool,
	defaultBranch string,
	answer func(base, head string) (int, string),
	routes ...gitHubRoute,
) (testServerOptions, *githubtest.Counter) {
	t.Helper()
	pemText := fixtureAppPEM(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if !repos[r.PathValue("owner")+"/"+r.PathValue("repo")] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("owner") + "/" + r.PathValue("repo")
		if !repos[name] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		// GitHub's id of the repository (testPullIDs), so a default-repository write over this
		// fake records it for the project as production does (recordProjectRepository).
		repositoryID, _ := testPullIDs(name, 0)
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, repositoryID, name, defaultBranch)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		if held != nil && !held[sha] {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, sha)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		status, comparison := answer(base, head)
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		fmt.Fprintf(w, `{"status":%q}`, comparison)
	})
	if commitPulls := "GET /repos/{owner}/{repo}/commits/{sha}/pulls"; !slices.ContainsFunc(routes, func(route gitHubRoute) bool { return route.pattern == commitPulls }) {
		mux.HandleFunc(commitPulls, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[]`) })
	}
	for _, route := range routes {
		mux.HandleFunc(route.pattern, route.handler)
	}
	upstream := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	return testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: upstream.URL(),
	}, upstream
}

var ciReadKinds = []githubtest.Kind{githubtest.CheckRuns, githubtest.CheckSuites, githubtest.Statuses,
	githubtest.Rollups, githubtest.GraphQLCheckSuites, githubtest.WorkflowRuns}

func requireNoCIReadOfGitHub(t *testing.T, counter *githubtest.Counter, what string) {
	t.Helper()
	if problems := ciReadProblems(counter); len(problems) != 0 {
		t.Fatalf("%s: %s", what, strings.Join(problems, "; "))
	}
}

func probeGitHubOf(t *testing.T, served *server, repo string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	if _, err := served.deps.GitHub.RepositoryToken(t.Context(), owner, name); err != nil {
		t.Fatalf("the server's GitHub client could not reach its GitHub for a token of %s: %v", repo, err)
	}
}

// A result at a commit the repository of the check's issue does not hold is refused, and
// nothing of it is stored. The one answer that proves absence is GitHub's 422 whose message
// begins `No commit found for SHA`, so a commit of the right shape that the repository never
// held — a mistyped head, a commit of a branch nobody pushed — never becomes a row a reader
// takes for the real head.
func TestResultAtACommitTheRepositoryDoesNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHubHolding(t, map[string]bool{"acme/widgets": true},
		map[string]bool{headCommit: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESQ", "acme/widgets", "Unknown commit")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	refused := recordResult(t, handler, issue.Key, resultBody("k1", "pass", nearHeadCommit, nil))
	code, text := refusalOf(t, refused)
	if refused.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("a result at a commit the repository does not hold: status=%d body=%s",
			refused.Code, refused.Body.String())
	}
	if !strings.Contains(text, nearHeadCommit) || !strings.Contains(text, "acme/widgets") {
		t.Fatalf("the refusal reads %q, want the commit %s and the repository acme/widgets named",
			text, nearHeadCommit)
	}

	if results := checkOf(t, readResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the refused check holds %+v, want no result", results)
	}
	if events := resultEventsOn(t, database, issue.Key); events != 0 {
		t.Fatalf("the check's issue holds %d result.recorded events, want none", events)
	}
}

func resultEventsOn(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and type = 'result.recorded'
	`, key).Scan(&count); err != nil {
		t.Fatalf("count %s's result.recorded events: %v", key, err)
	}
	return count
}

// A result at a commit the repository does hold is stored, as every result was before the
// commit was asked about at all: the row stands under its check and the event is on the
// check's issue.
func TestResultAtACommitTheRepositoryHoldsIsStored(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHubHolding(t, map[string]bool{"acme/widgets": true},
		map[string]bool{headCommit: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESY", "acme/widgets", "Held commit")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("a result at a commit the repository holds: status=%d body=%s",
			recorded.Code, recorded.Body.String())
	}
	stored := decodeBody[recordedResult](t, recorded)
	if stored.Result.CommitSHA != headCommit {
		t.Fatalf("the stored result is at %s, want %s", stored.Result.CommitSHA, headCommit)
	}
	results := checkOf(t, readResults(t, handler, issue.Key), "k1").Results
	if len(results) != 1 || results[0].ID != stored.Result.ID {
		t.Fatalf("k1's results = %+v, want the one result %s", results, stored.Result.ID)
	}
	if events := resultEventsOn(t, database, issue.Key); events != 1 {
		t.Fatalf("the check's issue holds %d result.recorded events, want one", events)
	}
}

// A check whose issue resolves to a repository the App is not installed on refuses nothing:
// the installation lookup answers 404, so no token is minted and the commit is never asked
// about, which says only that Dispatch cannot tell whether the commit is held. The result is
// stored although the fixture's GitHub holds no such commit anywhere, and the check compares
// with nothing for that reason, since nothing can teach Dispatch that repository's heads
// either.
func TestResultAtAnUnreadableRepositoryIsStoredAndComparesWithNothing(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHubHolding(t, map[string]bool{"acme/widgets": true},
		map[string]bool{headCommit: true}, func(string, string) string { return "diverged" })
	hidden := issueInRepository(t, handler, "RESZ", "acme/hidden", "Unreadable")
	uploadDocument(t, handler, "/api/v1/issues/"+hidden.Key, "verification.md", twoChecks)

	recorded := recordResult(t, handler, hidden.Key, resultBody("k1", "pass", nearHeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("a result of a repository the App cannot read: status=%d body=%s",
			recorded.Code, recorded.Body.String())
	}
	stored := decodeBody[recordedResult](t, recorded)
	read := readResults(t, handler, hidden.Key)
	comparedNothing(t, read, "k1", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
	stands := standsAt(t, read, "k1", stored.Result.ID,
		"a result of a repository the App cannot read", model.CommitUnknown, false)
	if stands.Reason != model.ReasonRepositoryUnreadable {
		t.Fatalf("a result of a repository the App cannot read is unknown for %q, want %q",
			stands.Reason, model.ReasonRepositoryUnreadable)
	}
	if events := resultEventsOn(t, database, hidden.Key); events != 1 {
		t.Fatalf("the check's issue holds %d result.recorded events, want one", events)
	}
}

type linkedGitHub struct {
	mu                                 sync.Mutex
	held                               map[string][]string
	pulls                              map[string]string
	merged                             map[string]linkedMerge
	heads                              map[string]int
	branches                           map[string][]string
	exactBranches                      map[string]string
	uninstalled                        []string
	unminted                           []string
	mintStatus                         int
	mintBody                           string
	failing                            []string
	sealed                             []string
	refusing                           []string
	rateLimited                        []string
	erroring                           []string
	hidden                             []string
	stateReads, readThroughs, compares map[string]int
	served                             []string
}

type linkedMerge struct {
	title, headRef, headSHA, base, mergeCommit, mergedAt string
}

const linkedReadUpdatedAt = "2126-11-01T00:00:00Z"

func (merge linkedMerge) serve(w http.ResponseWriter, repo, number string) {
	n, err := strconv.Atoi(number)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	repositoryID, pullID := testPullIDs(repo, n)
	repository := map[string]any{"id": repositoryID, "full_name": repo}
	body, err := json.Marshal(map[string]any{
		"id": pullID, "number": n, "title": merge.title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%s", repo, number),
		"user":     map[string]any{"login": "alice"}, "labels": []any{},
		"state": "closed", "merged": true, "merged_at": merge.mergedAt, "merge_commit_sha": merge.mergeCommit,
		"created_at": "2026-11-13T00:00:00Z", "updated_at": linkedReadUpdatedAt,
		"head": map[string]any{"ref": merge.headRef, "sha": merge.headSHA, "repo": repository},
		"base": map[string]any{"ref": merge.base, "repo": repository},
	})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func (g *linkedGitHub) counts(repo string) (stateReads, readThroughs int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stateReads[repo], g.readThroughs[repo]
}

func (g *linkedGitHub) compareReads(repo string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.compares[repo]
}

func (g *linkedGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.served)
}

const rateLimitWait = time.Minute

func linkedRepositoriesGitHub(t *testing.T, linked *linkedGitHub) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := linkedRepositoriesGitHubWith(t, linked, testServerOptions{})
	return handler, database
}

func linkedRepositoriesGitHubWith(t *testing.T, linked *linkedGitHub, options testServerOptions) (http.Handler, *store.Store, Deps) {
	t.Helper()
	pemText := fixtureAppPEM(t)
	linked.stateReads, linked.readThroughs, linked.compares = map[string]int{}, map[string]int{}, map[string]int{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		if slices.Contains(linked.uninstalled, repo) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		id := 77
		if slices.Contains(linked.unminted, repo) {
			id = 78
		}
		fmt.Fprintf(w, `{"id":%d,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`, id)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "78" {
			w.WriteHeader(linked.mintStatus)
			fmt.Fprint(w, linked.mintBody)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		if slices.Contains(linked.hidden, repo) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryIDOf(repo), repo)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/{branch...}", func(w http.ResponseWriter, r *http.Request) {
		repo, branch := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("branch")
		head := linked.exactBranches[repo+":"+branch]
		if head == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, "refs/heads/"+branch, head)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		repo, sha := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")
		if slices.Contains(linked.failing, repo) {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"message":"Service Unavailable"}`)
			return
		}
		if slices.Contains(linked.sealed, repo) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
			return
		}
		if !slices.Contains(linked.held[repo], sha) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, sha)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		repo, number := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("number")
		linked.mu.Lock()
		linked.stateReads[repo]++
		linked.mu.Unlock()
		switch {
		case slices.Contains(linked.refusing, repo):
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
			return
		case slices.Contains(linked.rateLimited, repo):
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", strconv.Itoa(int(rateLimitWait/time.Second)))
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
			return
		case slices.Contains(linked.erroring, repo):
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		key := repo + "#" + number
		linked.mu.Lock()
		merge, full := linked.merged[key]
		linked.mu.Unlock()
		switch linked.pulls[key] {
		case "open":
			fmt.Fprintf(w, `{"number":%s,"state":"open","merged":false,"merged_at":null}`, number)
		case "merged":
			if full {
				merge.serve(w, repo, number)
				return
			}
			fmt.Fprintf(w, `{"number":%s,"state":"closed","merged":true,"merged_at":"2026-11-14T00:00:00Z"}`, number)
		case "closed":
			fmt.Fprintf(w, `{"number":%s,"state":"closed","merged":false,"merged_at":null}`, number)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		linked.mu.Lock()
		linked.readThroughs[repo]++
		linked.mu.Unlock()
		number, heads := linked.heads[repo+"@"+r.PathValue("sha")]
		if !heads {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprintf(w, `[{"number":%d,"title":"The second half of the work","body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"open","merged":false,"updated_at":"2026-11-14T00:00:00Z",
			"head":{"ref":"work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
			number, repo, number, r.PathValue("sha"), repo, repo)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		linked.mu.Lock()
		linked.compares[repo]++
		linked.mu.Unlock()
		switch {
		case !slices.Contains(linked.held[repo], head):
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		case slices.Contains(linked.branches[repo+":"+base], head):
			fmt.Fprint(w, `{"status":"behind"}`)
		default:
			fmt.Fprint(w, `{"status":"diverged"}`)
		}
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP, Record: func(r *http.Request) {
		linked.mu.Lock()
		linked.served = append(linked.served, r.Method+" "+r.URL.Path)
		linked.mu.Unlock()
	}})
	options.app = &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}
	options.githubAPIBase = upstream
	handler, database, deps, _ := newRegisteredTestServer(t, options)
	return handler, database, deps
}

// An issue whose work spans two repositories links the pull request of the second one, and a
// result at that pull request's head names a commit of a repository the issue does not resolve
// to. Such a commit is taken when the issue's external links name an open or merged pull request
// of the repository that holds it, and refused as before when they do not. The issue's own
// repository is asked first, and its links are read only when GitHub does not say that
// repository holds the commit: when GitHub proves it does not, and when the read of it fails.
// The read-through after the write reads the repository that holds the commit, so the linked
// repository's pull request is learned from that repository.
//
// Each row links the issue to its own set of pull requests and records one result. The rows
// run in order on one issue, each in a subtest of its own, so a row that fails does not stop
// the rows after it.
func TestResultAtACommitOfARepositoryTheIssueLinksAPullRequestIn(t *testing.T) {
	t.Parallel()
	const linkedCommit = "7777777777777777777777777777777777777777"
	const (
		openPull   = "https://github.com/acme/tools/pull/7"
		mergedPull = "https://github.com/acme/tools/pull/9"
		closedPull = "https://github.com/acme/tools/pull/8"
	)
	linked := &linkedGitHub{
		held: map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {linkedCommit}},
		pulls: map[string]string{
			"acme/tools#7": "open", "acme/tools#8": "closed", "acme/tools#9": "merged", "acme/sealed#5": "open",
		},
		heads:       map[string]int{"acme/tools@" + linkedCommit: 7},
		uninstalled: []string{"acme/elsewhere"},
		sealed:      []string{"acme/sealed"},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELK", "acme/widgets", "Work in two repositories")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	for _, row := range []struct {
		name        string
		links       []string
		commit      string
		refused     bool
		readThrough string
		stateReads  int
	}{
		{
			name:   "a commit only a repository the issue does not link holds is refused",
			commit: linkedCommit, refused: true,
		},
		{
			name:  "the same commit is taken once the issue links an open pull request of its repository",
			links: []string{openPull}, commit: linkedCommit,
			readThrough: "acme/tools", stateReads: 1,
		},
		{
			name:  "a merged pull request of that repository counts as an open one does",
			links: []string{mergedPull}, commit: linkedCommit,
			readThrough: "acme/tools", stateReads: 1,
		},
		{
			name:  "the repository of a pull request that closed without a merge does not count",
			links: []string{closedPull}, commit: linkedCommit, refused: true,
			stateReads: 1,
		},
		{
			name:  "a commit of the issue's own repository is taken as before, with no link read",
			links: []string{openPull}, commit: headCommit,
			readThrough: "acme/widgets",
		},
		{
			name:  "a commit neither repository holds is refused, naming both",
			links: []string{openPull}, commit: nearHeadCommit, refused: true,
			stateReads: 1,
		},
		{
			name:  "a link to a pull request GitHub answers 404 for lets no unheld commit through",
			links: []string{"https://github.com/acme/tools/pull/404"}, commit: nearHeadCommit, refused: true,
			stateReads: 1,
		},
		{
			name:  "a link to a pull request of a repository the App is not installed on lets no unheld commit through",
			links: []string{"https://github.com/acme/elsewhere/pull/3"}, commit: nearHeadCommit, refused: true,
		},
		{
			name:  "a link to a pull request of a repository whose commits the App cannot read lets no unheld commit through",
			links: []string{"https://github.com/acme/sealed/pull/5"}, commit: nearHeadCommit, refused: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			linkPullRequests(t, handler, issue.Key, row.links...)
			eventsBefore := resultEventsOn(t, database, issue.Key)
			toolsReadsBefore, toolsAsksBefore := linked.counts("acme/tools")
			_, widgetsAsksBefore := linked.counts("acme/widgets")

			recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", row.commit, nil))

			toolsReads, toolsAsks := linked.counts("acme/tools")
			_, widgetsAsks := linked.counts("acme/widgets")
			stored := resultEventsOn(t, database, issue.Key) - eventsBefore
			if row.refused {
				code, _ := refusalOf(t, recorded)
				if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
					t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
				}
				if stored != 0 {
					t.Errorf("the refused result appended %d result.recorded events, want none", stored)
				}
			} else {
				if recorded.Code != http.StatusCreated {
					t.Fatalf("status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
				}
				if stored != 1 {
					t.Errorf("the stored result appended %d result.recorded events, want one", stored)
				}
			}
			if got := toolsReads - toolsReadsBefore; got != row.stateReads {
				t.Errorf("the record read the state of %d linked pull requests, want %d", got, row.stateReads)
			}
			asked := map[string]int{"acme/tools": toolsAsks - toolsAsksBefore, "acme/widgets": widgetsAsks - widgetsAsksBefore}
			for repo, asks := range asked {
				want := 0
				if repo == row.readThrough {
					want = 1
				}
				if asks != want {
					t.Errorf("the read-through asked %s %d times, want %d", repo, asks, want)
				}
			}
		})
	}

	var heads int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pull_request_heads where repo = 'acme/tools' and number = 7 and head_sha = $1
	`, linkedCommit).Scan(&heads); err != nil {
		t.Fatalf("read the pull request the read-through stored: %v", err)
	}
	if heads != 1 {
		t.Fatalf("pull_request_heads holds %d rows of acme/tools#7 at %s, want the one the read-through learned", heads, linkedCommit)
	}
}

// A pull request the issue links, open or merged, in a repository the issue does not resolve to
// is one of the heads its `before_merge` checks compare their results with, as a pull request
// attributed to the issue is (delivery.Attributor.HeadsAttributedTo). The link is matched to the stored
// row by the row's repository and number, so the head the row holds is the head the read uses,
// however a push moved it. A result at that head stands at it; a push that moves the head
// leaves that result at another commit, as it does in the issue's own repository; and a result
// at the new head stands at the new head. A linked pull request that closed without a merge is
// no head. A link to a pull request of the issue's own repository adds nothing, since the
// attribution alone decides which pull requests of that repository are the issue's.
func TestAResultAtTheHeadOfALinkedPullRequestFollowsThatHead(t *testing.T) {
	t.Parallel()
	const (
		linkedCommit = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a"
		movedCommit  = "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
		closedCommit = "7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c"
		ownCommit    = "7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d"
	)
	linked := &linkedGitHub{
		held: map[string][]string{
			"acme/widgets": {ownCommit},
			"acme/tools":   {linkedCommit, movedCommit, closedCommit},
		},
		pulls: map[string]string{"acme/tools#7": "open", "acme/tools#8": "closed"},
		heads: map[string]int{"acme/tools@" + linkedCommit: 7},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELH", "acme/widgets", "Heads in two repositories")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue.Key,
		"https://github.com/acme/tools/pull/7",
		"https://github.com/acme/tools/pull/8",
		"https://github.com/acme/widgets/pull/9")
	writeHead(t, database, "acme/tools", 8, closedCommit, "closed", "")
	writeHead(t, database, "acme/widgets", 9, ownCommit, "open", "")

	first := recordStored(t, handler, issue.Key, "k1", linkedCommit)
	stands := standsAt(t, readResults(t, handler, issue.Key), "k1", first.ID,
		"a result at the head of the linked open pull request", model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Kind != model.CheckBasisPullRequest || basis.Repo != "acme/tools" ||
		basis.Commit != linkedCommit || basis.PullRequest == nil || *basis.PullRequest != 7 {
		t.Fatalf("a result at the head of the linked open pull request stands at %+v, want acme/tools#7 at %s", basis, linkedCommit)
	}

	writeHead(t, database, "acme/tools", 7, movedCommit, "open", "")
	linked.mu.Lock()
	delete(linked.heads, "acme/tools@"+linkedCommit)
	linked.heads["acme/tools@"+movedCommit] = 7
	linked.mu.Unlock()
	standsAt(t, readResults(t, handler, issue.Key), "k1", first.ID,
		"a result at the linked pull request's old head", model.CommitOtherCommit, false)
	moved := recordStored(t, handler, issue.Key, "k1", movedCommit)
	standsAt(t, readResults(t, handler, issue.Key), "k1", moved.ID,
		"a result at the linked pull request's new head", model.CommitAtBasis, false)

	closed := recordStored(t, handler, issue.Key, "k1", closedCommit)
	own := recordStored(t, handler, issue.Key, "k1", ownCommit)
	read := readResults(t, handler, issue.Key)
	for _, basis := range checkOf(t, read, "k1").ComparedWith {
		if basis.Commit == closedCommit || basis.Commit == ownCommit {
			t.Fatalf("k1 compares with %+v, want neither %s nor %s", checkOf(t, read, "k1").ComparedWith, closedCommit, ownCommit)
		}
	}
	standsAt(t, read, "k1", closed.ID,
		"a result at the head of the linked pull request that closed without a merge", model.CommitOtherCommit, false)
	standsAt(t, read, "k1", own.ID,
		"a result at the head of a linked pull request of the issue's own repository", model.CommitOtherCommit, false)
}

// A branch check's result at the merge commit of a pull request its issue links in a second
// repository is compared with the branches of that repository, which holds the commit, and not
// with those of the repository the issue resolves to: asked there, GitHub answers the compare
// read 404 for a commit that repository does not hold, and the result would read unknown for
// good. The record stores the repository it found the commit in beside the result, and only
// for such a result: a result at a commit of the issue's own repository stores none and is
// compared there only where Dispatch holds an own merge of the work.
//
// An after_merge check ignores a merge into the linked repository's side branch, even where
// Dispatch has a permanent yes for the result commit on that branch.
func TestABranchChecksResultAtALinkedPullRequestsMergeCommitIsComparedInThatRepository(t *testing.T) {
	t.Parallel()
	const (
		toolsMerge       = "8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a"
		integrationMerge = "8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b"
		ownMerge         = "8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c"
	)
	linked := &linkedGitHub{
		held: map[string][]string{
			"acme/widgets": {ownMerge},
			"acme/tools":   {toolsMerge, integrationMerge},
		},
		pulls: map[string]string{"acme/tools#9": "merged", "acme/tools#10": "merged"},
		merged: map[string]linkedMerge{
			"acme/tools#9": {title: "The work", headRef: "work", headSHA: headCommit, base: "main",
				mergeCommit: toolsMerge, mergedAt: "2026-11-20T12:00:00Z"},
			"acme/tools#10": {title: "The integration work", headRef: "integration", headSHA: newHeadCommit, base: "integration/x",
				mergeCommit: integrationMerge, mergedAt: "2026-11-21T12:00:00Z"},
		},
		branches: map[string][]string{
			"acme/widgets:main":        {ownMerge},
			"acme/tools:main":          {toolsMerge},
			"acme/tools:integration/x": {integrationMerge},
		},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	trunk := issueInRepository(t, handler, "RELB", "acme/widgets", "Merged into the second repository's trunk").Key
	uploadDocument(t, handler, "/api/v1/issues/"+trunk, "verification.md", afterMergeAndDefaultChecks)
	integration := issueOfProject(t, handler, "RELB", "Merged into the second repository's integration branch",
		afterMergeAndDefaultChecks)
	linkPullRequests(t, handler, trunk, "https://github.com/acme/tools/pull/9")
	writeHeadOnBase(t, database, "acme/tools", 9, headCommit, "merged", "", "main")
	writeHeadOnBase(t, database, "acme/tools", 10, newHeadCommit, "merged", "", "integration/x")

	linkedAfter := recordStored(t, handler, trunk, "k4", toolsMerge)
	linkedDefault := recordStored(t, handler, trunk, "k5", toolsMerge)
	own := recordStored(t, handler, trunk, "k4", ownMerge)
	if repo := storedCommitRepo(t, database, linkedAfter); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the result at the linked merge commit stored commit_repo %v, want acme/tools", repo)
	}
	if repo := storedCommitRepo(t, database, own); repo != nil {
		t.Fatalf("the result at a commit of the issue's own repository stored commit_repo %q, want none", *repo)
	}

	toolsBefore, widgetsBefore := linked.compareReads("acme/tools"), linked.compareReads("acme/widgets")
	read := readResults(t, handler, trunk)
	stands := standsAt(t, read, "k4", linkedAfter.ID,
		"an after_merge result at the merge commit of the linked pull request", model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Kind != model.CheckBasisBranch || basis.Branch != "main" ||
		basis.Repo != "acme/tools" {
		t.Fatalf("the after_merge result at the linked merge commit stands at %+v, want the branch main of acme/tools", basis)
	}
	standsAt(t, read, "k5", linkedDefault.ID,
		"a default_branch result at the merge commit of the linked pull request", model.CommitAtBasis, false)
	ownStands := standsAt(t, read, "k4", own.ID,
		"an after_merge result at a commit of the issue's own trunk with no own merge", model.CommitOtherCommit, false)
	if ownStands.Basis != nil {
		t.Fatalf("the own result stands at %+v, want no basis without an own merge", ownStands)
	}
	if compared := checkOf(t, read, "k4").ComparedWith; len(compared) != 2 || compared[0].Branch != "main" ||
		compared[0].Repo != "" || compared[0].MergeCommit != "" || compared[1].Repo != "acme/tools" ||
		compared[1].Branch != "main" || compared[1].MergeCommit != toolsMerge {
		t.Fatalf("the after_merge check compared with %+v, want own main without a merge and linked main at its merge", compared)
	}
	if stood := checkOf(t, read, "k5").PassStands; stood.Answer != model.PassStandsYes {
		t.Fatalf("the default_branch check answers pass_stands %+v, want yes", stood)
	}
	if got := linked.compareReads("acme/tools") - toolsBefore; got != 0 {
		t.Errorf("the refreshed merge already seeded its branch, but the read asked GitHub %d times", got)
	}
	if got := linked.compareReads("acme/widgets") - widgetsBefore; got != 0 {
		t.Errorf("the read made %d compare reads of acme/widgets, want 0", got)
	}

	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merged_at = $1::text::timestamptz
		where repo = 'acme/tools' and number = 10`, linked.merged["acme/tools#10"].mergedAt); err != nil {
		t.Fatal(err)
	}
	linkPullRequests(t, handler, trunk, "https://github.com/acme/tools/pull/9", "https://github.com/acme/tools/pull/10")
	withSide := readResults(t, handler, trunk)
	standsAt(t, withSide, "k4", linkedAfter.ID, "a later linked merge into a side branch", model.CommitAtBasis, false)
	if got := checkOf(t, withSide, "k4").ComparedWith; len(got) != 2 || got[1].Repo != "acme/tools" ||
		got[1].Branch != "main" || got[1].MergeCommit != toolsMerge {
		t.Fatalf("after the linked side merge, compared with %+v, want linked main at %s", got, toolsMerge)
	}
	linkPullRequests(t, handler, trunk, "https://github.com/acme/tools/pull/9")
	linkPullRequests(t, handler, integration, "https://github.com/acme/tools/pull/10")

	onIntegration := recordStored(t, handler, integration, "k4", integrationMerge)
	offTrunk := recordStored(t, handler, integration, "k5", integrationMerge)
	read = readResults(t, handler, integration)
	comparedNothing(t, read, "k4", model.ReasonNotMerged, model.PassStandsNo)
	standsAt(t, read, "k4", onIntegration.ID, "a result at a side-only linked merge", model.CommitOtherCommit, false)
	standsAt(t, read, "k5", offTrunk.ID,
		"a default_branch result at a commit only the linked integration branch carries", model.CommitOtherCommit, false)
}

// An after-merge check waits for this work's merge, even when the repository's default branch
// carries one result commit already. With no merge, it asks no branch-commit question.
func TestAfterMergeResultWithNoPullRequestWaitsForAMerge(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	handler, _ := resultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		calls.Add(1)
		if base == "main" && head == mergeCommit {
			return "behind"
		}
		return "diverged"
	})
	issue := issueInRepository(t, handler, "RESM", "acme/widgets", "Merged results")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	onTrunk := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", mergeCommit, nil)))
	offTrunk := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", strayCommit, nil)))
	before := calls.Load()
	if before != 0 {
		t.Fatalf("recording a result made %d compare calls, want none", before)
	}
	read := readResults(t, handler, issue.Key)
	comparedNothing(t, read, "k2", model.ReasonNotMerged, model.PassStandsNo)
	standsAt(t, read, "k2", onTrunk.Result.ID, "a trunk result before this work merged", model.CommitOtherCommit, false)
	standsAt(t, read, "k2", offTrunk.Result.ID, "an unmerged-branch result before this work merged", model.CommitOtherCommit, false)
	if spent := calls.Load() - before; spent != 0 {
		t.Fatalf("an issue without a merge asked %d branch questions, want none", spent)
	}
	readResults(t, handler, issue.Key)
	if spent := calls.Load() - before; spent != 0 {
		t.Fatalf("a second read without a merge asked %d branch questions, want none", spent)
	}
}

func TestAfterMergeResultWaitsForADefaultBranchMerge(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		calls.Add(1)
		if base == "integration/x" && head == integrationCommit {
			return "behind"
		}
		return "diverged"
	})
	issue := issueInRepository(t, handler, "RESM", "acme/widgets", "Merged into an integration branch")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", afterMergeAndDefaultChecks)
	writeKnownMergeOnBase(t, database, "acme/widgets", 41, headCommit, issue.Key, "integration/x", integrationCommit)

	onBase := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k4", "pass", integrationCommit, nil)))
	offBase := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k4", "pass", strayCommit, nil)))
	trunk := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k5", "pass", integrationCommit, nil)))

	read := readResults(t, handler, issue.Key)
	comparedNothing(t, read, "k4", model.ReasonNotMerged, model.PassStandsNo)
	standsAt(t, read, "k4", onBase.Result.ID, "a result on the side branch", model.CommitOtherCommit, false)
	standsAt(t, read, "k4", offBase.Result.ID, "a result on neither branch", model.CommitOtherCommit, false)
	if compared := checkOf(t, read, "k5").ComparedWith; len(compared) != 1 || compared[0].Branch != "main" {
		t.Fatalf("the default-branch check compared with %+v, want main alone", compared)
	}
	standsAt(t, read, "k5", trunk.Result.ID,
		"a default-branch result at a commit only the integration branch holds", model.CommitOtherCommit, false)
	if stood := checkOf(t, read, "k5").PassStands; stood.Answer != model.PassStandsNo {
		t.Fatalf("the default-branch check answers pass_stands %+v, want no", stood)
	}
	before := calls.Load()
	readResults(t, handler, issue.Key)
	if spent := calls.Load(); before != 0 || spent != 0 {
		t.Fatalf("reading a side-only merge made %d then %d compare calls, want none", before, spent-before)
	}
}

// A default_branch check can follow work from an integration branch to its default-branch landing.
func TestDefaultBranchResultStaysOnTheTrunkForAnIssueMergedElsewhere(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		switch {
		case base == "integration/x" && head == integrationCommit:
			return "behind"
		case base == "main" && head == mergeCommit:
			return "behind"
		}
		return "diverged"
	})
	issue := issueInRepository(t, handler, "RESJ", "acme/widgets", "Trunk check of an integration-branch issue")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", afterMergeAndDefaultChecks)
	writeKnownMergeOnBase(t, database, "acme/widgets", 42, headCommit, issue.Key, "integration/x", integrationCommit)
	writeKnownBranchLanding(t, database, 142, "integration/x", "main", integrationCommit, mergeCommit)

	onIntegration := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k5", "pass", integrationCommit, nil)))
	onTrunk := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k5", "pass", mergeCommit, nil)))

	read := readResults(t, handler, issue.Key)
	standsAt(t, read, "k5", onIntegration.Result.ID,
		"a default-branch result at a commit only the branch the issue merged into holds",
		model.CommitOtherCommit, false)
	standsAt(t, read, "k5", onTrunk.Result.ID,
		"a default-branch result at a commit the default branch holds", model.CommitAtBasis, false)
}

// An open issue does not borrow its neighbour's merge. Its after-merge check compares with
// nothing even where main carries one of its result commits.
func TestAfterMergeResultDoesNotBorrowANeighboursMerge(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		switch {
		case base == "main" && head == mergeCommit:
			return "behind"
		case base == "integration/x" && head == integrationCommit:
			return "behind"
		}
		return "diverged"
	})
	neighbour := issueInRepository(t, handler, "RESP", "acme/widgets", "Merged into an integration branch")
	issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESP", "title": "Still open", "spec": "A spec\n"}, "alice"))
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	writeHeadOnBase(t, database, "acme/widgets", 43, newHeadCommit, "merged", neighbour.Key, "integration/x")
	writeHead(t, database, "acme/widgets", 44, headCommit, "open", issue.Key)

	onTrunk := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", mergeCommit, nil)))
	onNeighboursBranch := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", integrationCommit, nil)))

	read := readResults(t, handler, issue.Key)
	standsAt(t, read, "k2", onTrunk.Result.ID,
		"an after-merge result of an issue Dispatch holds no merge of, at a default-branch commit",
		model.CommitOtherCommit, false)
	standsAt(t, read, "k2", onNeighboursBranch.Result.ID,
		"an after-merge result of an issue Dispatch holds no merge of, at a commit only another issue's integration branch holds",
		model.CommitOtherCommit, false)
	comparedNothing(t, read, "k2", model.ReasonNotMerged, model.PassStandsNo)
}

// A merged row with no base branch leaves its merge requirement unknown. The actual default
// branch is still named; a result on it is unknown, while a result off it is at another commit.
func TestAfterMergeResultWaitsWhenTheMergedRowNamesNoBaseBranch(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHubWithDefaultBranch(t, map[string]bool{"acme/widgets": true}, nil, "trunk",
		func(base, head string) string {
			if base == "trunk" && head == mergeCommit {
				return "behind"
			}
			return "diverged"
		})
	issue := issueInRepository(t, handler, "RESV", "acme/widgets", "Merged before the base branch was carried")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	writeHeadOnBase(t, database, "acme/widgets", 45, headCommit, "merged", issue.Key, "")

	onTrunk := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", mergeCommit, nil)))
	offTrunk := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", strayCommit, nil)))

	read := readResults(t, handler, issue.Key)
	if compared := checkOf(t, read, "k2").ComparedWith; len(compared) != 1 || compared[0].Branch != "trunk" {
		t.Fatalf("the after-merge check compared with %+v, want the resolved default branch trunk", compared)
	}
	standsAt(t, read, "k2", onTrunk.Result.ID,
		"an after-merge result of an issue whose merged row names no base branch, at a commit the default branch carries",
		model.CommitUnknown, false)
	standsAt(t, read, "k2", offTrunk.Result.ID,
		"an after-merge result of an issue whose merged row names no base branch, at a commit no branch carries",
		model.CommitOtherCommit, false)
}

// Where the App cannot read the check's issue's repository, the check compares with nothing
// for that reason and its results are unknown. An issue that resolves to no repository at all
// is the other kind of nothing: there is no pull request and no branch, so its results stand
// at another commit and no pass of them stands.
func TestAfterMergeResultIsUnknownWhenTheAppCannotReadTheRepository(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{}, func(string, string) string { return "behind" })
	createTestProject(t, handler, "RESU")
	setDefaultRepository(t, handler, "RESU", "acme/hidden")
	issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESU", "title": "Unreadable", "spec": "A spec\n"}, "alice"))
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	writeHeadOnBase(t, database, "acme/hidden", 70, headCommit, "merged", issue.Key, "")

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", mergeCommit, nil)))
	read := readResults(t, handler, issue.Key)
	comparedNothing(t, read, "k2", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
	stands := standsAt(t, read, "k2", recorded.Result.ID,
		"a result of a repository the App cannot read", model.CommitUnknown, false)
	if stands.Reason != model.ReasonRepositoryUnreadable {
		t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonRepositoryUnreadable)
	}

	loose := createInteractionIssue(t, handler, "RESN", "No repository", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+loose.Key, "verification.md", twoChecks)
	none := decodeBody[recordedResult](t, recordResult(t, handler, loose.Key, resultBody("k2", "pass", mergeCommit, nil)))
	looseRead := readResults(t, handler, loose.Key)
	comparedNothing(t, looseRead, "k2", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
	standsAt(t, looseRead, "k2", none.Result.ID,
		"a result of an issue with no repository", model.CommitOtherCommit, false)
}

// If this test fails because it is brittle, delete it.
func TestAfterMergeResultUsesTheGitHubDefaultBranch(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	handler, database := resultsGitHubWithDefaultBranch(t, map[string]bool{"acme/widgets": true}, nil, "trunk",
		func(base, head string) string {
			calls.Add(1)
			if base == "trunk" && head == mergeCommit || base == "main" && head == integrationCommit {
				return "behind"
			}
			return "diverged"
		})
	issue := issueInRepository(t, handler, "RESB", "acme/widgets", "Work in a repository whose default branch is trunk")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", afterMergeAndDefaultChecks)
	writeKnownMergeOnBase(t, database, "acme/widgets", 46, headCommit, issue.Key, "trunk", mergeCommit)
	writeKnownMergeOnBase(t, database, "acme/widgets", 146, newHeadCommit, issue.Key, "main", integrationCommit)

	onBase := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k4", "pass", integrationCommit, nil)))
	onTrunk := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k4", "pass", mergeCommit, nil)))
	onNeither := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k4", "pass", strayCommit, nil)))
	trunkCheck := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k5", "pass", integrationCommit, nil)))

	read := readResults(t, handler, issue.Key)
	standsAt(t, read, "k4", onBase.Result.ID, "a result at the newer main merge", model.CommitOtherCommit, false)
	onTrunkStands := standsAt(t, read, "k4", onTrunk.Result.ID,
		"an after-merge result at a commit on the repository's default branch", model.CommitAtBasis, false)
	if onTrunkStands.Basis == nil || onTrunkStands.Basis.Branch != "trunk" || onTrunkStands.Basis.MergeCommit != mergeCommit {
		t.Fatalf("that result stands at %+v, want trunk at %s", onTrunkStands.Basis, mergeCommit)
	}
	standsAt(t, read, "k4", onNeither.Result.ID,
		"an after-merge result at a commit on neither branch", model.CommitOtherCommit, false)
	standsAt(t, read, "k5", trunkCheck.Result.ID,
		"a default-branch result at a commit only the integration branch holds", model.CommitOtherCommit, false)
	before := calls.Load()
	readResults(t, handler, issue.Key)
	if spent := calls.Load() - before; spent != 0 {
		t.Fatalf("a second read made %d compare calls, want none (every answer is stored)", spent)
	}
}

// Both ancestry and branch membership are needed, but a merge commit already contains itself.
func TestAfterMergeResultOfAnIssueMergedIntoTheTrunkSpendsOneCompareReadACommit(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		calls.Add(1)
		if base == "main" && head == mergeCommit {
			return "behind"
		}
		return "diverged"
	})
	issue := issueInRepository(t, handler, "RESO", "acme/widgets", "Merged into the trunk")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	writeKnownMergeOnBase(t, database, "acme/widgets", 47, headCommit, issue.Key, "main", mergeCommit)

	landed := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", mergeCommit, nil)))
	stray := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", strayCommit, nil)))

	before := calls.Load()
	read := readResults(t, handler, issue.Key)
	standsAt(t, read, "k2", landed.Result.ID,
		"an after-merge result of an issue merged into the trunk, at a commit the trunk carries",
		model.CommitAtBasis, false)
	standsAt(t, read, "k2", stray.Result.ID,
		"an after-merge result of an issue merged into the trunk, at a commit no branch carries",
		model.CommitOtherCommit, false)
	if spent := calls.Load() - before; spent != 2 {
		t.Fatalf("one read of two result commits made %d compare calls, want one for each commit", spent)
	}
}

func TestDefaultBranchResultUsesTheLandingOfADeletedSideBranch(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHubWithDeletedBranch(t, map[string]bool{"acme/widgets": true}, nil,
		"main", "integration/x", func(base, head string) string {
			if base == "main" && head == mergeCommit {
				return "behind"
			}
			return "diverged"
		})
	issue := issueInRepository(t, handler, "RESD2", "acme/widgets", "Merged into a branch since deleted")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", afterMergeAndDefaultChecks)
	recordMerge(t, database, "acme/widgets", 48, issue.Key, "integration/x")
	writeKnownBranchLanding(t, database, 148, "integration/x", "main", baseMergeCommit, mergeCommit)

	onTrunk := recordStored(t, handler, issue.Key, "k5", mergeCommit)
	merge := recordStored(t, handler, issue.Key, "k5", baseMergeCommit)
	onNeither := recordStored(t, handler, issue.Key, "k5", strayCommit)

	read := readResults(t, handler, issue.Key)
	standsAt(t, read, "k5", onTrunk.ID, "a result at the default-branch landing", model.CommitAtBasis, false)
	standsAt(t, read, "k5", merge.ID, "a result at the deleted branch's merge", model.CommitOtherCommit, false)
	standsAt(t, read, "k5", onNeither.ID, "a result at a commit neither branch carried", model.CommitOtherCommit, false)
}

// A stored merge's branch yes survives loss of GitHub access. It places that merge commit, but
// cannot place a newer result with no stored answer, so the check's newest decision is unknown.
func TestAfterMergeResultStandsAtAStoredBranchAnswerWhileTheAppCannotReadTheRepository(t *testing.T) {
	t.Parallel()
	repos := map[string]bool{"acme/widgets": true}
	handler, database, served := resultsGitHubServed(t, repos, nil, "main",
		func(base, head string) (int, string) {
			if !repos["acme/widgets"] {
				return http.StatusNotFound, ""
			}
			if base == "main" && head == mergeCommit {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	stamps := standingResultsClock(served)
	issue := issueInRepository(t, handler, "RESD3", "acme/widgets", "Merged, then the App lost the repository")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	recordMerge(t, database, "acme/widgets", 51, issue.Key, "main")

	merge := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", baseMergeCommit, nil)))
	stray := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", strayCommit, nil)))

	ctx := context.Background()
	resolved := stamps.Now()
	served.branches.DefaultBranchOf(ctx, served.deps.GitHub, served.branchWrite(), "acme/widgets", resolved)
	delete(repos, "acme/widgets")
	branch, access := served.branches.DefaultBranchOf(ctx, served.deps.GitHub, served.branchWrite(), "acme/widgets", resolved.Add(delivery.BranchCommitStaleAfter))
	if branch != "main" || access != delivery.RepositoryUnseen {
		t.Fatalf("the default branch after the App lost the repository = %q, read=%v; want main and %v",
			branch, access, delivery.RepositoryUnseen)
	}
	stamps.Set(resolved.Add(delivery.BranchCommitStaleAfter))

	read := readResults(t, handler, issue.Key)
	stands := standsAt(t, read, "k2", merge.Result.ID,
		"an after-merge result at the merge commit of a repository the App can no longer read",
		model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.Branch != "main" {
		t.Fatalf("the merge commit stands at %+v, want the default branch main", stands.Basis)
	}
	if compared := checkOf(t, read, "k2").ComparedWith; len(compared) != 1 ||
		compared[0].Branch != "main" || compared[0].MergeCommit != baseMergeCommit {
		t.Fatalf("the unreadable repository compared with %+v, want its known default-branch merge alone", compared)
	}
	if stood := checkOf(t, read, "k2").PassStands; stood.Answer != model.PassStandsUnknown || stood.Reason != "not_placed" {
		t.Fatalf("the check answers pass_stands %+v, want unknown: its newer result could not be placed", stood)
	}
	unplaced := standsAt(t, read, "k2", stray.Result.ID,
		"an after-merge result at a commit nothing is stored for, the App having lost the repository",
		model.CommitUnknown, false)
	if unplaced.Reason != model.ReasonRepositoryUnreadable {
		t.Fatalf("that result is unknown for %q, want %q", unplaced.Reason, model.ReasonRepositoryUnreadable)
	}
}

// A stored branch yes cannot tell Dispatch which branch is the default.
// If this test fails because it is brittle, delete it.
func TestAfterMergeResultIsUnknownWithNoDefaultBranchNamed(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESD4", "acme/hidden", "Merged, the repository never read")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	recordMerge(t, database, "acme/hidden", 52, issue.Key, "integration/x")

	merge := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", baseMergeCommit, nil)))
	stray := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", strayCommit, nil)))

	read := readResults(t, handler, issue.Key)
	comparedNothing(t, read, "k2", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
	for _, result := range []recordedResult{merge, stray} {
		unplaced := standsAt(t, read, "k2", result.Result.ID, "no default branch named", model.CommitUnknown, false)
		if unplaced.Reason != model.ReasonRepositoryUnreadable {
			t.Fatalf("that result is unknown for %q, want %q", unplaced.Reason, model.ReasonRepositoryUnreadable)
		}
	}
}

func TestAfterMergeResultIsUnknownWithNoGitHubReader(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	if deps.GitHub != nil {
		t.Fatalf("the fixture holds a GitHub client, want the deployment that holds no App key")
	}
	issue := issueInRepository(t, handler, "RESD5", "acme/widgets", "Merged, no App key")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	recordMerge(t, database, "acme/widgets", 53, issue.Key, "integration/x")
	writeBranchAnswer(t, database, "acme/widgets", "integration/x", strayCommit, false)

	merge := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", baseMergeCommit, nil)))
	stray := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", strayCommit, nil)))
	read := readResults(t, handler, issue.Key)
	comparedNothing(t, read, "k2", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
	for _, result := range []recordedResult{merge, stray} {
		unplaced := standsAt(t, read, "k2", result.Result.ID, "no GitHub reader", model.CommitUnknown, false)
		if unplaced.Reason != model.ReasonRepositoryUnreadable {
			t.Fatalf("that result is unknown for %q, want %q", unplaced.Reason, model.ReasonRepositoryUnreadable)
		}
	}
}

// A failed compare against the default branch must not be cached as a negative result.
func TestAfterMergeResultIsUnknownWhenTheDefaultBranchCompareFails(t *testing.T) {
	t.Parallel()
	var compares atomic.Int64
	handler, database := resultsGitHubAnswering(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(_, _ string) (int, string) {
			compares.Add(1)
			return http.StatusInternalServerError, ""
		})
	issue := issueInRepository(t, handler, "RESG", "acme/widgets", "A default-branch compare that GitHub failed")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	writeKnownMergeOnBase(t, database, "acme/widgets", 49, headCommit, issue.Key, "main", mergeCommit)

	stray := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", strayCommit, nil)))

	before := compares.Load()
	read := readResults(t, handler, issue.Key)
	stands := standsAt(t, read, "k2", stray.Result.ID,
		"an after-merge result whose default-branch compare failed", model.CommitUnknown, false)
	if stands.Reason != model.ReasonReadFailed {
		t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
	}
	if stood := checkOf(t, read, "k2").PassStands; stood.Answer != model.PassStandsUnknown {
		t.Fatalf("the check answers pass_stands %+v, want unknown", stood)
	}
	if spent := compares.Load() - before; spent != 1 {
		t.Fatalf("the first read made %d compare calls, want one", spent)
	}

	before = compares.Load()
	read = readResults(t, handler, issue.Key)
	standsAt(t, read, "k2", stray.Result.ID, "the same result read again", model.CommitUnknown, false)
	if spent := compares.Load() - before; spent != 1 {
		t.Fatalf("the second read made %d compare calls, want one: a failed compare is not cached", spent)
	}
}

// A `before_merge` check whose issue resolves to no repository has nothing to compare with, and
// that is a fact about the work: no pass of it stands, and it is no unknown. A repository the App
// reads is the contrast: with no head stored the check compares with nothing too, and a head makes
// that commit a basis. A repository Dispatch cannot see is the third case, whose results are
// unknown (TestResultAtAnUnreadableRepositoryIsStoredAndComparesWithNothing).
//
// The two issues are read beside each other on one server, each in a project of its own and
// each in a repository no other reads: none, and acme/widgets.
func TestBeforeMergeResultIsUnknownWhenDispatchCannotSeeTheRepository(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })

	t.Run("an issue that resolves to no repository", func(t *testing.T) {
		t.Parallel()
		loose := createInteractionIssue(t, handler, "RESL", "No repository", "A spec\n")
		uploadDocument(t, handler, "/api/v1/issues/"+loose.Key, "verification.md", twoChecks)
		none := decodeBody[recordedResult](t, recordResult(t, handler, loose.Key, resultBody("k1", "pass", headCommit, nil)))
		looseRead := readResults(t, handler, loose.Key)
		comparedNothing(t, looseRead, "k1", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
		standsAt(t, looseRead, "k1", none.Result.ID,
			"a pre-merge result of an issue with no repository", model.CommitOtherCommit, false)
	})

	t.Run("the contrast, a repository the App reads", func(t *testing.T) {
		t.Parallel()
		seen := issueInRepository(t, handler, "RESV", "acme/widgets", "Readable")
		uploadDocument(t, handler, "/api/v1/issues/"+seen.Key, "verification.md", twoChecks)
		adrift := decodeBody[recordedResult](t, recordResult(t, handler, seen.Key, resultBody("k1", "pass", headCommit, nil)))
		adriftRead := readResults(t, handler, seen.Key)
		comparedNothing(t, adriftRead, "k1", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
		standsAt(t, adriftRead, "k1", adrift.Result.ID,
			"a pre-merge result heading no pull request of a readable repository", model.CommitOtherCommit, false)
		writeHead(t, database, "acme/widgets", 31, newHeadCommit, "open", seen.Key)
		atHead := decodeBody[recordedResult](t, recordResult(t, handler, seen.Key, resultBody("k1", "pass", newHeadCommit, nil)))
		standsAt(t, readResults(t, handler, seen.Key), "k1", atHead.Result.ID,
			"a pre-merge result at the open head", model.CommitAtBasis, false)
	})
}

// The same unknown, with a second repository in play: Dispatch reads one of the two, and the
// commit a result of the unreadable repository's issue names is the head of an open pull
// request of the readable one, attributed to the readable repository's own issue. That head
// says nothing about the unreadable repository — Dispatch sees none of its pull requests, so
// it cannot know what that commit is there — so that result stays unknown and is never placed
// at another commit, while the readable issue's own result at the same commit stands at its
// head.
func TestBeforeMergeResultStaysUnknownAtAnotherRepositorysHead(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	seen := issueInRepository(t, handler, "RESY", "acme/widgets", "Readable")
	hidden := issueInRepository(t, handler, "RESZ", "acme/hidden", "Unreadable")
	uploadDocument(t, handler, "/api/v1/issues/"+seen.Key, "verification.md", twoChecks)
	uploadDocument(t, handler, "/api/v1/issues/"+hidden.Key, "verification.md", twoChecks)

	writeHead(t, database, "acme/widgets", 41, headCommit, "open", seen.Key)

	elsewhere := decodeBody[recordedResult](t, recordResult(t, handler, hidden.Key, resultBody("k1", "pass", headCommit, nil)))
	standsAt(t, readResults(t, handler, hidden.Key), "k1", elsewhere.Result.ID,
		"a pre-merge result of acme/hidden's issue at acme/widgets' head, which Dispatch cannot see at all",
		model.CommitUnknown, false)
	atHead := decodeBody[recordedResult](t, recordResult(t, handler, seen.Key, resultBody("k1", "pass", headCommit, nil)))
	standsAt(t, readResults(t, handler, seen.Key), "k1", atHead.Result.ID,
		"acme/widgets' own result at that head", model.CommitAtBasis, false)
}

// Recording a result at a commit that is the head of no pull request Dispatch has an event
// for reads GitHub through the App and stores every pull request it names, so the result
// stands at that head without a webhook ever arriving.
func TestRecordingAResultReadsThroughToAPullRequestDispatchHasNoEventFor(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			pemText := fixtureAppPEM(t)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
			})
			mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
			})
			mux.HandleFunc("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"id":%d,"full_name":"acme/widgets","default_branch":"main"}`, testRepositoryIDOf("acme/widgets"))
			})
			var issueKey string
			mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				pull := openPullAt(12, issueKey)("acme/widgets", headCommit)
				if state == "merged" {
					pull = strings.Replace(pull, `"state":"open","merged":false`,
						fmt.Sprintf(`"state":"closed","merged":true,"merged_at":"2026-11-05T07:15:08Z","merge_commit_sha":%q`, strings.Repeat("d", 40)), 1)
				}
				fmt.Fprint(w, pull)
			})
			mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `[]`)
			})
			upstream := httptest.NewServer(mux)
			testcleanup.Add(t, upstream.Close)
			handler, database, _ := newTestServer(t, testServerOptions{
				app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
				githubAPIBase: upstream.URL,
			})
			createTestProject(t, handler, "REST")
			setDefaultRepository(t, handler, "REST", "acme/widgets")
			issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "REST", "title": "Read through", "spec": "A spec\n"}, "alice"))
			issueKey = issue.Key
			writeMergeWindowRepository(t, database, "main")
			waiting := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "REST", "title": "Waits for the merge", "blocked_by": []string{issue.Key}}, "alice"))
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

			recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
			var storedIssue *string
			var stored string
			if err := database.Pool.QueryRow(context.Background(), `
				select issue_key, state from pull_request_heads where repo = 'acme/widgets' and number = 12
			`).Scan(&storedIssue, &stored); err != nil {
				t.Fatalf("read the pull request the read-through stored: %v", err)
			}
			if storedIssue == nil || *storedIssue != issue.Key || stored != state {
				t.Fatalf("the read-through stored issue=%v state=%q, want %s %s", storedIssue, stored, issue.Key, state)
			}
			if state == "merged" {
				if told := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, waiting.Key, model.IssueEligibilityChangedEventType); told != 1 {
					t.Fatalf("the merge that the read-through stored told %s %d times that its blocker moved, want once", waiting.Key, told)
				}
				return
			}
			standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
				"a result at a head the read-through learned", model.CommitAtBasis, false)
		})
	}
}

// The same case at the surface a reviewer reads: a pull request of acme/gadgets whose title
// names acme/widgets' issue before its own. The attribution takes the first held candidate of
// the first source that names an issue (delivery's attributionCandidates and attributionHeld), and
// both keys are in the title, one source, so the head the read-through learns is attributed to
// the check's own issue and the result stands at it, although the title names another
// repository's issue first. Judged through the route, which is where a reviewer's approval
// condition is actually read.
func TestAResultAtTheHeadOfAPullRequestTitledAfterAnotherRepositorysIssueStandsAtIt(t *testing.T) {
	t.Parallel()
	pemText := fixtureAppPEM(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	var title string
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		repoID, pullID := testPullIDs(repo, 33)
		fmt.Fprintf(w, `[{"id":%d,"number":33,"title":%q,"body":"","html_url":"https://github.com/%s/pull/33",
			"state":"open","merged":false,"updated_at":"2026-01-02T00:00:00Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, title, repo, headCommit, repoID, repo, repoID, repo)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	upstream := httptest.NewServer(mux)
	testcleanup.Add(t, upstream.Close)
	handler, _, _ := newTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: upstream.URL,
	})

	elsewhere := issueInRepository(t, handler, "RESW", "acme/widgets", "Another repository's issue")
	own := issueInRepository(t, handler, "RESG", "acme/gadgets", "This repository's issue")
	title = elsewhere.Key + ": the other repository's issue, and " + own.Key + " (this one)"
	uploadDocument(t, handler, "/api/v1/issues/"+own.Key, "verification.md", twoChecks)

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, own.Key, resultBody("k1", "pass", headCommit, nil)))
	standsAt(t, readResults(t, handler, own.Key), "k1", recorded.Result.ID,
		"a result at the head of "+own.Key+"'s own pull request, whose title names "+elsewhere.Key+" first",
		model.CommitAtBasis, false)
}

// The answer to a record carries the moment the row was written, not the zero time: created_at
// is a declared field of the contract, and a reader takes it for when the run happened.
func TestRecordedResultAnswersTheTimeItWasStored(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESA", "Stored at", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	if recorded.Result.CreatedAt.IsZero() {
		t.Fatalf("the record's answer carries created_at %s, want the moment the row was written", recorded.Result.CreatedAt)
	}
	var stored time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select created_at from check_results where id = $1::uuid`, recorded.Result.ID).Scan(&stored); err != nil {
		t.Fatalf("read the stored result: %v", err)
	}
	if !recorded.Result.CreatedAt.Equal(stored) {
		t.Fatalf("the record's answer carries created_at %s, want the row's %s", recorded.Result.CreatedAt, stored)
	}
	if read := checkOf(t, readResults(t, handler, issue.Key), "k1").Results; len(read) != 1 || !read[0].CreatedAt.Equal(stored) {
		t.Fatalf("the results read carries %+v, want the one result at %s", read, stored)
	}
}

// R4: a child's pull request is never one of the heads a root check is compared with. A child
// proving its parent's check records the result on the child, and the head of the child's own
// pull request answers for nothing on the parent's tab. What stands there is the parent's own
// result at a head of the parent's own pull request.
func TestChildsResultAgainstAnAncestorsCheckStandsAtNoBasisAtTheChildsHead(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	parent := issueInRepository(t, handler, "RESX", "acme/widgets", "Parent")
	uploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESX", "title": "Child", "parent": parent.Key, "force": true}, "alice"))
	writeHead(t, database, "acme/widgets", 21, headCommit, "open", child.Key)
	writeHead(t, database, "acme/widgets", 22, newHeadCommit, "open", parent.Key)

	fromChild := decodeBody[recordedResult](t, recordResult(t, handler, child.Key, resultBody("k1", "pass", headCommit, nil)))
	fromParent := decodeBody[recordedResult](t, recordResult(t, handler, parent.Key, resultBody("k1", "pass", newHeadCommit, nil)))

	read := readResults(t, handler, parent.Key)
	if compared := checkOf(t, read, "k1").ComparedWith; len(compared) != 1 || compared[0].Commit != newHeadCommit {
		t.Fatalf("the parent's check compared with %+v, want the parent's own head %s alone", compared, newHeadCommit)
	}
	standsAt(t, read, "k1", fromChild.Result.ID,
		"the child's result at the child's own head", model.CommitOtherCommit, false)
	standsAt(t, read, "k1", fromParent.Result.ID,
		"the parent's own result at the parent's own head", model.CommitAtBasis, false)
}

// The same rule where the child has a repository of its own. The read-through asks GitHub
// about the repository the check's issue resolves to and no other, so the child's own pull
// request is never learned, and the child's result stands at no head on the parent's tab
// although GitHub would name a pull request for that commit in the child's repository.
func TestChildsResultInItsOwnRepositoryStandsAtNoBasisOnTheParentsTab(t *testing.T) {
	t.Parallel()
	pemText := fixtureAppPEM(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	var childKey string
	var askedParent, askedChild atomic.Bool
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("repo") != "gadgets" {
			askedParent.Store(true)
			fmt.Fprint(w, `[]`)
			return
		}
		askedChild.Store(true)
		fmt.Fprintf(w, `[{"number":31,"title":%q,"body":"","html_url":"https://github.com/acme/gadgets/pull/31",
			"state":"open","merged":false,"updated_at":"2026-01-01T00:00:00Z",
			"head":{"ref":"legion/child","sha":%q},"base":{"ref":"main","repo":{"full_name":"acme/gadgets"}}}]`, childKey+" work", headCommit)
	})
	upstream := httptest.NewServer(mux)
	testcleanup.Add(t, upstream.Close)
	handler, database, _ := newTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: upstream.URL,
	})
	createTestProject(t, handler, "RESR")
	setDefaultRepository(t, handler, "RESR", "acme/widgets")
	parent := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESR", "title": "Parent", "spec": "A spec\n"}, "alice"))
	uploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESR", "title": "Child", "parent": parent.Key, "force": true}, "alice"))
	childKey = child.Key
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
		map[string]any{"repo": "acme/gadgets"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("give the child its own repository: status=%d body=%s", response.Code, response.Body.String())
	}

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, child.Key, resultBody("k1", "pass", headCommit, nil)))

	if !askedParent.Load() {
		t.Fatalf("the read-through never asked the repository the check's issue resolves to")
	}
	if askedChild.Load() {
		t.Fatalf("the read-through asked the recording issue's own repository, which R4 rules out")
	}
	var stored int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pull_request_heads where repo = 'acme/gadgets'
	`).Scan(&stored); err != nil {
		t.Fatalf("count the pull requests stored for the child's repository: %v", err)
	}
	if stored != 0 {
		t.Fatalf("the read-through stored %d pull requests of the child's repository, want none", stored)
	}
	standsAt(t, readResults(t, handler, parent.Key), "k1", recorded.Result.ID,
		"the child's result at its own repository's head", model.CommitOtherCommit, false)
}

type commitPullsFake struct {
	mu            sync.Mutex
	asked         map[string]int
	answer        func(repo, sha string) string
	commitList    func(repo, number string) string
	requests      int
	forks         map[string]bool
	names         map[string]string
	gone          map[string]bool
	servesCommits bool
	commitReads   map[string]int
}

func (f *commitPullsFake) fork(repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forks[repo] = true
}

func (f *commitPullsFake) renamed(repo, current string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.names[repo] = current
}

func (f *commitPullsFake) goneAt(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gone[sha] = true
}

func (f *commitPullsFake) holdsCommits() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.servesCommits = true
}

func (f *commitPullsFake) commitAsks(sha string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commitReads[sha]
}

func (f *commitPullsFake) serveCommit(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	f.mu.Lock()
	served, gone := f.servesCommits, f.gone[sha]
	if served {
		f.commitReads[sha]++
	}
	f.mu.Unlock()
	switch {
	case !served:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	case gone:
		writeNoCommitFound(w, sha)
	default:
		fmt.Fprint(w, sha)
	}
}

func writeNoCommitFound(w http.ResponseWriter, sha string) {
	w.WriteHeader(http.StatusUnprocessableEntity)
	fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
}

func (f *commitPullsFake) serveRepository(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	f.mu.Lock()
	name, fork := f.names[repo], f.forks[repo]
	// GitHub keeps a repository's id across a rename: both names answer the id of the name the
	// fixtures gave it first (testPullIDs), so a default-repository write records it.
	key := repo
	for old, current := range f.names {
		if strings.EqualFold(current, repo) {
			key = old
		}
	}
	f.mu.Unlock()
	if name == "" {
		name = repo
	}
	repositoryID, _ := testPullIDs(key, 0)
	fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main","fork":%t}`, repositoryID, name, fork)
}

func (f *commitPullsFake) listsCommits(body func(repo, number string) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commitList = body
}

func (f *commitPullsFake) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *commitPullsFake) record(*http.Request) {
	f.mu.Lock()
	f.requests++
	f.mu.Unlock()
}

func (f *commitPullsFake) serveCommitList(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	list := f.commitList
	f.mu.Unlock()
	if list == nil {
		fmt.Fprint(w, `[]`)
		return
	}
	fmt.Fprint(w, list(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("number")))
}

func (f *commitPullsFake) answers(body func(repo, sha string) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answer = body
}

func (f *commitPullsFake) asks(repo string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[repo]
}

func (f *commitPullsFake) serveCommitPulls(w http.ResponseWriter, r *http.Request) {
	repo, sha := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")
	f.mu.Lock()
	f.asked[repo]++
	answer, gone := f.answer, f.gone[sha]
	f.mu.Unlock()
	switch {
	case gone:
		writeNoCommitFound(w, sha)
	case answer == nil:
		fmt.Fprint(w, `[]`)
	default:
		fmt.Fprint(w, f.originalIDs(answer(repo, sha)))
	}
}

// originalIDs gives every id body names under a renamed repository's new name the id of the
// original repository, as GitHub keeps a repository's id across a rename: a pull of the new name
// is the same repository's, so its repository id, and the pull id built on it (testPullID), are
// the original name's, the id the project recorded.
func (f *commitPullsFake) originalIDs(body string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for original, current := range f.names {
		if strings.EqualFold(original, current) {
			continue
		}
		body = strings.ReplaceAll(body, fmt.Sprintf(`"id":%d`, testRepositoryIDOf(current)),
			fmt.Sprintf(`"id":%d`, testRepositoryIDOf(original)))
	}
	return body
}

func openPullAt(number int, issueKey string) func(repo, sha string) string {
	return func(repo, sha string) string {
		repositoryID, pullID := testPullIDs(repo, number)
		return fmt.Sprintf(`[{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, number, issueKey+" the work", repo, number, sha, repositoryID, repo, repositoryID, repo)
	}
}

func behindPullAt(number int, issueKey, head, baseRepo string) func(repo, sha string) string {
	return func(repo, _ string) string {
		base := baseRepo
		if base == "" {
			base = repo
		}
		repositoryID, pullID := testPullIDs(base, number)
		return fmt.Sprintf(`[{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, number, issueKey+" the work", base, number, head, repositoryID, base, repositoryID, base)
	}
}

func heardPullRequestEvent(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into applied_deliveries (delivery_id, effect) values ($1, 'pull_request_head')
	`, fmt.Sprintf("heard-%s-%d", t.Name(), time.Now().UnixNano())); err != nil {
		t.Fatalf("record a pull_request delivery the intake applied: %v", err)
	}
}

func readThroughGitHub(t *testing.T, repos ...string) (http.Handler, *store.Store, *server, *commitPullsFake) {
	t.Helper()
	standIn := newReadThroughStandIn(t, repos...)
	handler, database, served := standIn.process(t, nil)
	return handler, database, served, standIn.fake
}

type readThroughStandIn struct {
	pem, upstream string
	fake          *commitPullsFake
	records       *listenerCIRig
}

func newReadThroughStandIn(t *testing.T, repos ...string) readThroughStandIn {
	t.Helper()
	return newReadThroughStandInWithChecks(t, nil, repos...)
}

func newReadThroughStandInWithChecks(t *testing.T, checks http.HandlerFunc, repos ...string) readThroughStandIn {
	t.Helper()
	installed := map[string]bool{}
	for _, repo := range repos {
		installed[repo] = true
	}
	fake := &commitPullsFake{
		asked: map[string]int{}, forks: map[string]bool{}, names: map[string]string{},
		gone: map[string]bool{}, commitReads: map[string]int{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if !installed[r.PathValue("owner")+"/"+r.PathValue("repo")] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", fake.serveRepository)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", fake.serveCommit)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", fake.serveCommitPulls)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", fake.serveCommitList)
	var records *listenerCIRig
	if checks != nil {
		mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", checks)
		records = newListenerCIRig(t)
	}
	return readThroughStandIn{
		pem:      fixtureAppPEM(t),
		upstream: githubtest.Server(t, githubtest.Spec{Record: fake.record, Handle: mux.ServeHTTP}),
		fake:     fake,
		records:  records,
	}
}

func (s readThroughStandIn) process(t *testing.T, database *store.Store) (http.Handler, *store.Store, *server) {
	t.Helper()
	options := testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: s.pem},
		githubAPIBase: s.upstream,
		store:         database,
	}
	if s.records != nil {
		options.stagedCI, options.ciRecords = true, s.records.reader
	}
	handler, database, _, served := newRegisteredTestServer(t, options)
	return handler, database, served
}

func forgetCommitPullReads(t *testing.T, served *server) {
	t.Helper()
	served.commitPulls = delivery.CommitPullReads{}
	if _, err := served.deps.System.Pool.Exec(t.Context(), `delete from commit_pull_reads`); err != nil {
		t.Fatalf("forget the answered reads every process holds: %v", err)
	}
}

// INFRA-1240 at the surface a reviewer reads. A `before_merge` result is recorded at a commit
// no pull request carries yet: GitHub names none, so the record's own read-through stores no
// head row, the check compares with nothing and the result stands at another commit. The pull
// request is opened at that head a moment later and nothing tells Dispatch — this Dispatch has
// applied no GitHub `pull_request` delivery within the last day, so it takes no event to arrive
// (delivery.PullRequestEventsArrive), the reconcile's head pass only re-reads rows that already
// exist, and the record's read-through has run once and will not run again — so the read of the
// results asks GitHub itself, and the result stands at that head.
func TestAResultStandsAtItsCommitOnceAPullRequestOpensThere(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
	issue := issueInRepository(t, handler, "RESO", "acme/widgets", "Opened after the record")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	var heads int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from pull_request_heads where repo = 'acme/widgets'`).Scan(&heads); err != nil {
		t.Fatalf("count the stored pull request heads: %v", err)
	}
	if heads != 0 {
		t.Fatalf("recording at a commit GitHub names no pull request for stored %d head rows, want none", heads)
	}
	first := readResults(t, handler, issue.Key)
	comparedNothing(t, first, "k1", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
	standsAt(t, first, "k1", recorded.Result.ID,
		"a result at a commit no pull request carries", model.CommitOtherCommit, false)

	fake.answers(openPullAt(91, issue.Key))
	forgetCommitPullReads(t, served)

	read := readResults(t, handler, issue.Key)
	stands := standsAt(t, read, "k1", recorded.Result.ID,
		"a result at the head of a pull request opened after it was recorded, which the read of the results learned from GitHub",
		model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.PullRequest == nil || *stands.Basis.PullRequest != 91 ||
		stands.Basis.LearnedAt == nil {
		t.Fatalf("the result stands at %+v, want pull request 91 with the time Dispatch learned its head", stands.Basis)
	}
	if stood := checkOf(t, read, "k1").PassStands; stood.Answer != model.PassStandsYes {
		t.Fatalf("the check answers pass_stands %+v, want yes", stood)
	}
}

// The bound on that read. Two reads in a row, while GitHub still names no pull request for the
// commit, spend one read-through between them: the Verification tab refetches an issue's results
// on every result.recorded, and a tab left open would otherwise spend a GitHub call per result
// per refetch for ever, since nothing about such a commit is ever stored
// (delivery.CommitPullReadStaleAfter).
// If this test fails because it is brittle, delete it.
func TestTwoResultReadsSpendOneReadThroughOfACommit(t *testing.T) {
	t.Parallel()
	handler, _, _, fake := readThroughGitHub(t, "acme/widgets")
	issue := issueInRepository(t, handler, "RESC", "acme/widgets", "Bounded")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	spent := fake.asks("acme/widgets")

	for _, read := range []string{"first", "second"} {
		standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
			"the "+read+" read of a result at a commit no pull request carries", model.CommitOtherCommit, false)
	}
	if asked := fake.asks("acme/widgets") - spent; asked != 1 {
		t.Fatalf("two reads in a row asked GitHub for the commit's pull requests %d times, want 1", asked)
	}
}

// What the read never spends a GitHub call on. A repository Dispatch cannot see is the
// unknown answer whatever GitHub would say about the commit, so it is not read through at
// all, and a commit that already heads a pull request attributed to the check's own issue is
// answered from that row, so neither the record nor the read asks GitHub anything.
func TestAResultsReadReadsThroughNeitherAnUnseenRepositoryNorAKnownHead(t *testing.T) {
	t.Parallel()
	handler, database, _, fake := readThroughGitHub(t, "acme/widgets")
	hidden := issueInRepository(t, handler, "RESJ", "acme/hidden", "Unreadable")
	seen := issueInRepository(t, handler, "RESK", "acme/widgets", "Readable")
	uploadDocument(t, handler, "/api/v1/issues/"+hidden.Key, "verification.md", twoChecks)
	uploadDocument(t, handler, "/api/v1/issues/"+seen.Key, "verification.md", twoChecks)
	fake.answers(openPullAt(92, hidden.Key))

	unreadable := decodeBody[recordedResult](t, recordResult(t, handler, hidden.Key, resultBody("k1", "pass", headCommit, nil)))
	standsAt(t, readResults(t, handler, hidden.Key), "k1", unreadable.Result.ID,
		"a result of a repository Dispatch cannot see", model.CommitUnknown, false)
	if asked := fake.asks("acme/hidden"); asked != 0 {
		t.Fatalf("acme/hidden's pull requests were asked for %d times, want none: Dispatch sees none of that repository", asked)
	}

	writeHead(t, database, "acme/widgets", 71, newHeadCommit, "open", seen.Key)
	known := decodeBody[recordedResult](t, recordResult(t, handler, seen.Key, resultBody("k1", "pass", newHeadCommit, nil)))
	standsAt(t, readResults(t, handler, seen.Key), "k1", known.Result.ID,
		"a result at a head Dispatch already holds", model.CommitAtBasis, false)
	if asked := fake.asks("acme/widgets"); asked != 0 {
		t.Fatalf("acme/widgets' pull requests were asked for %d times, want none: the stored head row answers", asked)
	}
}

// What a superseded result costs: one GitHub call, once, and not again while the answer stands.
// A check with two results — the newer at the head of a pull request Dispatch holds, the earlier
// at a commit it holds none for — is the state a push past a recorded head leaves behind. The
// superseded commit heads no row Dispatch keeps, so the first read asks GitHub about it, and
// GitHub answers by naming the pull request at the head it has now: an answer about that commit
// that stands until something opens a pull request at it. So the pair is held off for
// delivery.CommitPullSettledFor and no read inside that span asks again
// (delivery.CommitPullReads.Settle, api/results_comparison.go's readThroughHead); without that, a
// tab left open would spend the call again every delivery.CommitPullReadStaleAfter for as long
// as the result is read.
// If this test fails because it is brittle, delete it.
func TestASupersededResultsCommitIsAskedOfGitHubOnceAndNotAgainWithinTheSpan(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
	stamps := standingResultsClock(served)
	issue := issueInRepository(t, handler, "RESP", "acme/widgets", "Pushed past")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	superseded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	writeHead(t, database, "acme/widgets", 97, newHeadCommit, "open", issue.Key)
	newest := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", newHeadCommit, nil)))

	fake.answers(behindPullAt(97, issue.Key, newHeadCommit, ""))
	forgetCommitPullReads(t, served)

	for _, read := range []struct {
		name  string
		asked int
	}{{"first", 1}, {"second", 0}} {
		spent := fake.asks("acme/widgets")
		answered := readResults(t, handler, issue.Key)
		standsAt(t, answered, "k1", superseded.Result.ID,
			"the "+read.name+" read of the result a later push left behind", model.CommitOtherCommit, false)
		standsAt(t, answered, "k1", newest.Result.ID,
			"the "+read.name+" read of the newest result, at the head Dispatch holds",
			model.CommitAtBasis, false)
		if asked := fake.asks("acme/widgets") - spent; asked != read.asked {
			t.Fatalf("the %s read asked GitHub for the superseded commit's pull requests %d times, want %d",
				read.name, asked, read.asked)
		}
	}
	if served.commitPulls.Claim("acme/widgets", headCommit, stamps.Now().Add(delivery.CommitPullSettledFor-time.Nanosecond)) {
		t.Fatal("a claim of the superseded commit inside the settled span was granted, want it refused")
	}
}

// The settling is believed for a span and no longer. GitHub has answered about the commit —
// naming a pull request whose head is another commit — and a pull request opened later can
// still have its head at that commit, which no event tells Dispatch about. So the answer is
// held for delivery.CommitPullSettledFor and then asked again, and a settling kept for the
// life of the process would leave such a result standing at no basis for ever
// (dispatch://INFRA-1240, the round-3 review of pull request #2798).
//
// Four steps: the first read settles the pair, the second pull request opens at the commit, a
// read inside the span places the commit elsewhere and asks GitHub nothing, which is what
// bounds the cost, and a read past the span asks once and stands the result at its head.
func TestAPullRequestOpenedAtASettledCommitIsSeenOnceTheSpanEnds(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := readThroughGitHub(t, "acme/widgets")
	stamps := standingResultsClock(served)
	issue := issueInRepository(t, handler, "RESS", "acme/widgets", "Opened at a settled commit")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	pull := func(repo string, number int, branch, sha, title string) string {
		repositoryID, pullID := testPullIDs(repo, number)
		return fmt.Sprintf(`{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":%q,"sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}`,
			pullID, number, title, repo, number, branch, sha, repositoryID, repo, repositoryID, repo)
	}
	pushedPast := func(repo string) string {
		return pull(repo, 97, "legion/x", newHeadCommit, issue.Key+" the work")
	}

	fake.answers(func(repo, _ string) string { return "[" + pushedPast(repo) + "]" })
	standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"the read that settles the commit", model.CommitOtherCommit, false)

	fake.answers(func(repo, sha string) string {
		return "[" + pushedPast(repo) + "," + pull(repo, 98, "legion/y", sha, issue.Key+" the rest") + "]"
	})

	spent := fake.asks("acme/widgets")
	standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"the read inside the span, where no call is spent and the stored answer stands",
		model.CommitOtherCommit, false)
	if asked := fake.asks("acme/widgets") - spent; asked != 0 {
		t.Fatalf("the read inside the span asked GitHub %d times, want none", asked)
	}

	stamps.Advance(delivery.CommitPullSettledFor)
	spent = fake.asks("acme/widgets")
	standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"the read past the settled span, where a pull request has opened at the commit",
		model.CommitAtBasis, false)
	if asked := fake.asks("acme/widgets") - spent; asked != 1 {
		t.Fatalf("the read past the settled span asked GitHub %d times, want 1", asked)
	}
}

// What a child's result on its parent's tab costs: nothing. Its commit heads the child's own
// pull request, attributed to the child, so Dispatch has been told that commit's pull request
// and asking GitHub again teaches it nothing. The result stands at no basis of the parent's
// check by the rule itself, whatever GitHub answers (R4, api/results_comparison.go,
// readThroughHead).
func TestAChildsResultOnTheParentsTabAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
	parent := issueInRepository(t, handler, "RESN", "acme/widgets", "Parent")
	uploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESN", "title": "Child", "parent": parent.Key, "force": true}, "alice"))
	writeHead(t, database, "acme/widgets", 98, headCommit, "open", child.Key)

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, child.Key, resultBody("k1", "pass", headCommit, nil)))
	fake.answers(openPullAt(98, child.Key))
	forgetCommitPullReads(t, served)
	spent := fake.asks("acme/widgets")

	standsAt(t, readResults(t, handler, parent.Key), "k1", recorded.Result.ID,
		"the child's result at the child's own head", model.CommitOtherCommit, false)
	if asked := fake.asks("acme/widgets") - spent; asked != 0 {
		t.Fatalf("the read asked GitHub for the child's commit's pull requests %d times, want none", asked)
	}
}

// Eligibility is the (issue, commit) pair's, and never one result's. A check holds a result at
// the head of a pull request nothing told Dispatch of and a later result at a commit no pull
// request carries, and a sibling check holds one result, at that same head. Every check of
// the issue is compared with one list of heads (api/results_comparison.go, headBases), so a read
// the eligibility test skipped for one result must not stand as the answer for the rest: both
// results at the head stand at it, whichever check recorded them and whenever.
func TestEveryResultOfAnIssueAtAPullRequestsHeadStandsAtIt(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := readThroughGitHub(t, "acme/widgets")
	issue := issueInRepository(t, handler, "RESZ", "acme/widgets", "Two checks at one head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)

	atHead := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	sibling := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k3", "pass", headCommit, nil)))
	decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "fail", newHeadCommit, nil)))

	open := openPullAt(91, issue.Key)
	fake.answers(func(repo, sha string) string {
		if sha == headCommit {
			return open(repo, sha)
		}
		return `[]`
	})
	forgetCommitPullReads(t, served)

	read := readResults(t, handler, issue.Key)
	standsAt(t, read, "k3", sibling.Result.ID,
		"the sibling check's only result, at the pull request's head", model.CommitAtBasis, false)
	standsAt(t, read, "k1", atHead.Result.ID,
		"the earlier result of the check that has a later one elsewhere", model.CommitAtBasis, false)
}

// The same, where the later result is a child's. A child records against a check of its parent
// at the head of the child's own pull request, which Dispatch holds. The parent's own results
// sit at the parent's head, which it holds nothing for. The child's commit is eligible for no
// read — Dispatch keeps that row and asking GitHub teaches nothing — and the parent's commit
// is eligible for one, so the parent's results stand at the parent's head and the child's
// commit costs no call.
func TestAParentsResultsStandAtItsHeadThoughAChildRecordedOnTheSameCheck(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
	parent := issueInRepository(t, handler, "RESY", "acme/widgets", "Parent")
	uploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESY", "title": "Child", "parent": parent.Key, "force": true}, "alice"))

	atHead := decodeBody[recordedResult](t, recordResult(t, handler, parent.Key, resultBody("k1", "pass", headCommit, nil)))
	sibling := decodeBody[recordedResult](t, recordResult(t, handler, parent.Key, resultBody("k3", "pass", headCommit, nil)))
	writeHead(t, database, "acme/widgets", 98, newHeadCommit, "open", child.Key)
	decodeBody[recordedResult](t, recordResult(t, handler, child.Key, resultBody("k1", "pass", newHeadCommit, nil)))

	open := openPullAt(91, parent.Key)
	fake.answers(func(repo, sha string) string {
		if sha == headCommit {
			return open(repo, sha)
		}
		return `[]`
	})
	forgetCommitPullReads(t, served)
	spent := fake.asks("acme/widgets")

	read := readResults(t, handler, parent.Key)
	standsAt(t, read, "k3", sibling.Result.ID,
		"the sibling check's only result, at the parent's head", model.CommitAtBasis, false)
	standsAt(t, read, "k1", atHead.Result.ID,
		"the parent's result at the parent's head, beside the child's", model.CommitAtBasis, false)
	if asked := fake.asks("acme/widgets") - spent; asked != 1 {
		t.Errorf("the read asked GitHub %d times, want 1: the parent's head alone, since Dispatch keeps the child's row", asked)
	}
}

// A closed pull request at the commit holds no read off. Dispatch holds a row for a pull
// request closed without merging at the result's commit, and a new pull request is then
// opened from the same head while no event reaches Dispatch. The closed row is no basis and
// no pass of Dispatch's ever reads it again (delivery.ListStalePullRequestHeads), so counting
// it as a pull request Dispatch holds would leave the result standing at no basis for good.
// The read asks GitHub and the result stands at the new head.
func TestAClosedPullRequestsHeadDoesNotHoldOffTheReadThrough(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
	issue := issueInRepository(t, handler, "RESW", "acme/widgets", "Opened again from the same head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	writeHead(t, database, "acme/widgets", 90, headCommit, "closed", issue.Key)

	recorded := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"a result at the head of a closed pull request", model.CommitOtherCommit, false)

	fake.answers(openPullAt(91, issue.Key))
	forgetCommitPullReads(t, served)

	standsAt(t, readResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"a result at the head of a pull request opened after a closed one", model.CommitAtBasis, false)
}

// ?at=<commit> replaces what every check of the issue is compared with by the one commit the
// reader named, whatever each check's `when`, and makes no read of GitHub for it: the reader
// asked what the results say about one commit, and nothing about that question turns on what
// GitHub holds now. A value that is not a commit of 40 lowercase hex characters is refused.
func TestResultsReadAtACommitComparesEveryCheckWithThatCommit(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
	issue := issueInRepository(t, handler, "RESAT", "acme/widgets", "Read at a commit")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	writeHead(t, database, "acme/widgets", 62, headCommit, "open", issue.Key)

	atHead := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	merged := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k2", "pass", mergeCommit, nil)))

	fake.answers(openPullAt(93, issue.Key))
	forgetCommitPullReads(t, served)
	spent := fake.asks("acme/widgets")

	read := readResultsAt(t, handler, issue.Key, mergeCommit)
	for _, blockID := range []string{"k1", "k2"} {
		compared := checkOf(t, read, blockID).ComparedWith
		if len(compared) != 1 || compared[0].Kind != model.CheckBasisNamed || compared[0].Commit != mergeCommit {
			t.Fatalf("check %s compared with %+v, want the one commit %s the reader named", blockID, compared, mergeCommit)
		}
	}
	standsAt(t, read, "k1", atHead.Result.ID,
		"the pre-merge result, at its pull request's head and not at the commit the reader named",
		model.CommitOtherCommit, false)
	standsAt(t, read, "k2", merged.Result.ID,
		"the after-merge result, at the commit the reader named", model.CommitAtBasis, false)
	if stood := checkOf(t, read, "k1").PassStands; stood.Answer != model.PassStandsNo {
		t.Fatalf("the pre-merge check answers pass_stands %+v at that commit, want no", stood)
	}
	if stood := checkOf(t, read, "k2").PassStands; stood.Answer != model.PassStandsYes {
		t.Fatalf("the after-merge check answers pass_stands %+v at that commit, want yes", stood)
	}
	if asked := fake.asks("acme/widgets") - spent; asked != 0 {
		t.Fatalf("the read at one commit asked GitHub %d times, want none", asked)
	}

	for _, at := range []string{"nope", strings.ToUpper(nearHeadCommit), headCommit[:39]} {
		refused := dispatchRequest(t, handler, http.MethodGet,
			"/api/v1/issues/"+issue.Key+"/results?at="+at, nil, "alice")
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
			t.Fatalf("a read at %q: status=%d body=%s", at, refused.Code, refused.Body.String())
		}
	}
}

func readResultsAt(t *testing.T, handler http.Handler, issue, at string) issueResults {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues/"+issue+"/results?at="+at, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s at %s: status=%d body=%s", issue, at, response.Code, response.Body.String())
	}
	return decodeBody[issueResults](t, response)
}

// The four ways a check comes to compare with nothing, and the two answers they part into. An
// issue that resolves to no repository and a `before_merge` check whose issue holds no pull
// request have no pull request and no branch to compare with, which is a fact about the work:
// no pass of either stands (TestBeforeMergeResultIsUnknownWhenDispatchCannotSeeTheRepository). A
// repository the App cannot read is the other answer, and leaves the gate's question unanswered
// rather than answered no (TestAfterMergeResultIsUnknownWhenTheAppCannotReadTheRepository). The
// fourth, held here, is an issue that merged into a branch and resolves to no repository now.
//
// The two were one answer before dispatch://INFRA-1522, and a reviewer could not tell a check
// nothing proves from one Dispatch could not read.
func TestACheckComparingWithNothingNamesWhichKindOfNothing(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })

	t.Run("4 an issue that merged into a branch and resolves to no repository now", func(t *testing.T) {
		t.Parallel()
		adopted := issueInRepository(t, handler, "NON4", "acme/widgets", "Default cleared after the merge")
		uploadDocument(t, handler, "/api/v1/issues/"+adopted.Key, "verification.md", twoChecks)
		recordMerge(t, database, "acme/widgets", 41, adopted.Key, "integration/x")
		orphaned := decodeBody[recordedResult](t,
			recordResult(t, handler, adopted.Key, resultBody("k2", "pass", mergeCommit, nil)))
		setDefaultRepository(t, handler, "NON4", nil)
		adoptedRead := readResults(t, handler, adopted.Key)
		comparedNothing(t, adoptedRead, "k2", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
		standsAt(t, adoptedRead, "k2", orphaned.Result.ID,
			"an after-merge result of an issue whose project's default was cleared after its merge",
			model.CommitOtherCommit, false)
	})
}

// A resolve of the check's issue's repository that did not answer is a read of Dispatch's own
// that said nothing, and never a verdict about the work. A parent chain that loops is how
// that resolve fails on demand: refs.IssueRepository refuses a chain it cannot finish rather
// than answer with the project's default repository (refs.IssueRepoTerms), so every read of the
// repository below it says it could not tell.
//
// This pins the deep review's finding on #3530: repositoryOf answered nil for two worlds —
// an issue that resolves to no repository, and a resolve that failed — and each reader of
// that nil took the first. The three rows here are the three readers. branchBases sent an
// `after_merge` check to `no_pull_request_or_branch`; headBases, through nothingReason, sent
// a `before_merge` check of an issue holding no pull request to the same word; and the
// `before_merge` arm of commitStands read a commit at none of the heads it does hold as
// `other_commit`. All three then answered `pass_stands` no, which is a reviewer's approval
// refused over a database hiccup, against the rule the three reasons are kept apart for
// (model.ReasonReadFailed, "a read Dispatch makes did not answer") and against
// results_comparison.go's own: a database hiccup must not make a reviewer refuse an approval.
//
// The other two states keep the answers they had. An issue that resolves to no repository is
// "an issue that resolves to no repository" of
// TestBeforeMergeResultIsUnknownWhenDispatchCannotSeeTheRepository and case 4 of
// TestACheckComparingWithNothingNamesWhichKindOfNothing, which go on reading
// `no_pull_request_or_branch` and `pass_stands` no; a repository that resolves is every other
// test of this file, TestPassStandsNamesTheRolesWhosePassesStand among them.
func TestAResolveThatDidNotAnswerIsUnknownAndNotAVerdict(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })

	merged := issueInRepository(t, handler, "NONR", "acme/widgets", "Merged, then looped")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "NONR", "title": "No pull request, then looped", "spec": "A spec\n"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the second issue of NONR: status=%d body=%s", created.Code, created.Body.String())
	}
	unheld := decodeBody[model.Issue](t, created)
	for _, issue := range []string{merged.Key, unheld.Key} {
		uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	}
	recordMerge(t, database, "acme/widgets", 42, merged.Key, "main")
	atMerge := decodeBody[recordedResult](t,
		recordResult(t, handler, merged.Key, resultBody("k2", "pass", mergeCommit, nil)))
	beforeMerge := decodeBody[recordedResult](t,
		recordResult(t, handler, merged.Key, resultBody("k1", "pass", mergeCommit, nil)))
	atNoHead := decodeBody[recordedResult](t,
		recordResult(t, handler, unheld.Key, resultBody("k1", "pass", headCommit, nil)))

	for _, link := range [][2]string{{merged.Key, unheld.Key}, {unheld.Key, merged.Key}} {
		if _, err := database.Pool.Exec(context.Background(),
			`update issues set parent_key = $1 where key = $2`, link[1], link[0]); err != nil {
			t.Fatalf("loop the parent chain of %s: %v", link[0], err)
		}
	}

	looped := readResults(t, handler, merged.Key)
	noHead := readResults(t, handler, unheld.Key)

	t.Run("the after-merge check of a merged issue compares with nothing it could name", func(t *testing.T) {
		comparedNothing(t, looped, "k2", model.ReasonReadFailed, model.PassStandsUnknown)
		stands := standsAt(t, looped, "k2", atMerge.Result.ID,
			"an after-merge result whose issue's repository could not be resolved",
			model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
	})

	t.Run("the pre-merge result at none of the heads held is unknown and not another commit", func(t *testing.T) {
		compared := checkOf(t, looped, "k1").ComparedWith
		if len(compared) != 1 || compared[0].Kind != model.CheckBasisPullRequest || compared[0].Commit != headCommit {
			t.Fatalf("the pre-merge check compared with %+v, want the one head %s Dispatch holds for it",
				compared, headCommit)
		}
		stands := standsAt(t, looped, "k1", beforeMerge.Result.ID,
			"a pre-merge result at no held head whose issue's repository could not be resolved",
			model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
		if stood := checkOf(t, looped, "k1").PassStands; stood.Answer != model.PassStandsUnknown {
			t.Fatalf("the pre-merge check answers pass_stands %+v, want unknown: a resolve that did "+
				"not answer is no reason to refuse an approval", stood)
		}
	})

	t.Run("the pre-merge check of an issue holding no pull request compares with nothing it could name", func(t *testing.T) {
		comparedNothing(t, noHead, "k1", model.ReasonReadFailed, model.PassStandsUnknown)
		stands := standsAt(t, noHead, "k1", atNoHead.Result.ID,
			"a pre-merge result of an issue holding no pull request whose repository could not be resolved",
			model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
	})
}

// The gate's question over several results of one check. A fail at a commit no basis names
// stands for nothing, a pass there does not stand either, and the two passes at the head do, so
// the check answers yes and names both roles. (A pass and a fail at the head itself would read not
// known, R4.) Rewording the check takes every one of them away: a pass whose check's words moved
// is no pass that stands (R5), although each result stands at the head exactly as it did, which is
// the separation the two fields keep.
func TestPassStandsNamesTheRolesWhosePassesStand(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESPS", "acme/widgets", "Several results")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	writeHead(t, database, "acme/widgets", 63, headCommit, "open", issue.Key)

	recordResult(t, handler, issue.Key, resultBody("k1", "fail", newHeadCommit, map[string]any{"failed": 1}))
	recordResult(t, handler, issue.Key, resultBody("k1", "pass", newHeadCommit, map[string]any{"role": "tester"}))
	byImplementer := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key,
		resultBody("k1", "pass", headCommit, nil)))
	recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{"role": "reviewer"}))
	recordResult(t, handler, issue.Key, resultBody("k3", "fail", headCommit, map[string]any{"failed": 1}))

	read := readResults(t, handler, issue.Key)
	stood := checkOf(t, read, "k1").PassStands
	roles := slices.Sorted(slices.Values(stood.Roles))
	if stood.Answer != model.PassStandsYes || !slices.Equal(roles, []string{"implementer", "reviewer"}) {
		t.Fatalf("the check answers pass_stands %+v, want yes from the implementer and the reviewer", stood)
	}
	if sibling := checkOf(t, read, "k3").PassStands; sibling.Answer != model.PassStandsNo || len(sibling.Roles) != 0 {
		t.Fatalf("the sibling check, holding one fail, answers pass_stands %+v, want no and no roles", sibling)
	}

	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	reworded := readResults(t, handler, issue.Key)
	if stood := checkOf(t, reworded, "k1").PassStands; stood.Answer != model.PassStandsNo {
		t.Fatalf("the reworded check answers pass_stands %+v, want no: a pass whose words moved does not stand", stood)
	}
	standsAt(t, reworded, "k1", byImplementer.Result.ID,
		"the implementer's pass at the head, under words that moved since", model.CommitAtBasis, true)
}

// A retracted result counts as no evidence. The read carries the retraction with its reason
// and its actor, the result itself is unchanged and still stands at the head, and the pass it
// recorded no longer stands.
func TestARetractedPassDoesNotStand(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESRT", "acme/widgets", "Retracted")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	writeHead(t, database, "acme/widgets", 64, headCommit, "open", issue.Key)

	pass := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	if stood := checkOf(t, readResults(t, handler, issue.Key), "k1").PassStands; stood.Answer != model.PassStandsYes {
		t.Fatalf("the check answers pass_stands %+v before the retraction, want yes", stood)
	}

	reason := "The run was against the wrong branch."
	if retracted := retractAsPerson(t, handler, pass.Result.ID, reason); retracted.Code != http.StatusCreated {
		t.Fatalf("retract the pass: status=%d body=%s", retracted.Code, retracted.Body.String())
	}

	read := readResults(t, handler, issue.Key)
	result := resultRead(t, read, "k1", pass.Result.ID)
	if result.Retracted == nil || result.Retracted.Reason != reason || result.Retracted.Actor.ID == "" ||
		result.Retracted.CreatedAt.IsZero() {
		t.Fatalf("the retracted result carries %+v, want the reason, the actor and the time", result.Retracted)
	}
	standsAt(t, read, "k1", pass.Result.ID, "a retracted pass", model.CommitAtBasis, false)
	if stood := checkOf(t, read, "k1").PassStands; stood.Answer != model.PassStandsNo {
		t.Fatalf("the check answers pass_stands %+v after the retraction, want no", stood)
	}
}

const (
	checkParagraph          = "The server records a result against a check."
	respelledCheckParagraph = "The server records a result against a check\\."
	respelledCheckBlock     = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" + respelledCheckParagraph + "\n:::"
	respelledCheck          = respelledCheckBlock + "\n\n" +
		":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
		"A sibling check nobody reworded.\n" +
		":::\n"
)

func respellVerification(t *testing.T, database *store.Store, artifactID string, number int) {
	t.Helper()
	ctx := context.Background()
	var written, paragraph string
	if err := database.Pool.QueryRow(ctx, `
		select (select text from document_block_texts where artifact_id = $1 and block_id = 'k1' and version = $2),
		       (select block_id from document_block_texts where artifact_id = $1 and version = $2 and text = $3)
	`, artifactID, number, checkParagraph).Scan(&written, &paragraph); err != nil {
		t.Fatalf("read check k1 and its paragraph at version %d: %v", number, err)
	}
	if written == respelledCheckBlock {
		t.Fatalf("this build writes check k1 as %q; the test needs a spelling no build writes", written)
	}
	another := pmdoc.RendererVersion - 1
	storeVersionAs(t, database, artifactID, number, respelledCheck, &another)
	for id, body := range map[string]string{"k1": respelledCheckBlock, paragraph: respelledCheckParagraph} {
		indexed, err := database.Pool.Exec(ctx, `
			update document_blocks set text_sha256 = $3, excerpt = $4
			where artifact_id = $1 and block_id = $2 and changed_version = $5
		`, artifactID, id, refs.BlockTextSum(body), text.HeadRunes(body, refs.BlockExcerptRunes), number)
		if err != nil || indexed.RowsAffected() != 1 {
			t.Fatalf("index block %s as %q at version %d: %d rows (%v)", id, body, number, indexed.RowsAffected(), err)
		}
		recorded, err := database.Pool.Exec(ctx, `
			update document_block_texts set text = $3 where artifact_id = $1 and block_id = $2 and version = $4
		`, artifactID, id, body, number)
		if err != nil || recorded.RowsAffected() != 1 {
			t.Fatalf("record block %s as %q at version %d: %d rows (%v)", id, body, number, recorded.RowsAffected(), err)
		}
	}
}

// A pass recorded against a check whose version another renderer version stored keeps its
// words when the next version, which rewords another check, writes the check in this build's
// spelling: the check's digest moves, but its words did not, and the block index keeps its
// changed version (refs.BlockIndexing.KeepRespelled), so the pass reads check_words_moved false
// and stands. A version that rewords the check itself moves its words, and the pass no longer
// stands.
func TestAPassKeepsItsChecksWordsAcrossAnotherRenderersSpelling(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESRS", "acme/widgets", "Respelled")
	owner := "/api/v1/issues/" + issue.Key
	uploaded := uploadDocument(t, handler, owner, "verification.md", respelledCheck)
	writeHead(t, database, "acme/widgets", 65, headCommit, "open", issue.Key)
	respellVerification(t, database, uploaded.Artifact.ID, uploaded.Version.Number)

	pass := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
	if pass.Result.CheckVersion != uploaded.Version.Number || pass.Result.CheckSHA256 != refs.BlockTextSum(respelledCheckBlock) {
		t.Fatalf("the pass recorded check version %d and digest %s, want version %d and the digest of %q",
			pass.Result.CheckVersion, pass.Result.CheckSHA256, uploaded.Version.Number, respelledCheckBlock)
	}

	uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(respelledCheck, "A sibling check nobody reworded.", "A sibling check, reworded.", 1))
	read := readResults(t, handler, issue.Key)
	standsAt(t, read, "k1", pass.Result.ID,
		"a pass recorded against the check as another renderer version spelled it", model.CommitAtBasis, false)
	check := checkOf(t, read, "k1")
	if check.PassStands.Answer != model.PassStandsYes {
		t.Errorf("the check answers pass_stands %+v after another check was reworded, want yes", check.PassStands)
	}
	if check.Version != pass.Result.CheckVersion || check.SHA256 == pass.Result.CheckSHA256 {
		t.Errorf("the check is at version %d with digest %s, want the pass's version %d under a digest other than the pass's",
			check.Version, check.SHA256, pass.Result.CheckVersion)
	}

	uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(respelledCheck, respelledCheckParagraph, "The server records a result against a check, reworded.", 1))
	reworded := readResults(t, handler, issue.Key)
	standsAt(t, reworded, "k1", pass.Result.ID, "a pass recorded before the check was reworded", model.CommitAtBasis, true)
	if stood := checkOf(t, reworded, "k1").PassStands; stood.Answer != model.PassStandsNo {
		t.Errorf("the reworded check answers pass_stands %+v, want no: a pass whose words moved does not stand", stood)
	}
}

// A CI-named check takes no agent result without evidence of absence. Unknown pull request
// evidence refuses every role before checking ordinary commit placement.
func TestResultAgainstACheckWithUnconfirmedCIIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHubHolding(t, map[string]bool{"acme/widgets": true},
		map[string]bool{headCommit: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESCI", "acme/widgets", "Proved by CI")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept)+"\n"+twoChecks)

	for _, role := range []string{"tester", "implementer"} {
		refused := recordResult(t, handler, issue.Key, resultBody("c1", "pass", nearHeadCommit, map[string]any{"role": role}))
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
			t.Fatalf("the %s's result against c1: status=%d body=%s, want 409 CHECK_PROVED_BY_CI", role, refused.Code, refused.Body.String())
		}
	}
	if results := checkOf(t, readResults(t, handler, issue.Key), "c1").Results; len(results) != 0 {
		t.Fatalf("c1 holds %+v, want no result", results)
	}
	if events := resultEventsOn(t, database, issue.Key); events != 0 {
		t.Fatalf("the issue holds %d result.recorded events, want none", events)
	}

	if recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{"role": "tester"})); recorded.Code != http.StatusCreated {
		t.Fatalf("the same call against an ordinary check: status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
	}
}

// A result and a ci_check written against one block at once can both commit, and the block then
// holds a recorded result, so it is no check CI proves. Crafted here as a browser's write that
// gives a ci_check to a check already holding a result, before any settlement: the results read
// shows it as an ordinary check carrying its ci_check and its recorded result, and it takes a
// further result. Its sibling, given the same ci_check and holding no result, needs proof that its named CI job is absent. The next
// settlement takes the inert ci_check off the block holding results, with one block.invalid
// naming the fourth rule, and keeps its sibling's.
func TestResultAgainstACICheckHoldingAResultIsRecorded(t *testing.T) {
	t.Parallel()
	documents, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "RESCR", "Raced", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("c1", ciCheckOrdinary)+"\n"+ciCheckBlock("c2", ciCheckOrdinary))
	first := recordResult(t, handler, issue.Key, resultBody("c1", "pass", headCommit, nil))
	if first.Code != http.StatusCreated {
		t.Fatalf("record a result against c1: status=%d body=%s", first.Code, first.Body.String())
	}
	writeBrowserDocument(t, documents, verification.Artifact.ID, ciCheckBlock("c1", ciCheckKept)+"\n"+ciCheckBlock("c2", ciCheckKept))

	held := checkOf(t, readResults(t, handler, issue.Key), "c1")
	if held.CICheck != ciCheckRun || len(held.Results) != 1 || held.Results[0].ID != decodeBody[recordedResult](t, first).Result.ID {
		t.Fatalf("c1 reads %+v, want its ci_check and the result recorded against it", held)
	}
	if again := recordResult(t, handler, issue.Key, resultBody("c1", "fail", newHeadCommit, map[string]any{"role": "tester", "failed": 1})); again.Code != http.StatusCreated {
		t.Fatalf("a further result against c1: status=%d body=%s, want 201", again.Code, again.Body.String())
	}
	if results := checkOf(t, readResults(t, handler, issue.Key), "c1").Results; len(results) != 2 {
		t.Fatalf("c1 holds %+v, want both results", results)
	}

	refused := recordResult(t, handler, issue.Key, resultBody("c2", "pass", headCommit, nil))
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
		t.Fatalf("a result against c2: status=%d body=%s, want 409 CHECK_PROVED_BY_CI", refused.Code, refused.Body.String())
	}

	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
	settled := readResults(t, handler, issue.Key)
	if c1 := checkOf(t, settled, "c1"); c1.CICheck != "" || len(c1.Results) != 2 {
		t.Fatalf("c1 once settled reads %+v, want it without its ci_check and holding both results", c1)
	}
	if c2 := checkOf(t, settled, "c2"); c2.CICheck != ciCheckRun {
		t.Fatalf("c2 once settled reads %+v, want its ci_check %q kept", c2, ciCheckRun)
	}
	want := []ciCheckRefusalEvent{{BlockID: "c1", Reason: ciCheckRecordedRule, BlockType: "check"}}
	if got := ciCheckRefusalEvents(t, handler, issue.Key); !slices.Equal(got, want) {
		t.Fatalf("block.invalid events = %+v, want %+v", got, want)
	}
}

type checkRunsFake struct {
	mu        sync.Mutex
	runs      map[string][]map[string]any
	fault     int
	faultBody string
	hold      *ciHeldRead
	asked     map[string]int
	record    *listenerCIRig
}

func newCheckRunsFake() *checkRunsFake {
	return &checkRunsFake{runs: map[string][]map[string]any{}, asked: map[string]int{}}
}

func (f *checkRunsFake) set(sha string, runs ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[sha] = runs
}

func (f *checkRunsFake) deliver(t *testing.T, number int, sha string) {
	t.Helper()
	f.mu.Lock()
	runs := f.runs[sha]
	f.mu.Unlock()
	deliverListenerCIRuns(t, f.record, "acme/widgets", number, sha, runs)
}

func (f *checkRunsFake) failWith(status int) {
	f.failWithBody(status, "")
}

func (f *checkRunsFake) failWithBody(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fault, f.faultBody = status, body
}

func (f *checkRunsFake) holdEveryRead(t *testing.T) *ciHeldRead {
	t.Helper()
	held := newCIHeldRead(t)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = held
	return held
}

func (f *checkRunsFake) reads(sha string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[sha]
}

func (f *checkRunsFake) allReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, asked := range f.asked {
		total += asked
	}
	return total
}

func (f *checkRunsFake) serve(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 || r.URL.Query().Get("filter") != "all" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = fmt.Fprintf(w, `{"message":"want filter=all and a page, got %s"}`, r.URL.RawQuery)
		return
	}
	f.mu.Lock()
	f.asked[sha]++
	fault, faultBody, hold, runs := f.fault, f.faultBody, f.hold, f.runs[sha]
	f.mu.Unlock()
	if hold != nil {
		hold.wait(r)
		return
	}
	if fault != 0 {
		w.WriteHeader(fault)
		if faultBody != "" {
			_, _ = fmt.Fprint(w, faultBody)
			return
		}
		_, _ = fmt.Fprintf(w, `{"message":"Server Error at the check runs of %s"}`, sha)
		return
	}
	from, to := min((page-1)*100, len(runs)), min(page*100, len(runs))
	if to < len(runs) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	body, err := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs[from:to]})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func checkRunsRoute(serve http.HandlerFunc) gitHubRoute {
	return gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: serve}
}

func resultsGitHubCheckRuns(t *testing.T) (http.Handler, *store.Store, *checkRunsFake) {
	t.Helper()
	handler, database, fake, _ := resultsGitHubCheckRunsServed(t)
	return handler, database, fake
}

func resultsGitHubCheckRunsServed(t *testing.T) (http.Handler, *store.Store, *checkRunsFake, *server) {
	t.Helper()
	fake := newCheckRunsFake()
	fake.record = newListenerCIRig(t)
	options := resultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRunsRoute(fake.serve))
	options.stagedCI, options.ciRecords = true, fake.record.reader
	handler, database, _, served := newRegisteredTestServer(t, options)
	return handler, database, fake, served
}

func resultsGitHubCI(t *testing.T) (http.Handler, *store.Store, *ciRecordRig, *githubtest.Counter) {
	t.Helper()
	return resultsGitHubCIOf(t, map[string]bool{"acme/widgets": true})
}

func resultsGitHubCIOf(t *testing.T, repos map[string]bool) (http.Handler, *store.Store, *ciRecordRig, *githubtest.Counter) {
	t.Helper()
	options, github := resultsGitHubCountedOptions(t, repos, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.ciRecord = newCIRecordRig(t)
	handler, database, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, "acme/widgets")
	return handler, database, options.ciRecord, github
}

func assertUnread(t *testing.T, check displaymodel.CheckBlock, words ...string) {
	t.Helper()
	assertCI(t, check, ciCheckRun, model.CIStateUnread, "github_unreadable",
		ciUnconcludedLineOf(check.BlockID, ciCheckRun, "github_unreadable"))
	for _, word := range words {
		if !strings.Contains(check.CI.Detail, word) {
			t.Fatalf("c1's detail %q does not carry %q", check.CI.Detail, word)
		}
	}
	if strings.Contains(check.CI.Detail, "ghs_") {
		t.Fatalf("c1's detail %q carries a token", check.CI.Detail)
	}
	if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsUnknown {
		t.Fatalf("c1 holds %+v and pass_stands %+v, want no result and pass_stands unknown", check.Results, check.PassStands)
	}
}

// A read Dispatch could not make is no verdict: GitHub's 500, a read held past the deadline and
// a deployment holding no App key each leave the check with no result and a detail saying what
// GitHub answered, never a pass and never a fail. The held read is cut at the deadline: the fake
// answers a held read nothing until its caller gives up, and once the read has reached GitHub the
// test ends the bound its context carries (holdCIReadBounds), as ciReadDeadline would, so that
// bound is what ends it, and the detail names that deadline. The GitHub client's own bound on a
// call (githubapp.RequestTimeout) is left as production sets it.
func TestCIResultIsUnreadWhenGitHubCannotBeRead(t *testing.T) {
	t.Parallel()
	handler, database, fake, served := resultsGitHubCheckRunsServed(t)
	issue := issueInRepository(t, handler, "RESCU", "acme/widgets", "Unread")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	fake.set(headCommit, completedRun(21, ciCheckRun, "success"))

	fake.failWith(http.StatusInternalServerError)
	assertUnread(t, checkOf(t, readResults(t, handler, issue.Key), "c1"),
		"status 500", "Server Error at the check runs of "+headCommit)

	fake.failWith(0)
	bounds := holdCIReadBounds(t, served)
	held := fake.holdEveryRead(t)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
	}()
	testwait.Receive(t, "the read to reach GitHub", held.entered)
	bounds.expire(t)
	testwait.Receive(t, "the held read to see its context end", held.cancelled)
	response := testwait.Receive(t, "the results read to answer", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	assertUnread(t, checkOf(t, decodeBody[issueResults](t, response), "c1"), "no answer within "+ciReadDeadline.String())

	keyless, keylessDatabase, deps := newTestServer(t, testServerOptions{stagedCI: true})
	if deps.GitHub != nil {
		t.Fatalf("the fixture holds a GitHub client, want the deployment that holds no App key")
	}
	other := issueInRepository(t, keyless, "RESCK", "acme/widgets", "No App key")
	uploadDocument(t, keyless, "/api/v1/issues/"+other.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, keylessDatabase, "acme/widgets", 7, headCommit, "open", other.Key)
	assertUnread(t, checkOf(t, readResults(t, keyless, other.Key), "c1"), "no private key")
}

// GitHub's refusal of a read carries its body in the error as githubapp.ShownBody shows it, the
// start of a page of check runs that may take 16 MiB and its size, and none of it reaches the
// detail: the detail names the status and the `message` of a JSON body, read from the whole body,
// names the status alone for a body that is not JSON, and is cut to 2,000 runes where the message
// itself is longer.
func TestCIResultDetailNamesTheStatusAndMessageOfALargeRefusal(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "RESCB", "acme/widgets", "Large refusal")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	padding := strings.Repeat("x", 1<<20)
	for _, test := range []struct {
		name    string
		status  int
		body    string
		words   []string
		cut     bool
		leftOut string
	}{
		{
			name:   "a JSON body padded past a megabyte",
			status: http.StatusBadGateway,
			body:   `{"message":"Bad gateway at the check runs","documentation_url":"https://docs.github.com/rest","padding":"` + padding + `"}`,
			words:  []string{"status 502: Bad gateway at the check runs."}, leftOut: "xxxxxxxx",
		},
		{
			name:   "a megabyte that is not JSON",
			status: http.StatusServiceUnavailable,
			body:   "<html>" + padding + "</html>",
			words:  []string{"status 503."}, leftOut: "<html>",
		},
		{
			name:   "a message longer than the bound",
			status: http.StatusInternalServerError,
			body:   `{"message":"` + padding + `"}`,
			words:  []string{"status 500: xxxxxxxx"}, cut: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake.failWithBody(test.status, test.body)
			check := checkOf(t, readResults(t, handler, issue.Key), "c1")
			assertUnread(t, check, test.words...)
			runes := len([]rune(check.CI.Detail))
			if runes > 2000 || (test.cut && runes != 2000) {
				t.Fatalf("c1's detail is %d runes, want at most 2000 (exactly 2000 when cut)", runes)
			}
			if test.leftOut != "" && strings.Contains(check.CI.Detail, test.leftOut) {
				t.Fatalf("c1's detail %q carries GitHub's body", check.CI.Detail)
			}
		})
	}
}

// A rate limit carries GitHub's whole body in its error too, and none of it reaches the detail:
// GitHub's 429, which needs no header to be a limit, is named by its status and the `message`
// of its JSON body alone. The error's text ends with the body as githubapp.ShownBody shows it, and
// that is what gives way to the message (githubapp.ErrorText), so a body padded far past ShownBody's
// 512 characters is named by its message alone too, with none of its padding. Each case has a
// server and a database of its own, so no limit one case's 429 leaves recorded holds a read of
// the other.
func TestCIResultDetailNamesTheStatusAndMessageOfARateLimit(t *testing.T) {
	t.Parallel()
	const fields = `{"message":"API rate limit exceeded for installation ID 1.","documentation_url":"https://docs.github.com/rest/rate-limit"`
	padding := strings.Repeat("x", 1<<16)
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "a JSON body", body: fields + `}`},
		{name: "a JSON body padded past the bound", body: fields + `,"padding":"` + padding + `"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler, database, fake := resultsGitHubCheckRuns(t)
			issue := issueInRepository(t, handler, "RESCR", "acme/widgets", "Rate limit")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
			writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
			fake.failWithBody(http.StatusTooManyRequests, test.body)

			check := checkOf(t, readResults(t, handler, issue.Key), "c1")
			assertUnread(t, check, "(status 429)", "(status 429), next request in 1m0s: API rate limit exceeded for installation ID 1.")
			if strings.Contains(check.CI.Detail, "documentation_url") || strings.Contains(check.CI.Detail, "{") ||
				strings.Contains(check.CI.Detail, "xxxxxxxx") {
				t.Fatalf("c1's detail %q carries GitHub's body", check.CI.Detail)
			}
		})
	}
}

const ciRunCompletedAt = "2026-11-12T10:00:00Z"

func completedRun(id int64, name, conclusion string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": "completed", "conclusion": conclusion,
		"completed_at": ciRunCompletedAt, "html_url": ciRunURL(id),
		"output":      map[string]any{"title": nil, "summary": nil},
		"app":         map[string]any{"id": 15368, "slug": "github-actions"},
		"check_suite": map[string]any{"id": id},
	}
}

func pendingRun(id int64, name, status string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": status, "conclusion": nil, "completed_at": nil,
		"html_url": ciRunURL(id), "output": map[string]any{"title": nil, "summary": nil},
		"app":         map[string]any{"id": 15368, "slug": "github-actions"},
		"check_suite": map[string]any{"id": id},
	}
}

func ciRunURL(id int64) string {
	return fmt.Sprintf("https://github.com/acme/widgets/runs/%d", id)
}

func issueOfProject(t *testing.T, handler http.Handler, project, title, verification string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": "A spec\n", "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	key := decodeBody[model.Issue](t, response).Key
	uploadDocument(t, handler, "/api/v1/issues/"+key, "verification.md", verification)
	return key
}

func ciVerdictLineOf(blockID, run, verdict, sha string) string {
	return fmt.Sprintf("- Check %s (before_merge): %s at %s, from CI run %s. The server builds at the head.",
		blockID, verdict, sha, run)
}

func ciUnconcludedLineOf(blockID, run, ciCase string) string {
	return fmt.Sprintf("- Check %s (before_merge): CI run %s has no result (%s)", blockID, run, ciCase)
}

func assertCI(t *testing.T, check displaymodel.CheckBlock, run, state, ciCase, line string) {
	t.Helper()
	if check.CI == nil {
		t.Fatalf("check %s carries no ci, want state %s (%s)", check.BlockID, state, ciCase)
	}
	if got := *check.CI; got.Run != run || got.State != state || got.Case != ciCase || got.Line != line || got.Detail == "" {
		t.Fatalf("check %s ci = %+v, want run %q, state %q, case %q, a detail and the line %q",
			check.BlockID, got, run, state, ciCase, line)
	}
	if state == model.CIStateUnread && !check.CIUnread {
		t.Fatalf("check %s reads ci unread (%s) with no ci_unread", check.BlockID, ciCase)
	}
}

func assertDerived(t *testing.T, check displaymodel.CheckBlock, id int64, run, conclusion, verdict, sha string) displaymodel.CheckResult {
	t.Helper()
	if len(check.Results) != 1 {
		t.Fatalf("check %s holds %+v, want the one result derived from run %d", check.BlockID, check.Results, id)
	}
	result := check.Results[0]
	completedAt, _ := time.Parse(time.RFC3339, ciRunCompletedAt)
	want := model.Actor{Kind: "github_app", ID: "github-actions"}
	if result.ID != fmt.Sprintf("ci-run:%d", id) || result.Role != "ci" || result.Actor.Kind != want.Kind ||
		result.Actor.ID != want.ID || result.Session != "" || result.Run != run || result.Verdict != verdict ||
		result.CommitSHA != sha || !result.CreatedAt.Equal(completedAt) ||
		result.NegativeControl != check.NegativeControl || result.Surface != check.Surface ||
		result.CheckBlockID != check.BlockID || result.CheckArtifactID != check.ArtifactID ||
		result.CheckIssueKey != check.IssueKey || result.CheckSHA256 != check.SHA256 ||
		result.Failed != 0 || result.Skipped != 0 || result.Excluded != 0 || result.EventSeq != nil ||
		result.Screenshots == nil || len(result.Screenshots) != 0 {
		t.Fatalf("check %s's derived result = %+v, want run %d's %s at %s by %+v, completed %s, carrying the check's own fields",
			check.BlockID, result, id, verdict, sha, want, ciRunCompletedAt)
	}
	if observed := "conclusion: " + conclusion + "\n" + ciRunURL(id); result.Observed != observed {
		t.Fatalf("check %s's derived result observed %q, want %q", check.BlockID, result.Observed, observed)
	}
	if result.CommitStands == nil || result.CommitStands.Answer != model.CommitAtBasis ||
		result.CheckWordsMoved == nil || *result.CheckWordsMoved {
		t.Fatalf("check %s's derived result stands %+v with words moved %v, want at the head it was read at, words unmoved",
			check.BlockID, result.CommitStands, result.CheckWordsMoved)
	}
	return result
}

// A check CI proves is answered by the run its ci_check names at the issue's open head, for every
// case R3 names: success is a pass with its one derived result; neutral, skipped, cancelled, a
// run not completed and a head carrying no run of that name are no result, each naming its case;
// timed_out and a conclusion the list does not name are a fail. The named run beside 100 runs of
// other names, two pages of GitHub's listing, is read from Dispatch's CI record, which holds all
// 101 of them. GitHub is asked for no CI at any head.
func TestCIResultReadsEachOutcomeOfTheNamedRun(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := resultsGitHubCI(t)
	issueInRepository(t, handler, "RESCO", "acme/widgets", "Outcomes")
	others := make([]map[string]any, 100)
	for index := range others {
		others[index] = completedRun(int64(1000+index), fmt.Sprintf("other-%d", index), "success")
	}
	for index, test := range []struct {
		name   string
		runs   []map[string]any
		state  string
		ciCase string
		run    int64
	}{
		{"success", []map[string]any{completedRun(11, ciCheckRun, "success")}, model.CIStatePass, "success", 11},
		{"neutral", []map[string]any{completedRun(12, ciCheckRun, "neutral")}, model.CIStateNoResult, "neutral", 0},
		{"skipped", []map[string]any{completedRun(13, ciCheckRun, "skipped")}, model.CIStateNoResult, "skipped", 0},
		{"cancelled", []map[string]any{completedRun(14, ciCheckRun, "cancelled")}, model.CIStateNoResult, "cancelled", 0},
		{"in progress", []map[string]any{pendingRun(15, ciCheckRun, "in_progress")}, model.CIStateNoResult, "not_completed", 0},
		{"absent", []map[string]any{completedRun(16, "lint", "success")}, model.CIStateNoResult, "absent", 0},
		{"beside 100 runs of other names", append(slices.Clone(others), completedRun(17, ciCheckRun, "success")), model.CIStatePass, "success", 17},
		{"timed out", []map[string]any{completedRun(18, ciCheckRun, "timed_out")}, model.CIStateFail, "timed_out", 18},
		{"an unnamed conclusion", []map[string]any{completedRun(19, ciCheckRun, "frobnicated")}, model.CIStateFail, "frobnicated", 19},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			key := issueOfProject(t, handler, "RESCO", test.name, ciCheckBlock("c1", ciCheckKept))
			head := fmt.Sprintf("%040x", index+1)
			writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
			deliverCIRuns(t, rig, "acme/widgets", head, test.runs)

			check := checkOf(t, readResults(t, handler, key), "c1")
			if test.run == 0 {
				assertCI(t, check, ciCheckRun, test.state, test.ciCase, ciUnconcludedLineOf("c1", ciCheckRun, test.ciCase))
				if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
					t.Fatalf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
				}
			} else {
				assertCI(t, check, ciCheckRun, test.state, test.ciCase, ciVerdictLineOf("c1", ciCheckRun, test.state, head))
				assertDerived(t, check, test.run, ciCheckRun, test.ciCase, test.state, head)
				wantStands := displaymodel.CheckPassStands{Answer: model.PassStandsNo}
				if test.state == model.CIStatePass {
					wantStands = displaymodel.CheckPassStands{Answer: model.PassStandsYes, Roles: []string{"ci"}}
				}
				if check.PassStands.Answer != wantStands.Answer || !slices.Equal(check.PassStands.Roles, wantStands.Roles) {
					t.Fatalf("c1 pass_stands = %+v, want %+v", check.PassStands, wantStands)
				}
			}
			requireNoCIReadOfGitHub(t, github, "the read of "+test.name)
		})
	}
}

// A deployment holding no App key reads a check CI proves from Dispatch's CI record as every
// deployment does, since no read of CI needs GitHub: the record's success at the issue's open head
// is a pass with its one derived result. A read that needed a GitHub client to decide a check, and
// so answered it unread where Dispatch holds none (Deps.GitHub nil), fails here.
func TestCIResultOfADeploymentWithNoAppKeyIsReadFromTheRecord(t *testing.T) {
	t.Parallel()
	rig := newCIRecordRig(t)
	handler, database, deps := newTestServer(t, testServerOptions{ciRecord: rig})
	if deps.GitHub != nil {
		t.Fatalf("the fixture holds a GitHub client, want the deployment that holds no App key")
	}
	issue := issueInRepository(t, handler, "RESCK", "acme/widgets", "No App key")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(21, ciCheckRun, "success")})

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	assertCI(t, check, ciCheckRun, model.CIStatePass, "success", ciVerdictLineOf("c1", ciCheckRun, "pass", headCommit))
	assertDerived(t, check, 21, ciCheckRun, "success", "pass", headCommit)
}

// A head carries every attempt of a run, each here in a suite of its own of the pull request's
// workflow, and the suite of the run of the highest id decides: a failure retried to a success is
// a pass, and a success retried to a failure is a fail. The record keeps each attempt delivered, so
// after the second delivery it holds 31 to 34 at the head, and 34's failure decides, though the
// second delivery sends it before the success of 33.
func TestCIResultIsTheRunOfTheHighestID(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESCH", "acme/widgets", "Retried")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)

	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(31, ciCheckRun, "failure"), completedRun(32, ciCheckRun, "success")})
	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	assertCI(t, check, ciCheckRun, model.CIStatePass, "success", ciVerdictLineOf("c1", ciCheckRun, "pass", headCommit))
	assertDerived(t, check, 32, ciCheckRun, "success", "pass", headCommit)

	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(34, ciCheckRun, "failure"), completedRun(33, ciCheckRun, "success")})
	check = checkOf(t, readResults(t, handler, issue.Key), "c1")
	assertCI(t, check, ciCheckRun, model.CIStateFail, "failure", ciVerdictLineOf("c1", ciCheckRun, "fail", headCommit))
	assertDerived(t, check, 34, ciCheckRun, "failure", "fail", headCommit)
	if want := ciRunURL(34); check.CI.URL != want {
		t.Fatalf("the CI job page at pull request #7's head is %q, want %q", check.CI.URL, want)
	}
}

// A ci_check name written with spaces around it is either refused at the write or answered by
// the run it names without them, never stored as a name no run carries: the spaces cannot be
// seen in the editor, and docs.CarriesCICheck already trims the value, so the write path and the
// read must agree on which run the block names (dispatch://INFRA-3204, tester round 1).
// If this test fails because it is brittle, delete it.
func TestACICheckNamePaddedWithSpacesIsRefusedOrReadAsTheRunItNames(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := resultsGitHubCI(t)
	keys := []string{issueInRepository(t, handler, "RESCP", "acme/widgets", "Padded 0").Key}
	for index, padded := range []string{" " + ciCheckRun, ciCheckRun + " ", "\t" + ciCheckRun + " "} {
		if index > 0 {
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "RESCP", "title": fmt.Sprintf("Padded %d", index), "spec": "A spec\n"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create issue %d: status=%d body=%s", index, created.Code, created.Body.String())
			}
			keys = append(keys, decodeBody[model.Issue](t, created).Key)
		}
		issue := model.Issue{Key: keys[index]}
		attributes := `negative_control="` + ciCheckNegativeControl + `" ci_check="` + padded + `"`
		written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "verification.md", "content": ciCheckBlock("c1", attributes),
		}, "alice")
		if written.Code == http.StatusBadRequest && strings.Contains(written.Body.String(), "INVALID_CI_CHECK") {
			continue
		}
		if written.Code != http.StatusCreated {
			t.Fatalf("ci_check %q: write status=%d body=%s, want 201 or 400 INVALID_CI_CHECK", padded, written.Code, written.Body.String())
		}
		head := fmt.Sprintf("%040x", 0xa0d0+index)
		writeHead(t, database, "acme/widgets", 500+index, head, "open", issue.Key)
		deliverCIRuns(t, rig, "acme/widgets", head, []map[string]any{completedRun(int64(600+index), ciCheckRun, "success")})
		check := checkOf(t, readResults(t, handler, issue.Key), "c1")
		if check.CI == nil || check.CI.State != model.CIStatePass || len(check.Results) != 1 {
			t.Fatalf("ci_check %q was stored and reads %+v with results %+v, want the pass of run %q at %s",
				padded, check.CI, check.Results, ciCheckRun, head)
		}
	}
}

// A ci_check with spaces around it names the run without them: the read takes that run from
// Dispatch's CI record, and its success is a pass with its one derived result, naming the run
// unpadded in ci.run, the line and the result, while the block's own ci_check is served as written.
// A ci_check of only spaces names no run: the check is an ordinary one, with no ci member and no
// result, though the record holds a pass of the run at its head. GitHub is asked for no CI.
func TestCIResultReadsAPaddedCICheckAsTheRunItNames(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := resultsGitHubCI(t)
	issueInRepository(t, handler, "RESCT", "acme/widgets", "Trimmed")

	padded := issueOfProject(t, handler, "RESCT", "Padded",
		ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check=" `+ciCheckRun+`"`))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", padded)
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(61, ciCheckRun, "success")})
	check := checkOf(t, readResults(t, handler, padded), "c1")
	if check.CICheck != " "+ciCheckRun {
		t.Fatalf("c1 ci_check = %q, want %q as written", check.CICheck, " "+ciCheckRun)
	}
	assertCI(t, check, ciCheckRun, model.CIStatePass, "success", ciVerdictLineOf("c1", ciCheckRun, "pass", headCommit))
	assertDerived(t, check, 61, ciCheckRun, "success", "pass", headCommit)

	blank := issueOfProject(t, handler, "RESCT", "Blank",
		ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="   "`))
	writeHead(t, database, "acme/widgets", 8, newHeadCommit, "open", blank)
	deliverCIRuns(t, rig, "acme/widgets", newHeadCommit, []map[string]any{completedRun(62, ciCheckRun, "success")})
	check = checkOf(t, readResults(t, handler, blank), "c1")
	if check.CICheck != "   " || check.CI != nil || len(check.Results) != 0 {
		t.Fatalf("c1 with a blank ci_check reads ci_check %q, ci %+v and results %+v, want it as written and an ordinary check with none",
			check.CICheck, check.CI, check.Results)
	}
	requireNoCIReadOfGitHub(t, github, "the reads of a padded and a blank ci_check")
}

// The open pull request's head is read over an older merged one's, and once the open one merges
// the merged pull request of the highest number is read: the answer keeps speaking after the
// merge, current at that merged head. The older merged head is never read: the record's failure
// there derives no result. GitHub is asked for no CI.
func TestCIResultIsReadAtTheOpenHeadOverAnOlderMergedOne(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESCM", "acme/widgets", "Open over merged")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/widgets", 3, headCommit, "merged", issue.Key)
	writeHead(t, database, "acme/widgets", 5, newHeadCommit, "open", issue.Key)
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(41, ciCheckRun, "failure")})
	deliverCIRuns(t, rig, "acme/widgets", newHeadCommit, []map[string]any{completedRun(42, ciCheckRun, "success")})

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	assertDerived(t, check, 42, ciCheckRun, "success", "pass", newHeadCommit)

	writeHead(t, database, "acme/widgets", 5, newHeadCommit, "merged", issue.Key)
	check = checkOf(t, readResults(t, handler, issue.Key), "c1")
	result := assertDerived(t, check, 42, ciCheckRun, "success", "pass", newHeadCommit)
	if basis := result.CommitStands.Basis; basis == nil || basis.PullRequest == nil || *basis.PullRequest != 5 {
		t.Fatalf("the derived result at the merged head stands at %+v, want #5's head", basis)
	}
	if check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("c1 pass_stands = %+v at the merged head, want yes", check.PassStands)
	}
	if slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool { return result.ID == "ci-run:41" }) {
		t.Fatalf("c1 holds %+v, want no result of run 41 at the older merged head, which is never read", check.Results)
	}
	requireNoCIReadOfGitHub(t, github, "the reads of the open and the merged head")
}

// One answer reads Dispatch's CI record of one head once, however many checks CI proves at it, and
// decides each from that read: a pass, a fail and a name the head carries no run of. An issue
// holding no check CI proves reads no record and has no ci member. GitHub is asked for no CI.
// Mutants: the record read once for each check rather than once for each head (three reads; fails);
// an issue's record read whatever its checks (a read for the ordinary issue; fails).
func TestCIResultReadsOneHeadOnceAndAnIssueWithoutOneNotAtAll(t *testing.T) {
	t.Parallel()
	options, github := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.store, options.ciRecord = storetest.Open(t), newCIRecordRig(t)
	reads := &countingCIReader{reader: cievents.StoreReader{Queryer: options.store.Pool}}
	options.ciEvidence = reads
	handler, database, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, "acme/widgets")
	issue := issueInRepository(t, handler, "RESC3", "acme/widgets", "Three checks")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("c1", ciCheckKept)+"\n"+
			ciCheckBlock("c2", `negative_control="`+ciCheckNegativeControl+`" ci_check="lint"`)+"\n"+
			ciCheckBlock("c3", `negative_control="`+ciCheckNegativeControl+`" ci_check="build"`))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	deliverCIRuns(t, options.ciRecord, "acme/widgets", headCommit, []map[string]any{completedRun(51, ciCheckRun, "success"), completedRun(52, "lint", "failure")})

	read := readResults(t, handler, issue.Key)
	assertDerived(t, checkOf(t, read, "c1"), 51, ciCheckRun, "success", "pass", headCommit)
	assertDerived(t, checkOf(t, read, "c2"), 52, "lint", "failure", "fail", headCommit)
	assertCI(t, checkOf(t, read, "c3"), "build", model.CIStateNoResult, "absent", ciUnconcludedLineOf("c3", "build", "absent"))
	if got := reads.reads.Load(); got != 1 {
		t.Fatalf("one answer read the head's CI record %d times, want once for three checks", got)
	}
	requireNoCIReadOfGitHub(t, github, "the read of three checks at one head")

	ordinary := issueOfProject(t, handler, "RESC3", "No check CI proves", twoChecks)
	writeHead(t, database, "acme/widgets", 8, newHeadCommit, "open", ordinary)
	if check := checkOf(t, readResults(t, handler, ordinary), "k1"); check.CI != nil {
		t.Fatalf("an ordinary check carries ci %+v, want none", check.CI)
	}
	if got := reads.reads.Load(); got != 1 {
		t.Fatalf("an issue holding no check CI proves read the CI record %d times, want none", got-1)
	}
	requireNoCIReadOfGitHub(t, github, "the read of an issue holding no check CI proves")
}

// The run's output title and summary are carried together cut to 2,000 runes, counted as runes
// and not bytes, between the conclusion and the run's URL, and the answer is not refused.
func TestCIResultCutsTheRunsOutputToTwoThousandRunes(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESCL", "acme/widgets", "Long summary")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	run := completedRun(61, ciCheckRun, "success")
	summary := strings.Repeat("é", 2500)
	run["output"] = map[string]any{"title": "Tests", "summary": summary}
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{run})

	result := checkOf(t, readResults(t, handler, issue.Key), "c1").Results
	if len(result) != 1 {
		t.Fatalf("c1 holds %+v, want its derived result", result)
	}
	output := string([]rune("Tests\n" + summary)[:2000])
	if want := "conclusion: success\n" + output + "\n" + ciRunURL(61); result[0].Observed != want {
		t.Fatalf("observed %d runes, want the conclusion, the output cut to 2,000 runes and the URL (%d runes)",
			len([]rune(result[0].Observed)), len([]rune(want)))
	}
}

// An issue Dispatch holds no open or merged pull request head of has no derived result: the check
// reads no_head, though Dispatch's CI record holds a pass of its run at a commit, and GitHub is
// asked for no CI. So does an issue whose one pull request closed without merging at that commit,
// whose head is no head.
func TestCIResultIsNoHeadForAnIssueWithNoPullRequest(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESCN", "acme/widgets", "No pull request")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(81, ciCheckRun, "success")})
	assertNoHead := func(what string) {
		t.Helper()
		check := checkOf(t, readResults(t, handler, issue.Key), "c1")
		assertCI(t, check, ciCheckRun, model.CIStateNoResult, "no_head", ciUnconcludedLineOf("c1", ciCheckRun, "no_head"))
		if len(check.Results) != 0 || check.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("%s: c1 holds %+v and pass_stands %+v, want no result and no pass", what, check.Results, check.PassStands)
		}
		requireNoCIReadOfGitHub(t, github, what)
	}

	assertNoHead("an issue with no pull request row")
	writeHead(t, database, "acme/widgets", 7, headCommit, "closed", issue.Key)
	assertNoHead("an issue whose pull request closed unmerged")
}

// The derived result is judged as a recorded result is: current at the head it was read at, and
// at another commit for a reader who names the head GitHub moved to while Dispatch still holds
// the old one. Once Dispatch holds the new head, the run at that head decides, and a head whose
// record holds no run of that name yet, only a run of another name, holds no result.
func TestCIResultIsCurrentAtTheHeadAndOlderOnceTheHeadMoves(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESCC", "acme/widgets", "Currency")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	deliverCIRuns(t, rig, "acme/widgets", headCommit, []map[string]any{completedRun(71, ciCheckRun, "success")})

	read := readResults(t, handler, issue.Key)
	stands := standsAt(t, read, "c1", "ci-run:71", "the derived result at the head", model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.Commit != headCommit {
		t.Fatalf("the derived result stands at %+v, want the head %s", stands.Basis, headCommit)
	}
	if passed := checkOf(t, read, "c1").PassStands; passed.Answer != model.PassStandsYes || !slices.Equal(passed.Roles, []string{"ci"}) {
		t.Fatalf("c1 pass_stands = %+v, want yes from ci", passed)
	}

	moved := readResultsAt(t, handler, issue.Key, newHeadCommit)
	standsAt(t, moved, "c1", "ci-run:71", "the derived result read at the head GitHub moved to", model.CommitOtherCommit, false)
	if passed := checkOf(t, moved, "c1").PassStands; passed.Answer != model.PassStandsNo {
		t.Fatalf("c1 pass_stands = %+v at the moved head, want no", passed)
	}

	deliverCIRuns(t, rig, "acme/widgets", newHeadCommit, []map[string]any{completedRun(72, "lint", "success")})
	writeHead(t, database, "acme/widgets", 7, newHeadCommit, "open", issue.Key)
	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	assertCI(t, check, ciCheckRun, model.CIStateNoResult, "absent", ciUnconcludedLineOf("c1", ciCheckRun, "absent"))
	if len(check.Results) != 0 {
		t.Fatalf("c1 holds %+v at a head no run has reached, want no result", check.Results)
	}
}

func TestAReadOnlyResultsReadStoresNothingAndAnswersAsAWriter(t *testing.T) {
	t.Parallel()
	t.Run("a before_merge result at the head of a pull request no row holds", func(t *testing.T) {
		t.Parallel()
		fixture := readOnlyResultsRig(t)
		rig, github := fixture.rig, fixture.github
		issue := issueInRepository(t, rig.handler, "RORP", "acme/widgets", "Opened after the record")
		uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
		recorded := decodeBody[recordedResult](t, recordResult(t, rig.handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
		github.answersPulls(openPullAt(91, issue.Key))

		readOnly, writer := readOnlyThenWriter(t, fixture, issue.Key, readOnlyDrive{
			pullAsks: 1,
			stored:   storedRows{heads: 1, events: 1},
		})
		for _, answered := range []struct {
			who  string
			read issueResults
		}{{"the read-only read", readOnly.read}, {"the writer's read", writer.read}} {
			stands := standsAt(t, answered.read, "k1", recorded.Result.ID,
				answered.who+" of a result at the head of a pull request no row held", model.CommitAtBasis, false)
			if stands.Basis == nil || stands.Basis.PullRequest == nil || *stands.Basis.PullRequest != 91 {
				t.Fatalf("%s stands the result at %+v, want pull request 91", answered.who, stands.Basis)
			}
		}
	})

	t.Run("after_merge and default_branch results beside a merge the read learns", func(t *testing.T) {
		t.Parallel()
		fixture := readOnlyResultsRig(t)
		rig, github := fixture.rig, fixture.github
		issue := issueInRepository(t, rig.handler, "RORB", "acme/widgets", "Merged into an integration branch")
		uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md",
			":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n\n"+
				afterMergeAndDefaultChecks)
		record := func(check, commit string) string {
			return decodeBody[recordedResult](t, recordResult(t, rig.handler, issue.Key, resultBody(check, "pass", commit, nil))).Result.ID
		}
		atHead := record("k1", headCommit)
		atMerge := record("k4", baseMergeCommit)
		onIntegration := record("k4", integrationCommit)
		onDefault := record("k4", mergeCommit)
		onTrunk := record("k5", mergeCommit)
		landingMerge := strings.Repeat("f1", 20)
		landingAt := time.Date(2026, time.November, 6, 7, 15, 8, 0, time.UTC)
		if err := delivery.UpsertPullRequestHead(context.Background(), rig.database.Pool, nil, withTestPullIDs(delivery.PullRequestHead{
			Repo: "acme/widgets", Number: 51, HeadSHA: baseMergeCommit,
			HeadRef: "integration/x", BaseRef: "main", State: "merged",
			MergeCommitSHA: landingMerge, MergedAt: &landingAt, EventAt: &landingAt,
		})); err != nil {
			t.Fatalf("store the integration branch's landing on main: %v", err)
		}
		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
			values ('acme/widgets', $1, $2, true, $3)
		`, mergeCommit, landingMerge, landingAt); err != nil {
			t.Fatalf("store the fixture's commit-history facts: %v", err)
		}
		github.answersPulls(func(repo, sha string) string {
			if sha != headCommit {
				return `[]`
			}
			repoID, pullID := testPullIDs(repo, 50)
			return fmt.Sprintf(`[{"id":%d,"number":50,"title":%q,"body":"","html_url":"https://github.com/%s/pull/50",
				"state":"closed","merged_at":"2026-11-05T07:15:08Z","merge_commit_sha":%q,
				"updated_at":"2026-11-05T07:15:08Z",
				"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"integration/x","repo":{"id":%d,"full_name":%q}}}]`,
				pullID, issue.Key+" the work", repo, baseMergeCommit, headCommit, repoID, repo, repoID, repo)
		})
		github.answersCompare(func(base, head string) string {
			if base == "main" && head == mergeCommit {
				return "behind"
			}
			return "diverged"
		})

		readOnly, writer := readOnlyThenWriter(t, fixture, issue.Key, readOnlyDrive{
			pullAsks:    1,
			compareAsks: 3,
			stored:      storedRows{heads: 1, branches: 4, events: 2},
		})
		var finalized delivery.PullRequestFinalizedEventPayload
		if err := rig.database.Pool.QueryRow(t.Context(), `select payload from events
			where issue_key = $1 and type = 'pull_request.finalized'`, issue.Key).Scan(&finalized); err != nil {
			t.Fatalf("read the finalized event from the writer's results read: %v", err)
		}
		wantFinalized := delivery.PullRequestFinalizedEventPayload{Repository: "acme/widgets", Number: 50,
			Head: headCommit, Merge: baseMergeCommit, State: "merged", Base: "integration/x"}
		if finalized != wantFinalized {
			t.Fatalf("the writer's results read appended %+v, want %+v", finalized, wantFinalized)
		}
		for _, answered := range []struct {
			who  string
			read issueResults
		}{{"the read-only read", readOnly.read}, {"the writer's read", writer.read}} {
			compared := checkOf(t, answered.read, "k4").ComparedWith
			if len(compared) != 1 || compared[0].Branch != "main" || compared[0].MergeCommit != landingMerge {
				t.Fatalf("%s compares after_merge with %+v, want main at %s", answered.who, compared, landingMerge)
			}
			stands := standsAt(t, answered.read, "k1", atHead, answered.who+" of the merged head", model.CommitAtBasis, false)
			if stands.Basis == nil || stands.Basis.PullRequest == nil || *stands.Basis.PullRequest != 50 {
				t.Fatalf("%s stands the merged head at %+v, want pull request 50", answered.who, stands.Basis)
			}
			standsAt(t, answered.read, "k4", atMerge, answered.who+" at the side merge", model.CommitOtherCommit, false)
			standsAt(t, answered.read, "k4", onIntegration, answered.who+" on the side branch", model.CommitOtherCommit, false)
			after := standsAt(t, answered.read, "k4", onDefault, answered.who+" at a commit of main", model.CommitAtBasis, false)
			if after.Basis == nil || after.Basis.Branch != "main" || after.Basis.MergeCommit != landingMerge {
				t.Fatalf("%s stands the after_merge result at %+v, want main at %s", answered.who, after.Basis, landingMerge)
			}
			placed := standsAt(t, answered.read, "k5", onTrunk, answered.who+" at a commit of main", model.CommitAtBasis, false)
			if placed.Basis == nil || placed.Basis.Branch != "main" {
				t.Fatalf("%s stands the result at %+v, want branch main", answered.who, placed.Basis)
			}
		}
	})
}

type readOnlyResultsGitHub struct {
	mu          sync.Mutex
	pulls       func(repo, sha string) string
	compare     func(base, head string) string
	pullAsks    int
	compareAsks int
}

func (g *readOnlyResultsGitHub) answersPulls(body func(repo, sha string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = body
}

func (g *readOnlyResultsGitHub) answersCompare(status func(base, head string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.compare = status
}

func (g *readOnlyResultsGitHub) asks() (pulls, compares int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pullAsks, g.compareAsks
}

type readOnlyResultsFixture struct {
	rig       *brokerTokenRig
	github    *readOnlyResultsGitHub
	stamps    *clocktest.Fake
	documents *clocktest.Fake
}

func readOnlyResultsRig(t *testing.T) readOnlyResultsFixture {
	t.Helper()
	pemText := fixtureAppPEM(t)
	github := &readOnlyResultsGitHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner")+"/"+r.PathValue("repo") != "acme/widgets" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		github.mu.Lock()
		github.pullAsks++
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
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		github.mu.Lock()
		github.compareAsks++
		status := github.compare
		github.mu.Unlock()
		answer := "diverged"
		if status != nil {
			answer = status(base, head)
		}
		fmt.Fprintf(w, `{"status":%q}`, answer)
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	documents := clocktest.New(time.Now())
	rig := newBrokerTokenRigOn(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: upstream,
		documentClock: documents,
	})
	return readOnlyResultsFixture{rig: rig, github: github, stamps: standingResultsClock(rig.served), documents: documents}
}

type storedRows struct {
	heads, branches, events int
}

func countStoredRows(t *testing.T, database *store.Store) storedRows {
	t.Helper()
	var rows storedRows
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from pull_request_heads), (select count(*) from branch_commits),
			(select count(*) from events)
	`).Scan(&rows.heads, &rows.branches, &rows.events); err != nil {
		t.Fatalf("count the stored rows: %v", err)
	}
	return rows
}

type readOnlyDrive struct {
	pullAsks, compareAsks int
	stored                storedRows
}

type timedResultsRead struct {
	body string
	read issueResults
	at   time.Time
}

func readResultsTimed(t *testing.T, what string, at time.Time, serve func() *httptest.ResponseRecorder) timedResultsRead {
	t.Helper()
	response := serve()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return timedResultsRead{body: response.Body.String(), read: decodeBody[issueResults](t, response), at: at}
}

func readOnlyThenWriter(t *testing.T, fixture readOnlyResultsFixture, issueKey string, drive readOnlyDrive) (readOnly, writer timedResultsRead) {
	t.Helper()
	rig, github, stamps := fixture.rig, fixture.github, fixture.stamps
	caller := newBrokerCaller(t)
	const token = "a-token-that-only-reads"
	rig.broker.Says(token, readOnlyToken(caller.jkt))
	path := "/api/v1/issues/" + issueKey + "/results"
	settleAndQuiesce(t, rig, fixture.documents)
	before := countStoredRows(t, rig.database)
	drives := []struct {
		what  string
		serve func() *httptest.ResponseRecorder
		drive readOnlyDrive
	}{
		{"the first read-only read", func() *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
		}, readOnlyDrive{pullAsks: drive.pullAsks, compareAsks: drive.compareAsks}},
		{"the second read-only read", func() *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
		}, readOnlyDrive{pullAsks: drive.pullAsks, compareAsks: drive.compareAsks}},
		{"the writer's read", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		}, drive},
	}
	reads := make([]timedResultsRead, 0, len(drives))
	for _, step := range drives {
		pulls, compares := github.asks()
		stamps.Advance(time.Second)
		reads = append(reads, readResultsTimed(t, step.what, stamps.Now(), step.serve))
		pullsAfter, comparesAfter := github.asks()
		if pullsAfter-pulls != step.drive.pullAsks || comparesAfter-compares != step.drive.compareAsks {
			t.Fatalf("%s asked GitHub for a commit's pull requests %d times and made %d compare reads, want %d and %d",
				step.what, pullsAfter-pulls, comparesAfter-compares, step.drive.pullAsks, step.drive.compareAsks)
		}
		after := countStoredRows(t, rig.database)
		stored := storedRows{heads: after.heads - before.heads, branches: after.branches - before.branches, events: after.events - before.events}
		if stored != step.drive.stored {
			t.Fatalf("%s left %d more pull request heads, %d more branch answers and %d more events, want %d, %d and %d",
				step.what, stored.heads, stored.branches, stored.events,
				step.drive.stored.heads, step.drive.stored.branches, step.drive.stored.events)
		}
	}
	first := answerButReadTimes(t, "the first read-only read", reads[0])
	if second := answerButReadTimes(t, "the second read-only read", reads[1]); second != first {
		t.Fatalf("the second read-only read answered\n%s\nwant the first's answer on the same state\n%s", second, first)
	}
	if writer := answerButReadTimes(t, "the writer's read", reads[2]); writer != first {
		t.Fatalf("the read-only read answered\n%s\nwant the writer's answer on the same state\n%s", first, writer)
	}
	return reads[0], reads[2]
}

func answerButReadTimes(t *testing.T, who string, answered timedResultsRead) string {
	t.Helper()
	var read issueResults
	if err := json.Unmarshal([]byte(answered.body), &read); err != nil {
		t.Fatalf("decode %s: %v", who, err)
	}
	clearReadTime := func(basis *model.CheckBasis) {
		if basis == nil || basis.LearnedAt == nil || basis.LearnedAt.Kind != model.BasisLearnedReadAt {
			return
		}
		if at := basis.LearnedAt.At; !at.Equal(answered.at) {
			t.Fatalf("%s learned the head %s at %s, want the read's own moment, %s", who, basis.Commit, at, answered.at)
		}
		basis.LearnedAt.At = time.Time{}
	}
	for index := range read.Checks {
		check := &read.Checks[index]
		for basis := range check.ComparedWith {
			clearReadTime(&check.ComparedWith[basis])
		}
		for subject := range check.PassStands.Subjects {
			clearReadTime(&check.PassStands.Subjects[subject].Basis)
		}
		for result := range check.Results {
			if stands := check.Results[result].CommitStands; stands != nil {
				clearReadTime(stands.Basis)
			}
		}
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode %s: %v", who, err)
	}
	return string(encoded)
}

func resultRowsOn(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from check_results where check_issue_key = $1
	`, key).Scan(&count); err != nil {
		t.Fatalf("count %s's results: %v", key, err)
	}
	return count
}

// A linked pull request Dispatch cannot read counts as no link, as one GitHub answers 404 for
// does: GitHub refuses the App's token acme/tools' pull requests with the 403 that is no rate
// limit, which no retry changes until someone gives the App the repository. So a commit only
// acme/tools holds is refused RESULT_COMMIT_UNKNOWN, naming the issue's own repository alone as
// one that holds no such commit, since the record never asked acme/tools about its commits, and
// nothing is stored. The refusal names acme/tools#7 as a linked pull request Dispatch could not
// read, with its reason, and says to grant the App acme/tools or link a readable pull request:
// the issue already links one, so telling the caller only to link one would leave it nothing to
// do. Read as a read that did not answer, the result would be stored under acme/tools, at a
// commit no readable repository was shown to hold, or refused for a retry no retry can answer.
func TestALinkedPullRequestDispatchCannotReadCountsAsNoLink(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	linked := &linkedGitHub{
		held:     map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {linkedCommit}},
		pulls:    map[string]string{"acme/tools#7": "open"},
		refusing: []string{"acme/tools"},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELU", "acme/widgets", "A linked repository the App cannot read").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := recordResult(t, handler, issue, resultBody("k1", "pass", linkedCommit, nil))

	code, _ := refusalOf(t, recorded)
	if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
	if rows := resultRowsOn(t, database, issue); rows != 0 {
		t.Errorf("the refused result left %d check_results rows, want none", rows)
	}
	if reads, _ := linked.counts("acme/tools"); reads != 1 {
		t.Errorf("the record read the state of acme/tools' linked pull request %d times, want once", reads)
	}
}

// A read of a linked pull request that did not answer leaves the record to be made again: a
// rate limit, which GitHub tells from a refusal by its headers, and a 500 are reads that a later
// one may answer, and the linked repository may hold the commit. So the record is refused 502
// GITHUB_UNREADABLE, naming that repository, the commit and GitHub's own message, and telling
// the caller to record the result again; a rate limit names GitHub's wait, in the sentence and in
// Retry-After. Nothing is stored. Stored, the result would sit under a repository no read showed
// to hold its commit. The installation token mint is such a read too, and a 403 on it — GitHub's
// answer for a suspended installation — is refused the same way, the sentence naming the mint as
// the read that failed. An error that carries GitHub's body, as the mint's does, carries it as
// githubapp.ShownBody shows it, its first 512 characters and its size, so half a megabyte that is
// not JSON never comes to the refusal whole. That page opens with characters of three bytes, so
// its 512 characters take more than githubapp.ReasonBytes, and githubapp.Reason's cut, which bounds
// the whole reason to its first 1024 bytes, is the bound that acts on it: the refusal holds the
// start of the page and says it was cut.
func TestALinkedReadThatDidNotAnswerRefusesTheRecordForNow(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	for _, row := range []struct {
		name       string
		unanswered func(*linkedGitHub)
		retryAfter string
		longest    int
	}{
		{
			name:       "a rate-limited read",
			unanswered: func(linked *linkedGitHub) { linked.rateLimited = []string{"acme/tools"} },
			retryAfter: "60",
		},
		{
			name:       "a read GitHub answered 500",
			unanswered: func(linked *linkedGitHub) { linked.erroring = []string{"acme/tools"} },
		},
		{
			name: "a read whose error carries half a megabyte that is not JSON, opening with three-byte characters",
			unanswered: func(linked *linkedGitHub) {
				linked.unminted = []string{"acme/tools"}
				linked.mintStatus, linked.mintBody = http.StatusBadGateway, "<html>"+strings.Repeat("€", 280)+strings.Repeat("x", 1<<19)+"</html>"
			},
			longest: githubapp.ReasonBytes + 512,
		},
		{
			name: "an installation token mint GitHub refused 403",
			unanswered: func(linked *linkedGitHub) {
				linked.unminted = []string{"acme/tools"}
				linked.mintStatus, linked.mintBody = http.StatusForbidden, `{"message":"This installation has been suspended"}`
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			linked := &linkedGitHub{
				held:  map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {linkedCommit}},
				pulls: map[string]string{"acme/tools#7": "open"},
			}
			row.unanswered(linked)
			handler, database := linkedRepositoriesGitHub(t, linked)
			issue := issueInRepository(t, handler, "RELL", "acme/widgets", "A linked read that did not answer").Key
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
			linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
			eventsBefore := resultEventsOn(t, database, issue)

			recorded := recordResult(t, handler, issue, resultBody("k1", "pass", linkedCommit, nil))

			code, text := refusalOf(t, recorded)
			if recorded.Code != http.StatusBadGateway || code != "GITHUB_UNREADABLE" {
				t.Fatalf("status=%d body=%s, want 502 GITHUB_UNREADABLE", recorded.Code, recorded.Body.String())
			}
			if got := recorded.Header().Get("Retry-After"); got != row.retryAfter {
				t.Errorf("the refusal carries Retry-After %q, want %q", got, row.retryAfter)
			}
			if row.longest > 0 && len(text) > row.longest {
				t.Errorf("the refusal runs to %d bytes, want at most %d", len(text), row.longest)
			}
			if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
				t.Errorf("the refused result appended %d result.recorded events, want none", stored)
			}
			if rows := resultRowsOn(t, database, issue); rows != 0 {
				t.Errorf("the refused result left %d check_results rows, want none", rows)
			}
		})
	}
}

// A read of the issue's own repository that did not answer, beside a read of a linked pull
// request that did not answer, refuses the record for now, as the linked read alone does where
// GitHub proved the issue's own repository does not hold the commit
// (TestALinkedReadThatDidNotAnswerRefusesTheRecordForNow): neither read showed any repository to
// hold the commit, and acme/tools may hold it. So the record is 502 GITHUB_UNREADABLE naming
// acme/tools, the commit and GitHub's message, and telling the caller to record the result
// again, and nothing is stored. Stored under acme/widgets, as a record whose every linked read
// answered is, the result would sit at a commit no read showed any repository to hold.
func TestAnUnreadOwnRepositoryBesideALinkedReadThatDidNotAnswerRefusesTheRecordForNow(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	linked := &linkedGitHub{
		held:     map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {linkedCommit}},
		pulls:    map[string]string{"acme/tools#7": "open"},
		failing:  []string{"acme/widgets"},
		erroring: []string{"acme/tools"},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELW", "acme/widgets", "Two reads that did not answer").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := recordResult(t, handler, issue, resultBody("k1", "pass", linkedCommit, nil))

	code, _ := refusalOf(t, recorded)
	if recorded.Code != http.StatusBadGateway || code != "GITHUB_UNREADABLE" {
		t.Fatalf("status=%d body=%s, want 502 GITHUB_UNREADABLE", recorded.Code, recorded.Body.String())
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
	if rows := resultRowsOn(t, database, issue); rows != 0 {
		t.Errorf("the refused result left %d check_results rows, want none", rows)
	}
}

// A failed read of Dispatch's own list of the issue's links refuses the record, whatever GitHub
// said of the issue's own repository: a linked repository may hold the commit and the record
// cannot tell, so stored, the result would sit at a commit no read showed any repository to
// hold, in the first row one GitHub proved acme/widgets does not hold. The record answers 500
// INTERNAL and stores nothing, and the caller records the result again. The table of the links
// is renamed out of the read's reach once the issue links acme/tools#7, so the record's read of
// them fails as a read of a row the database cannot read does, and no linked pull request is
// read from GitHub. Where GitHub answers for acme/widgets, a result at a commit it holds is still
// stored, since the links are read only where GitHub does not say the issue's own repository
// holds the commit: so nothing the record reads before the links fails on the renamed table.
func TestAFailedReadOfTheLinkedRepositoriesRefusesTheRecord(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	for _, row := range []struct {
		name            string
		failing         []string
		ownCommitStored bool
	}{
		{name: "GitHub proved the issue's own repository does not hold the commit", ownCommitStored: true},
		{name: "GitHub's read of the issue's own repository did not answer", failing: []string{"acme/widgets"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			linked := &linkedGitHub{
				held:    map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {linkedCommit}},
				pulls:   map[string]string{"acme/tools#7": "open"},
				failing: row.failing,
			}
			handler, database := linkedRepositoriesGitHub(t, linked)
			issue := issueInRepository(t, handler, "RELD", "acme/widgets", "A failed read of the links").Key
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
			linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
			if _, err := database.Pool.Exec(context.Background(),
				`alter table issue_external_links rename to issue_external_links_unreadable`); err != nil {
				t.Fatalf("make the issue's links unreadable: %v", err)
			}
			eventsBefore := resultEventsOn(t, database, issue)
			stateReadsBefore, _ := linked.counts("acme/tools")

			recorded := recordResult(t, handler, issue, resultBody("k1", "pass", linkedCommit, nil))

			if code, _ := refusalOf(t, recorded); recorded.Code != http.StatusInternalServerError || code != "INTERNAL" {
				t.Fatalf("status=%d body=%s, want 500 INTERNAL", recorded.Code, recorded.Body.String())
			}
			if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
				t.Errorf("the refused result appended %d result.recorded events, want none", stored)
			}
			if rows := resultRowsOn(t, database, issue); rows != 0 {
				t.Errorf("the refused result left %d check_results rows, want none", rows)
			}
			if stateReads, _ := linked.counts("acme/tools"); stateReads != stateReadsBefore {
				t.Errorf("the record read the state of acme/tools' linked pull request %d times, want never",
					stateReads-stateReadsBefore)
			}
			if !row.ownCommitStored {
				return
			}
			if atOwn := recordResult(t, handler, issue, resultBody("k1", "pass", headCommit, nil)); atOwn.Code != http.StatusCreated {
				t.Fatalf("a result at a commit acme/widgets holds, with the links unreadable: status=%d body=%s, want 201",
					atOwn.Code, atOwn.Body.String())
			}
		})
	}
}

// A linked result's other_commit and unknown answers name the linked repository that decided
// them (commit_stands.repo), so a reader names acme/tools and not the issue's own repository,
// which has nothing to say about that commit; an answer about the issue's own repository names
// none. The `before_merge` result at a commit acme/tools holds that heads no pull request is at
// another commit of acme/tools while the App reads acme/tools, and unknown, since the App cannot
// read it, where GitHub hides acme/tools from it. The `after_merge` result at a commit of
// acme/tools its main does not carry walks acme/tools' main and is at another commit of it.
func TestALinkedResultsAnswerNamesItsRepository(t *testing.T) {
	t.Parallel()
	const (
		oldCommit = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"
		offBranch = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
		ownCommit = "9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c"
	)
	t.Run("the App reads the linked repository", func(t *testing.T) {
		t.Parallel()
		linked := &linkedGitHub{
			held: map[string][]string{
				"acme/widgets": {ownCommit},
				"acme/tools":   {oldCommit, offBranch, headCommit},
			},
			pulls: map[string]string{"acme/tools#7": "merged"},
			merged: map[string]linkedMerge{"acme/tools#7": {title: "The linked work", headRef: "work", headSHA: headCommit,
				base: "main", mergeCommit: headCommit, mergedAt: "2026-11-20T12:00:00Z"}},
			heads: map[string]int{},
		}
		handler, database := linkedRepositoriesGitHub(t, linked)
		issue := issueInRepository(t, handler, "RELS", "acme/widgets", "Answers that name the linked repository").Key
		uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
		linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
		writeKnownMergeOnBase(t, database, "acme/tools", 7, headCommit, "", "main", headCommit)

		atOld := recordStored(t, handler, issue, "k1", oldCommit)
		own := recordStored(t, handler, issue, "k1", ownCommit)
		afterMerge := recordStored(t, handler, issue, "k2", offBranch)

		read := readResults(t, handler, issue)
		for _, answer := range []struct {
			check, id, what, stands, repo string
		}{
			{"k1", atOld.ID, "a before_merge result at a commit of acme/tools that heads no pull request", model.CommitOtherCommit, "acme/tools"},
			{"k1", own.ID, "a before_merge result at a commit of the issue's own repository that heads no pull request", model.CommitOtherCommit, ""},
			{"k2", afterMerge.ID, "an after_merge result at a commit of acme/tools its main does not carry", model.CommitOtherCommit, "acme/tools"},
		} {
			if stands := standsAt(t, read, answer.check, answer.id, answer.what, answer.stands, false); stands.Repo != answer.repo {
				t.Errorf("%s stands %+v naming the repository %q, want %q", answer.what, stands, stands.Repo, answer.repo)
			}
		}
	})
	t.Run("GitHub hides the linked repository from the App", func(t *testing.T) {
		t.Parallel()
		linked := &linkedGitHub{
			held:   map[string][]string{"acme/tools": {oldCommit, headCommit}},
			pulls:  map[string]string{"acme/tools#7": "open"},
			heads:  map[string]int{},
			hidden: []string{"acme/tools"},
		}
		handler, database := linkedRepositoriesGitHub(t, linked)
		issue := issueInRepository(t, handler, "RELH", "acme/widgets", "An unknown answer that names the linked repository").Key
		uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
		linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
		writeHead(t, database, "acme/tools", 7, headCommit, "open", "")

		atOld := recordStored(t, handler, issue, "k1", oldCommit)

		stands := standsAt(t, readResults(t, handler, issue), "k1", atOld.ID,
			"a before_merge result at a commit of a linked repository the App cannot read", model.CommitUnknown, false)
		if stands.Reason != model.ReasonRepositoryUnreadable || stands.Repo != "acme/tools" {
			t.Fatalf("that result stands %+v, want unknown for the reason %q naming acme/tools", stands, model.ReasonRepositoryUnreadable)
		}
	})
}

// A pull request row an earlier release stored under a name no repository GitHub could hold —
// `acme/..`, the name a repository rename stored before the routes held names to GitHub's rule
// gave its rows — is read for a check CI proves without any GitHub path built from that name: its
// halves would go into the paths as they are, and `..` asks about a path above the repository's,
// so the read splits the name with refs.SplitGitHubRepo first.
func TestACIReadOfAStoredHeadRowSendsGitHubNoNameItDoesNotAllow(t *testing.T) {
	t.Parallel()
	pemText := fixtureAppPEM(t)
	var mu sync.Mutex
	var above []string
	upstream := githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			if strings.Contains(r.URL.Path, "/../") || strings.HasSuffix(r.URL.Path, "/..") {
				mu.Lock()
				above = append(above, r.Method+" "+r.URL.Path)
				mu.Unlock()
			}
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
			case strings.HasSuffix(r.URL.Path, "/installation"):
				_, _ = fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
			case strings.HasSuffix(r.URL.Path, "/check-runs"):
				_, _ = fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
			case r.URL.Path == "/repos/acme/widgets":
				_, _ = fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main"}`)
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
			}
		},
	})
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: upstream,
		stagedCI:      true,
	})
	issue := issueInRepository(t, handler, "RESCB", "acme/widgets", "A stored head row GitHub does not allow")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/..", 7, headCommit, "open", issue.Key)

	readResults(t, handler, issue.Key)

	mu.Lock()
	defer mu.Unlock()
	if len(above) != 0 {
		t.Fatalf("the results read sent GitHub %d requests whose path climbs above a repository: %v", len(above), above)
	}
}

func servedCheckMembers(t *testing.T, handler http.Handler, issue string) map[string]map[string]json.RawMessage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	read := decodeBody[struct {
		Checks []map[string]json.RawMessage `json:"checks"`
	}](t, response)
	checks := map[string]map[string]json.RawMessage{}
	for _, check := range read.Checks {
		var id string
		if err := json.Unmarshal(check["block_id"], &id); err != nil {
			t.Fatalf("read a check's block id from %s: %v", response.Body.String(), err)
		}
		checks[id] = check
	}
	return checks
}

func requireCheckMember(t *testing.T, checks map[string]map[string]json.RawMessage, blockID, name, want string) {
	t.Helper()
	check, ok := checks[blockID]
	if !ok {
		t.Fatalf("the results read serves no check %s", blockID)
	}
	held, present := check[name]
	switch {
	case want == "" && present:
		t.Errorf("check %s serves %s = %s, want the key left out", blockID, name, held)
	case want != "" && string(held) != want:
		t.Errorf("check %s serves %s = %s (present %t), want %s", blockID, name, held, present, want)
	}
}
