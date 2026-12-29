package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const carryIssue = "ACME-1"
const carrySession = "ses-carry-tester"
const carryReason = "merge of main only"
const carryPath = "/api/v1/issues/" + carryIssue + "/results"
const carryWritePath = "/api/v1/issues/" + carryIssue + "/result-carries"

func newCarryRig(t *testing.T, verification string) *marksRig {
	t.Helper()
	r := newMarksRig(t, 1)
	uploadDocument(t, r.handler, "/api/v1/issues/"+carryIssue, "verification.md", verification)
	holdRole(t, r.handler, carryIssue, "tester", carrySession)
	r.writeHead(t, marksOwnRepo, 70, carryIssue, prEventOf("opened", formerA, 0))
	return r
}

func carryBody(from, to string) map[string]any {
	return map[string]any{
		"actor": map[string]string{"kind": "session", "id": carrySession},
		"check": "k1", "commit": to, "carried_from": from, "reason": carryReason,
	}
}

func (r *marksRig) carrySourceResult(t *testing.T, commit, verdict string) string {
	t.Helper()
	return recordResultAsSession(t, r.handler, carryIssue, carrySession, resultBody("k1", verdict, commit, map[string]any{
		"run": "bun test source.test.ts", "surface": "api", "negative_control": "Removed the guard and the run failed.",
	})).ID
}

func (r *marksRig) requireNoCarryWrite(t *testing.T) {
	t.Helper()
	var rows, events int
	err := r.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from check_results where commit_sha = $1),
		       (select count(*) from events where issue_key = $2 and type = 'result.recorded' and payload->>'commit_sha' = $1)
	`, formerB, carryIssue).Scan(&rows, &events)
	if err != nil || rows != 0 || events != 0 {
		t.Fatalf("carry left %d result rows and %d result events at the new head, want none (read error: %v)", rows, events, err)
	}
}

func requireCarryRefusal(t *testing.T, res *httptest.ResponseRecorder, status int, code string, names ...string) {
	t.Helper()
	if res.Code != status || responseCode(t, res) != code {
		t.Fatalf("carry = HTTP %d %s, want HTTP %d %s", res.Code, res.Body, status, code)
	}
	for _, name := range names {
		if !strings.Contains(res.Body.String(), name) {
			t.Errorf("carry refusal %s does not name %q: %s", code, name, res.Body)
		}
	}
}

func requireCarryAt(t *testing.T, handler http.Handler, commit, id string) {
	t.Helper()
	read := bearerRequest(t, handler, http.MethodGet, carryPath+"?at="+commit, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read at %s: HTTP %d %s", commit, read.Code, read.Body)
	}
	check := decodeBody[issueResults](t, read).Checks[0]
	if check.PassStands.Answer != "yes" || check.PassStands.Commit != commit || len(check.PassStands.Results) != 1 || check.PassStands.Results[0] != id {
		t.Fatalf("result %s does not stand at %s: %+v", id, commit, check.PassStands)
	}
	if !strings.Contains(read.Body.String(), `"carried_from":"`+formerA+`"`) || !strings.Contains(read.Body.String(), "carried from "+formerA+": "+carryReason) {
		t.Fatalf("results read does not show carry provenance: %s", read.Body)
	}
}

func TestACarriedPassIsStoredAsAPassAtTheNewCommit(t *testing.T) {
	t.Parallel()
	for _, path := range []string{carryWritePath, "/api/v2/issues/" + carryIssue + "/result-carries"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, twoChecks)
			recordResultAsSession(t, r.handler, carryIssue, carrySession, resultBody("k1", "pass", formerA, map[string]any{
				"run": "go test older_copy.go", "surface": "cli",
			}))
			r.carrySourceResult(t, formerA, "pass")
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
			dry := bearerRequest(t, r.handler, http.MethodPost, path+"/dry-run", carryBody(formerA, formerB))
			if dry.Code != http.StatusOK {
				t.Fatalf("carry dry run = HTTP %d %s, want 200", dry.Code, dry.Body)
			}
			r.requireNoCarryWrite(t)
			res := bearerRequest(t, r.handler, http.MethodPost, path, carryBody(formerA, formerB))
			if res.Code != http.StatusCreated {
				t.Fatalf("carry = HTTP %d %s, want 201", res.Code, res.Body)
			}
			stored := decodeBody[recordedResult](t, res)
			got := stored.Result
			if got.Verdict != "pass" || got.CommitSHA != formerB || got.Session != carrySession || got.Role != "tester" || got.Run != "bun test source.test.ts" || got.Surface != "api" || got.NegativeControl != "Removed the guard and the run failed." {
				t.Fatalf("stored carry has wrong provenance or evidence: %+v", got)
			}
			if !strings.Contains(res.Body.String(), `"carried_from":"`+formerA+`"`) {
				t.Fatalf("carry response does not show its source: %s", res.Body)
			}
			if want := "carried from " + formerA + ": " + carryReason; got.Observed != want {
				t.Fatalf("stored observed = %q, want %q", got.Observed, want)
			}
			if got := decodeBody[struct{ Line string }](t, dry).Line; got != stored.Line || !strings.Contains(got, "carried from "+formerA+": "+carryReason) {
				t.Fatalf("dry-run line %q does not match recorded carry line %q", got, stored.Line)
			}
			requireCarryAt(t, r.handler, formerB, got.ID)
		})
	}
}

func TestACarryRefusesASourceWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"", " \t\n"} {
		t.Run(fmt.Sprintf("%q", control), func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, twoChecks)
			id := r.carrySourceResult(t, formerA, "pass")
			seedExec(t, r.database, "the historical source pass's control",
				`update check_results set negative_control = $1 where id = $2`, control, id)
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
			for _, path := range []string{carryWritePath, "/api/v2/issues/" + carryIssue + "/result-carries"} {
				for _, suffix := range []string{"", "/dry-run"} {
					res := bearerRequest(t, r.handler, http.MethodPost, path+suffix, carryBody(formerA, formerB))
					requireCarryRefusal(t, res, http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED", "k1", "negative_control")
					r.requireNoCarryWrite(t)
				}
			}
		})
	}
}

func TestACarryIsTakenBetweenAnyHeadsOfOneLinkedOrParentPullRequest(t *testing.T) {
	t.Parallel()
	const parentRepo = "acme-upstream/widgets"
	for _, row := range []struct {
		name, repo, issue, readVia, commitRepo string
		ownHeldBoth                            bool
	}{
		{name: "a linked pull request", repo: marksLinkedRepo, commitRepo: marksLinkedRepo},
		{name: "a linked pull request whose repository sorts before the issue's own, which learned both later",
			repo: marksLinkedRepo, commitRepo: marksLinkedRepo, ownHeldBoth: true},
		{name: "a parent's pull request read through the issue's repository", repo: parentRepo, issue: carryIssue, readVia: marksOwnRepo},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, twoChecks)
			r.head(t, row.repo, 80, formerC, "open", row.issue)
			if row.readVia == "" {
				r.link(t, carryIssue, "https://github.com/"+row.repo+"/pull/80")
			} else {
				r.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 80`, row.readVia, row.repo)
			}
			r.formerHead(t, row.repo, 80, formerA)
			r.formerHead(t, row.repo, 80, formerB)
			if row.ownHeldBoth {
				r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
				r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerB, formerC, 20))
			}
			r.carrySourceResult(t, formerA, "pass")
			for _, to := range []struct{ name, commit string }{{"the current head", formerC}, {"another former head", formerB}} {
				res := bearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(formerA, to.commit))
				if res.Code != http.StatusCreated {
					t.Fatalf("carry from a former head to %s = HTTP %d %s, want 201", to.name, res.Code, res.Body)
				}
				repo := storedCommitRepo(t, r.database, decodeBody[recordedResult](t, res).Result)
				if deref(repo) != row.commitRepo {
					t.Errorf("carry from a former head to %s stored commit_repo %q, want %q", to.name, deref(repo), row.commitRepo)
				}
			}
		})
	}
}

func TestACarryFromAnotherPullRequestIsRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"another pull request", "no pull request", "closed without a merge", "merged before heads were kept", "the parent's head and the fork's former head"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, twoChecks)
			source := formerC
			if name == "another pull request" {
				r.writeHead(t, marksOwnRepo, 71, carryIssue, prEventOf("opened", source, 0))
			}
			r.carrySourceResult(t, source, "pass")
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
			if name == "closed without a merge" {
				source = formerA
				r.carrySourceResult(t, source, "pass")
				r.writeHead(t, marksOwnRepo, 70, carryIssue, prEventOf("closed", formerB, 20))
			}
			if name == "the parent's head and the fork's former head" {
				source = formerA
				r.carrySourceResult(t, source, "pass")
				r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerC, formerD, 20))
				const parentRepo = "acme-upstream/widgets"
				r.head(t, parentRepo, 70, formerB, "open", carryIssue)
				r.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, marksOwnRepo, parentRepo)
				r.formerHead(t, parentRepo, 70, formerE)
			}
			if name == "merged before heads were kept" {
				source = formerA
				r.carrySourceResult(t, source, "pass")
				r.writeHead(t, marksOwnRepo, 70, carryIssue, prEventOf("merged", formerB, 20))
				if _, err := r.database.Pool.Exec(context.Background(), `delete from pull_request_former_heads where repo = $1 and number = 70`, marksOwnRepo); err != nil {
					t.Fatal(err)
				}
			}
			res := bearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(source, formerB))
			requireCarryRefusal(t, res, http.StatusConflict, "CARRY_SOURCE_NOT_IN_PULL_REQUEST", source, formerB)
			r.requireNoCarryWrite(t)
		})
	}
}

func TestACarryFromACommitWithoutAPassIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, state string }{{"fail", "fail"}, {"retracted", "no_result"}, {"conflict", "pass_and_fail"}, {"older revision", "no_result"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, twoChecks)
			switch row.name {
			case "fail":
				r.carrySourceResult(t, formerA, "fail")
			case "retracted":
				id := r.carrySourceResult(t, formerA, "pass")
				if res := retractAsSession(t, r.handler, id, carrySession, "Read the wrong run."); res.Code != http.StatusCreated {
					t.Fatalf("retract source: HTTP %d %s", res.Code, res.Body)
				}
			case "conflict":
				r.carrySourceResult(t, formerA, "pass")
				r.carrySourceResult(t, formerA, "fail")
			case "older revision":
				r.carrySourceResult(t, formerA, "pass")
				uploadDocument(t, r.handler, "/api/v1/issues/"+carryIssue, "verification.md", siblingChecksReworded)
			}
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
			res := bearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(formerA, formerB))
			requireCarryRefusal(t, res, http.StatusConflict, "CARRY_SOURCE_HAS_NO_PASS", formerA, row.state)
			r.requireNoCarryWrite(t)
		})
	}
}

func TestACIOrLiveCheckCannotBeCarried(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, attributes, code string }{
		{"CI job", ciCheckKept, "CHECK_PROVED_BY_CI"},
		{"production", `when="after_merge" subject="production"`, "CHECK_CANNOT_BE_CARRIED"},
		{"graph", `when="after_merge" subject="graph"`, "CHECK_CANNOT_BE_CARRIED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, ":::check{#k1 "+row.attributes+"}\nThe check passes.\n:::\n")
			if row.name == "CI job" {
				awaitSettledDocuments(t, r.database)
				check := readResults(t, r.handler, carryIssue).Checks[0]
				seedExec(t, r.database, "the CI source pass", `
					insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
						check_version, check_sha256, role, commit_sha, verdict, actor, negative_control)
					values ($1, $1, $2, 'k1', $3, $4, 'ci', $5, 'pass', '{"kind":"user","id":"alice"}', 'The broken build failed.')
				`, carryIssue, check.ArtifactID, check.Version, check.SHA256, formerA)
			} else {
				r.carrySourceResult(t, formerA, "pass")
			}
			r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
			res := bearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(formerA, formerB))
			requireCarryRefusal(t, res, http.StatusConflict, row.code, "k1")
			r.requireNoCarryWrite(t)
		})
	}
}

func TestACarryTakesOneLineOfReasonAndNothingToCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, field string
		value       any
	}{
		{"empty reason", "reason", " "}, {"two lines", "reason", "first\nsecond"}, {"too long", "reason", strings.Repeat("é", 301)},
		{"caller run", "run", "go test"}, {"caller surface", "surface", "cli"}, {"caller reading", "observed", "ok"}, {"caller control", "negative_control", "control"},
		{"explicit verdict", "verdict", "pass"}, {"same commit", "carried_from", formerB},
		{"caller counter", "failed", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCarryRig(t, twoChecks)
			body := carryBody(formerA, formerB)
			body[row.field] = row.value
			for _, path := range []string{carryWritePath, "/api/v2/issues/" + carryIssue + "/result-carries"} {
				for _, suffix := range []string{"", "/dry-run"} {
					res := bearerRequest(t, r.handler, http.MethodPost, path+suffix, body)
					requireCarryRefusal(t, res, http.StatusBadRequest, "RESULT_INPUT", row.field)
				}
			}
		})
	}
}

func TestACarryAfterTheMergeIsTaken(t *testing.T) {
	t.Parallel()
	r := newCarryRig(t, twoChecks)
	r.carrySourceResult(t, formerA, "pass")
	r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
	r.writeHead(t, marksOwnRepo, 70, carryIssue, prEventOf("merged", formerB, 20))
	res := bearerRequest(t, r.handler, http.MethodPost, carryWritePath, carryBody(formerA, formerB))
	if res.Code != http.StatusCreated {
		t.Fatalf("carry to merged head = HTTP %d %s, want 201", res.Code, res.Body)
	}
	id := decodeBody[recordedResult](t, res).Result.ID
	requireCarryAt(t, r.handler, formerB, id)
	check := checkOf(t, readResults(t, r.handler, carryIssue), "k1")
	stands := check.PassStands
	if stands.Answer != "yes" || len(stands.Subjects) != 1 {
		t.Fatalf("carry %s does not stand in the results read after the merge: %+v", id, stands)
	}
	subject := stands.Subjects[0]
	if !subject.Basis.Merged || subject.Basis.Commit != formerB || subject.Answer != "yes" || len(subject.Results) != 1 || subject.Results[0] != id {
		t.Fatalf("carry %s does not stand at the merged head %s: %+v", id, formerB, subject)
	}
}

func TestALookalikeObservedTextIsNoCarry(t *testing.T) {
	t.Parallel()
	r := newCarryRig(t, twoChecks)
	id := recordResultAsSession(t, r.handler, carryIssue, carrySession, resultBody("k1", "pass", formerA, map[string]any{
		"observed": "carried from " + formerC + ": still good",
	})).ID
	var columnPresent bool
	var carriedFrom *string
	err := r.database.Pool.QueryRow(context.Background(), `
		select to_jsonb(r) ? 'carried_from', to_jsonb(r)->>'carried_from' from check_results r where id = $1
	`, id).Scan(&columnPresent, &carriedFrom)
	if err != nil || !columnPresent || carriedFrom != nil {
		t.Fatalf("ordinary result provenance column: present=%v carried_from=%v error=%v, want a stored NULL", columnPresent, carriedFrom, err)
	}
	res := bearerRequest(t, r.handler, http.MethodGet, carryPath, nil)
	var read struct {
		Checks []struct{ Results []map[string]json.RawMessage }
	}
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &read) != nil || len(read.Checks) == 0 || len(read.Checks[0].Results) != 1 || read.Checks[0].Results[0]["carried_from"] != nil {
		t.Fatalf("ordinary observed text is not carry provenance: %s", res.Body)
	}
	for _, path := range []string{carryPath, "/api/v2/issues/" + carryIssue + "/results"} {
		body := resultBody("k1", "pass", formerB, map[string]any{
			"actor":        map[string]string{"kind": "session", "id": carrySession},
			"carried_from": formerA,
		})
		recorded := bearerRequest(t, r.handler, http.MethodPost, path, body)
		if recorded.Code != http.StatusCreated || strings.Contains(recorded.Body.String(), `"carried_from"`) {
			t.Fatalf("fresh result naming carried_from at %s = HTTP %d %s, want a fresh result with no carry provenance", path, recorded.Code, recorded.Body)
		}
	}
	var forged int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where carried_from is not null`).Scan(&forged); err != nil || forged != 0 {
		t.Fatalf("ordinary result writes stored %d carries: %v", forged, err)
	}
}

func TestACarryOfAPinnedCheckWhoseIndexIsOwedIsRefused(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clock, deferBlockIndexBlocks: blockBound})
	issue := createInteractionIssue(t, handler, "RESC", "Carry of a check whose index is owed", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded+"\n"+strings.Repeat("- A list item.\n", blockBound))
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	body := map[string]any{
		"check":  "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v2",
		"commit": formerB, "carried_from": formerA, "reason": carryReason,
	}
	for _, path := range []string{owner + "/result-carries/dry-run", owner + "/result-carries"} {
		request := newDispatchRequest(t, http.MethodPost, path, body, "alice").
			WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
		done := startResultRequest(handler, request)
		clock.Set(clock.awaitWait(t, done))
		requireCarryRefusal(t, testwait.Receive(t, "the carry of a check whose index is owed", done),
			http.StatusConflict, "BLOCK_INDEX_OWED")
	}
	_, rendered := readOpenAPI(t, apiV2)
	for _, pattern := range []string{"/api/v2/issues/{key}/result-carries", "/api/v2/issues/{key}/result-carries/dry-run"} {
		if _, listed := rendered.Paths[pattern]["post"].RefusalCodes["BLOCK_INDEX_OWED"]; !listed {
			t.Errorf("POST %s answers 409 BLOCK_INDEX_OWED, which its x-refusal-codes does not list", pattern)
		}
	}
}

func newCarryProtectionRig(t *testing.T) (*privateProjectRig, string, string, string, string) {
	t.Helper()
	return newCarryProtectionRigOn(t, testServerOptions{})
}

func newCarryProtectionRigOn(t *testing.T, options testServerOptions) (*privateProjectRig, string, string, string, string) {
	t.Helper()
	rig := newPrivateProjectRig(t, options)
	checkIssue := rig.issue(t, brokerTestProject, "Owns the shared check", nil)
	sourceIssue := rig.issue(t, privateTestProject, "Records the source pass", map[string]any{"parent": checkIssue})
	targetIssue := rig.issue(t, brokerTestProject, "Records the carried pass", map[string]any{"parent": checkIssue})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+checkIssue, "verification.md", twoChecks)
	setDefaultRepository(t, rig.handler, brokerTestProject, marksOwnRepo)
	storeHead(t, rig.database, marksOwnRepo, 70, formerB, "open", checkIssue, time.Now())
	seedExec(t, rig.database, "the source head of the shared check", `
		insert into pull_request_former_heads (repo, number, head_sha, event_at)
		values ($1, 70, $2, now()), ($1, 70, $3, now())
	`, marksOwnRepo, formerA, formerC)
	if err := rig.database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	source := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+sourceIssue+"/results",
		resultBody("dispatch://"+checkIssue+"/artifact/verification-md#b-k1", "pass", formerA, map[string]any{
			"role": "", "run": "go test source.go", "surface": "api",
		}))
	requireTaken(t, "record the cross-project source pass", source, http.StatusCreated)
	return rig, checkIssue, sourceIssue, targetIssue, decodeBody[recordedResult](t, source).Result.ID
}

func carryProtectionBody(checkIssue, from string) map[string]any {
	return map[string]any{
		"check":  "dispatch://" + checkIssue + "/artifact/verification-md#b-k1",
		"commit": formerB, "carried_from": from, "reason": carryReason,
	}
}

func TestACarryCannotCopyAHiddenSourceResult(t *testing.T) {
	t.Parallel()
	rig, checkIssue, _, targetIssue, _ := newCarryProtectionRig(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		for _, suffix := range []string{"", "/dry-run"} {
			path := "/api/" + version + "/issues/" + targetIssue + "/result-carries" + suffix
			hidden := dispatchRequest(t, rig.handler, http.MethodPost, path, carryProtectionBody(checkIssue, formerA), "bob")
			absent := dispatchRequest(t, rig.handler, http.MethodPost, path, carryProtectionBody(checkIssue, formerC), "bob")
			if hidden.Code != http.StatusConflict || absent.Code != hidden.Code ||
				responseCode(t, hidden) != "CARRY_SOURCE_HAS_NO_PASS" || responseCode(t, absent) != responseCode(t, hidden) {
				t.Fatalf("hidden source = %d %s; absent pass = %d %s", hidden.Code, hidden.Body, absent.Code, absent.Body)
			}
		}
	}
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key=$1`, targetIssue).Scan(&count); err != nil || count != 0 {
		t.Fatalf("refused carries stored %d destination results: %v", count, err)
	}
	control := rig.asPerson(t, http.MethodPost, "/api/v2/issues/"+targetIssue+"/result-carries",
		carryProtectionBody(checkIssue, formerA))
	requireTaken(t, "copy the same source with access to its recording project", control, http.StatusCreated)
}

// TestACarryThroughAnUnreadPullRequestEndsWhereAHiddenProjectNamesItsRepository: nobody has read the words of the pull
// request, so they can name an issue of any project that uses its repository. A member outside that project gets what they
// get for commits that share no pull request, and the project's own member still carries.
func TestACarryThroughAnUnreadPullRequestEndsWhereAHiddenProjectNamesItsRepository(t *testing.T) {
	t.Parallel()
	rig, checkIssue, _, _, _ := newCarryProtectionRig(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	requireTaken(t, "record a pass that every member reads", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+checkIssue+"/results",
		resultBody("k1", "pass", formerA, map[string]any{"role": "", "run": "go test source.go", "surface": "api"})), http.StatusCreated)
	rig.makePrivate(t)
	const suffix = "/result-carries/dry-run"
	carry := func(version, from string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/issues/"+checkIssue+suffix, carryProtectionBody(checkIssue, from), "bob")
	}
	for _, version := range []string{"v1", "v2"} {
		requireTaken(t, version+": carry while no hidden project names the repository", carry(version, formerA), http.StatusOK)
	}
	requireTaken(t, "name the repository in the hidden project", rig.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+privateTestProject+"/default-repository", map[string]any{"repo": marksOwnRepo}), http.StatusOK)
	for _, version := range []string{"v1", "v2"} {
		hidden, apart := carry(version, formerA), carry(version, strings.Repeat("f", 40))
		if hidden.Code != http.StatusConflict || responseCode(t, hidden) != "CARRY_SOURCE_NOT_IN_PULL_REQUEST" ||
			apart.Code != hidden.Code || responseCode(t, apart) != responseCode(t, hidden) {
			t.Errorf("%s: carry once a hidden project names the repository = %d %s; commits of no pull request = %d %s; want 409 CARRY_SOURCE_NOT_IN_PULL_REQUEST for both",
				version, hidden.Code, hidden.Body, apart.Code, apart.Body)
		}
		requireTaken(t, version+": the hidden project's member carries", rig.asPerson(t, http.MethodPost, "/api/"+version+"/issues/"+checkIssue+suffix,
			carryProtectionBody(checkIssue, formerA)), http.StatusOK)
	}
}

func TestACarriedPassKeepsItsSourcesProject(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig, checkIssue, _, targetIssue, sourceID := newCarryProtectionRig(t)
			seedMember(t, rig.database, rig.deps, "bob", "full", "")
			path := "/api/" + version + "/issues/" + targetIssue + "/result-carries"
			preview := rig.asPerson(t, http.MethodPost, path+"/dry-run", carryProtectionBody(checkIssue, formerA))
			requireTaken(t, "preview the cross-project carry", preview, http.StatusOK)
			var count int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key=$1`, targetIssue).Scan(&count); err != nil || count != 0 {
				t.Fatalf("carry preview stored %d results: %v", count, err)
			}
			written := rig.asPerson(t, http.MethodPost, path, carryProtectionBody(checkIssue, formerA))
			requireTaken(t, "record the cross-project carry", written, http.StatusCreated)
			got := decodeBody[recordedResult](t, written).Result
			carryID := got.ID
			if got.Run != "go test source.go" || got.Surface != "api" || got.CommitSHA != formerB || got.CarriedFrom == nil || *got.CarriedFrom != formerA ||
				got.NegativeControl != "Broke what the check proves and the run failed." || got.Observed != "carried from "+formerA+": "+carryReason || got.Verdict != "pass" {
				t.Fatalf("carried evidence or provenance changed: %+v", got)
			}
			captured := func() string {
				t.Helper()
				var held string
				var project string
				var targets, copied []string
				if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(r)::text, project_key, target_project_keys, copied_project_keys
					from check_results r where id=$1`, carryID).Scan(&held, &project, &targets, &copied); err != nil ||
					project != brokerTestProject || !slices.Equal(targets, []string{brokerTestProject, privateTestProject}) ||
					!slices.Equal(copied, []string{brokerTestProject, privateTestProject}) {
					t.Fatalf("carried source keys project=%q targets=%v copied=%v error=%v", project, targets, copied, err)
				}
				return held
			}
			snapshot := captured()
			request := storetest.Request(t, rig.database)
			before := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject, privateTestProject}, Open: true})
			if err := request.Pool.QueryRow(before, `select count(*) from check_results where id=$1`, carryID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("authorized carried result = %d: %v", count, err)
			}
			rig.makePrivate(t)
			if held := captured(); held != snapshot {
				t.Fatalf("making the source project private changed the stored carry\nbefore: %s\nafter: %s", snapshot, held)
			}
			after := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true})
			var sourceCount int
			if err := request.Pool.QueryRow(after, `
				select (select count(*) from check_results where id=$1),
				       (select count(*) from check_results where id=$2)
			`, sourceID, carryID).Scan(&sourceCount, &count); err != nil || sourceCount != 0 || count != 0 {
				t.Fatalf("once the source's project is private: source=%d carry=%d error=%v, want neither", sourceCount, count, err)
			}
			readPath := "/api/v1/issues/" + checkIssue + "/results?at=" + formerB
			if version == "v2" {
				readPath = "/api/v2/issues/" + checkIssue + "/checks?at=" + formerB
			}
			checksOf := func(response *httptest.ResponseRecorder) []displaymodel.CheckBlock {
				if version == "v1" {
					return decodeBody[issueResults](t, response).Checks
				}
				read := decodeBody[issueChecksV2](t, response)
				checks := make([]displaymodel.CheckBlock, len(read.Items))
				for index, check := range read.Items {
					checks[index] = check.CheckBlock
				}
				return checks
			}
			read := dispatchRequest(t, rig.handler, http.MethodGet, readPath, nil, "bob")
			requireTaken(t, "read results without the copied source project", read, http.StatusOK)
			for _, check := range checksOf(read) {
				for _, result := range check.Results {
					if result.ID == carryID {
						t.Fatalf("results returned the copy of a result of a hidden project: %+v", result)
					}
				}
			}
			control := rig.asPerson(t, http.MethodGet, readPath, nil)
			requireTaken(t, "read the historical carry with source access", control, http.StatusOK)
			found := false
			for _, check := range checksOf(control) {
				for _, result := range check.Results {
					found = found || result.ID == carryID
				}
			}
			if !found {
				t.Fatal("the authorized reader lost the historical carry")
			}
		})
	}
}
