package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func metadataRowCount(t *testing.T, database *store.Store, viewer store.Viewer, statement string, args ...any) int {
	t.Helper()
	request := storetest.Request(t, database)
	defer request.Pool.Close()
	ctx := store.WithViewer(context.Background(), viewer)
	var role string
	if err := request.Pool.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("request role = %q (%v), want %s", role, err, store.RequestRole)
	}
	var count int
	if err := request.Pool.QueryRow(ctx, statement, args...).Scan(&count); err != nil {
		t.Fatalf("read protected metadata: %v", err)
	}
	return count
}

func metadataMissingTwin(t *testing.T, hidden, missing *httptest.ResponseRecorder, replacements ...string) {
	t.Helper()
	if hidden.Code != missing.Code || strings.NewReplacer(replacements...).Replace(hidden.Body.String()) != missing.Body.String() {
		t.Errorf("hidden target answered %d %s; missing answered %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
}

func TestHandoffsKeepTheirIssuePrivacyOnEveryMountedRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "Private handoff work", nil)
	written := rig.send(t, namingToken, http.MethodPost, "/api/v2/issues/"+issue+"/handoffs", map[string]any{
		"phase": "plan", "body": `{"summary":"private-handoff-canary"}`,
	})
	requireTaken(t, "record the handoff", written, http.StatusCreated)
	handoff := decodeBody[model.HandoffSummary](t, written)
	rig.makePrivate(t)
	outsider := "metadata-outsider@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	token := mintPersonalToken(t, rig.handler, outsider, "handoff-privacy", nil).Token
	for _, row := range []struct{ target, missing string }{
		{"/api/v1/handoffs/" + handoff.ID, "/api/v1/handoffs/" + missingResult},
		{"/api/v2/handoffs/" + handoff.ID, "/api/v2/handoffs/" + missingResult},
		{"/api/v1/issues/" + issue + "/handoffs", "/api/v1/issues/" + missingIssue + "/handoffs"},
		{"/api/v2/issues/" + issue + "/handoffs?include=body", "/api/v2/issues/" + missingIssue + "/handoffs?include=body"},
		{"/api/v1/issues/" + issue + "/handoffs/plan/latest", "/api/v1/issues/" + missingIssue + "/handoffs/plan/latest"},
		{"/api/v1/issues/" + issue + "/handoffs/bodies?ids=" + handoff.ID, "/api/v1/issues/" + missingIssue + "/handoffs/bodies?ids=" + handoff.ID},
	} {
		inside := rig.asPerson(t, http.MethodGet, row.target, nil)
		requireTaken(t, "read "+row.target, inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), handoff.ID) {
			t.Fatalf("authorized handoff read omitted %s: %s", handoff.ID, inside.Body)
		}
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, row.target, nil, outsider)
		absent := dispatchRequest(t, rig.handler, http.MethodGet, row.missing, nil, outsider)
		requireTaken(t, "hide "+row.target, hidden, http.StatusNotFound)
		metadataMissingTwin(t, hidden, absent, issue, missingIssue, handoff.ID, missingResult)
	}
	for _, row := range []struct{ target, missing string }{
		{"/api/v1/issues/" + issue + "/handoffs/INVALID", "/api/v1/issues/" + missingIssue + "/handoffs/INVALID"},
		{"/api/v2/issues/" + issue + "/handoffs", "/api/v2/issues/" + missingIssue + "/handoffs"},
	} {
		for _, malformed := range []bool{false, true} {
			send := func(target string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"phase":"INVALID","body":"not-json","actor":{"kind":"session","id":"metadata-writer"}}`))
				request.Header.Set("Authorization", "Bearer "+token)
				request.Header.Set("Content-Type", "application/json")
				if malformed {
					request.Body = http.NoBody
					request.ContentLength = 0
				}
				request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
				return rig.serve(request)
			}
			hidden, missing := send(row.target), send(row.missing)
			requireTaken(t, "hide handoff write before input", hidden, http.StatusNotFound)
			metadataMissingTwin(t, hidden, missing, issue, missingIssue)
		}
	}
	for _, viewer := range []struct {
		value store.Viewer
		want  int
	}{
		{store.Viewer{Open: true, Sees: []string{brokerTestProject}}, 0},
		{store.Viewer{Open: true, Sees: []string{privateTestProject}}, 1},
		{store.Viewer{}, 0},
	} {
		if count := metadataRowCount(t, rig.database, viewer.value, `select count(*) from handoffs where id = $1`, handoff.ID); count != viewer.want {
			t.Errorf("raw handoff count = %d, want %d", count, viewer.want)
		}
	}
}

func TestResultsAndRetractionsRequireBothRecordingAndVerificationProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	public := rig.issue(t, brokerTestProject, "Public Verification", nil)
	private := rig.issue(t, privateTestProject, "Private Verification", nil)
	publicChild := rig.issue(t, brokerTestProject, "Public recorder", map[string]any{"parent": private})
	privateChild := rig.issue(t, privateTestProject, "Private recorder", map[string]any{"parent": public})
	for _, issue := range []string{public, private} {
		uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	}
	var results []displaymodel.CheckResult
	for _, issue := range []string{public, publicChild, privateChild} {
		body := resultBody("k1", "pass", headCommit, nil)
		delete(body, "role")
		response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
		requireTaken(t, "record cross-project result", response, http.StatusCreated)
		result := decodeBody[recordedResult](t, response).Result
		results = append(results, result)
		requireTaken(t, "retract cross-project result", rig.asPerson(t, http.MethodPost, "/api/v1/results/"+result.ID+"/retract", map[string]any{"reason": "private-retraction-canary"}), http.StatusCreated)
	}
	rig.makePrivate(t)
	outsider := "result-outsider@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	for _, path := range []string{"/api/v1/issues/" + public + "/results", "/api/v2/issues/" + public + "/checks"} {
		inside := rig.asPerson(t, http.MethodGet, path, nil)
		outside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, outsider)
		requireTaken(t, "authorized result read", inside, http.StatusOK)
		requireTaken(t, "filtered result read", outside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), results[2].ID) || !strings.Contains(outside.Body.String(), results[0].ID) || strings.Contains(outside.Body.String(), results[2].ID) {
			t.Errorf("result visibility at %s: inside %s outside %s", path, inside.Body, outside.Body)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		for _, suffix := range []string{"/results", "/results/dry-run"} {
			for _, raw := range []string{`{`, `{"check":"","verdict":"invalid","commit":""}`} {
				send := func(issue string) *httptest.ResponseRecorder {
					request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/issues/"+issue+suffix, strings.NewReader(raw))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("X-Dispatch-User", outsider)
					request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
					return rig.serve(request)
				}
				hidden, missing := send(privateChild), send(missingIssue)
				requireTaken(t, "hide result write before input", hidden, http.StatusNotFound)
				metadataMissingTwin(t, hidden, missing, privateChild, missingIssue)
			}
			preview := rig.asPerson(t, http.MethodPost, "/api/"+version+"/issues/"+public+suffix, resultBody("k1", "fail", newHeadCommit, map[string]any{"failed": 1}))
			want := http.StatusCreated
			if suffix == "/results/dry-run" {
				want = http.StatusOK
			}
			requireTaken(t, "authorized result write "+version+suffix, preview, want)
		}
	}
	for _, result := range results[1:] {
		for _, row := range []struct{ method, path, missing string }{
			{http.MethodPost, "/api/v1/results/" + result.ID + "/retract", "/api/v1/results/" + missingResult + "/retract"},
			{http.MethodPut, "/api/v2/results/" + result.ID + "/state", "/api/v2/results/" + missingResult + "/state"},
		} {
			for _, raw := range []string{`{`, `{"state":"retracted","reason":""}`} {
				send := func(path string) *httptest.ResponseRecorder {
					request := httptest.NewRequest(row.method, path, strings.NewReader(raw))
					request.Header.Set("X-Dispatch-User", outsider)
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
					return rig.serve(request)
				}
				hidden, absent := send(row.path), send(row.missing)
				requireTaken(t, "hide retraction target before input", hidden, http.StatusNotFound)
				metadataMissingTwin(t, hidden, absent, result.ID, missingResult)
			}
		}
	}
	for _, viewer := range []struct {
		value store.Viewer
		want  int
	}{
		{store.Viewer{Open: true, Sees: []string{brokerTestProject}}, 1},
		{store.Viewer{Open: true, Sees: []string{privateTestProject}}, 0},
		{store.Viewer{Open: true, Sees: []string{brokerTestProject, privateTestProject}}, 3},
		{store.Viewer{}, 0},
	} {
		for _, table := range []string{"check_results", "check_result_retractions"} {
			column := "id"
			if table == "check_result_retractions" {
				column = "result_id"
			}
			ids := []string{results[0].ID, results[1].ID, results[2].ID}
			if count := metadataRowCount(t, rig.database, viewer.value, fmt.Sprintf(`select count(*) from %s where %s = any($1::uuid[])`, table, column), ids); count != viewer.want {
				t.Errorf("raw %s count = %d, want %d", table, count, viewer.want)
			}
		}
	}
}

func TestArchitectureSourcesAndTheirImportedRowsKeepProjectPrivacy(t *testing.T) {
	t.Parallel()
	fake := twoSourceFake()
	rig := newPrivateProjectRig(t, architectureAppOptions(t, fake))
	putSource(t, rig.handler, brokerTestProject, "acme/infra", "main")
	putSource(t, rig.handler, privateTestProject, "legion/arch", "main")
	syncSource(t, rig.handler, brokerTestProject, "acme/infra")
	syncSource(t, rig.handler, privateTestProject, "legion/arch")
	issue := rig.issue(t, privateTestProject, "Private component work", map[string]any{"components": map[string]any{"mode": "explicit", "ids": []string{"api"}}})
	rig.makePrivate(t)
	outsider := "architecture-outsider@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	for _, version := range []string{"v1", "v2"} {
		for _, suffix := range []string{"/architecture", "/architecture-sources"} {
			path := "/api/" + version + "/projects/" + privateTestProject + suffix
			inside := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "read authorized architecture", inside, http.StatusOK)
			if !strings.Contains(inside.Body.String(), "legion/arch") {
				t.Fatalf("architecture omitted source: %s", inside.Body)
			}
			hidden := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, outsider)
			missing := dispatchRequest(t, rig.handler, http.MethodGet, strings.Replace(path, privateTestProject, missingProject, 1), nil, outsider)
			requireTaken(t, "hide architecture", hidden, http.StatusNotFound)
			metadataMissingTwin(t, hidden, missing, privateTestProject, missingProject)
		}
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		for _, version := range []string{"v1", "v2"} {
			for _, raw := range []string{`{`, `{"branch":""}`} {
				send := func(project string) *httptest.ResponseRecorder {
					request := httptest.NewRequest(method, "/api/"+version+"/projects/"+project+"/architecture-sources/legion/arch", strings.NewReader(raw))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("X-Dispatch-User", outsider)
					request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
					return rig.serve(request)
				}
				hidden, missing := send(privateTestProject), send(missingProject)
				requireTaken(t, "hide source write before input", hidden, http.StatusNotFound)
				metadataMissingTwin(t, hidden, missing, privateTestProject, missingProject)
			}
		}
	}
	fake.headReads = nil
	for _, syncPath := range []string{
		"/api/v1/projects/" + privateTestProject + "/architecture-sources/legion/arch/sync",
		"/api/v1/projects/" + privateTestProject + "/architecture-sources/sync",
		"/api/v1/projects/" + privateTestProject + "/architecture-source/sync",
		"/api/v2/projects/" + privateTestProject + "/architecture-syncs",
	} {
		hidden := keyedRequest(t, rig.handler, http.MethodPost, syncPath, map[string]any{}, outsider, uuid.NewString())
		missing := keyedRequest(t, rig.handler, http.MethodPost, strings.Replace(syncPath, privateTestProject, missingProject, 1), map[string]any{}, outsider, uuid.NewString())
		requireTaken(t, "hide architecture sync "+syncPath, hidden, http.StatusNotFound)
		metadataMissingTwin(t, hidden, missing, privateTestProject, missingProject)
	}
	if len(fake.headReads) != 0 {
		t.Errorf("hidden architecture syncs still called GitHub: %v", fake.headReads)
	}
	synced := keyedRequest(t, rig.handler, http.MethodPost, "/api/v2/projects/"+privateTestProject+"/architecture-syncs",
		map[string]any{"repos": []string{"legion/arch"}}, brokerTestPerson, uuid.NewString())
	requireTaken(t, "authorized architecture sync", synced, http.StatusOK)
	if !strings.Contains(synced.Body.String(), "legion/arch") {
		t.Errorf("authorized architecture sync omitted legion/arch: %s", synced.Body)
	}
	all := "/api/v1/settings/architecture-sources"
	inside := rig.asPerson(t, http.MethodGet, all, nil)
	outside := dispatchRequest(t, rig.handler, http.MethodGet, all, nil, outsider)
	requireTaken(t, "read all authorized sources", inside, http.StatusOK)
	requireTaken(t, "read visible sources", outside, http.StatusOK)
	if !strings.Contains(inside.Body.String(), "legion/arch") || strings.Contains(outside.Body.String(), "legion/arch") || !strings.Contains(outside.Body.String(), "acme/infra") {
		t.Errorf("source list privacy: inside %s outside %s", inside.Body, outside.Body)
	}
	for table, want := range map[string]int{"architecture_sources": 1, "architecture_snapshots": 1, "components": 2, "component_depends": 1, "component_facts": 2, "issue_components": 1, "issue_component_members": 1} {
		statement := `select count(*) from ` + table + ` where project_key = $1`
		arg := privateTestProject
		if table == "issue_components" {
			statement = `select count(*) from issue_components where issue_key = $1`
			arg = issue
		}
		for _, viewer := range []struct {
			value store.Viewer
			want  int
		}{
			{store.Viewer{Open: true, Sees: []string{brokerTestProject}}, 0},
			{store.Viewer{Open: true, Sees: []string{privateTestProject}}, want},
			{store.Viewer{}, 0},
		} {
			if count := metadataRowCount(t, rig.database, viewer.value, statement, arg); count != viewer.want {
				t.Errorf("raw %s count = %d, want %d", table, count, viewer.want)
			}
		}
	}
}

func TestSpecResultsAndRunReadsKeepTheirProjectPrivacy(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	result := stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)))
	_, err := specresults.RefuseRead(t.Context(), rig.database.Pool, specresults.RunRead{
		RunKey:  specresults.RunKey{Repository: specResultsRepository, RunID: 700, Attempt: 1},
		Project: specResultsProject, WorkflowPath: specResultsWorkflowPath, Event: "push", HeadSHA: specResultsCommit,
	}, "PRIVATE_READ", "private-run-read-canary")
	if err != nil {
		t.Fatal(err)
	}
	outsider := "spec-result-outsider@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, specResultsProject)
	path := "/api/v1/projects/" + specResultsProject + "/results?commit=" + specResultsCommit
	inside := rig.asPerson(t, http.MethodGet, path, nil)
	requireTaken(t, "authorized spec result read", inside, http.StatusOK)
	if !strings.Contains(inside.Body.String(), result.ID) || !strings.Contains(inside.Body.String(), "private-run-read-canary") {
		t.Fatalf("authorized read omitted the source rows: %s", inside.Body)
	}
	for _, query := range []string{"?commit=" + specResultsCommit, "?commit=invalid"} {
		target := "/api/v1/projects/" + specResultsProject + "/results" + query
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, outsider)
		missing := dispatchRequest(t, rig.handler, http.MethodGet, strings.Replace(target, specResultsProject, missingProject, 1), nil, outsider)
		requireTaken(t, "hide spec result before query validation", hidden, http.StatusNotFound)
		metadataMissingTwin(t, hidden, missing, specResultsProject, missingProject)
	}
	for _, table := range []string{"spec_check_results", "spec_check_run_reads"} {
		for _, viewer := range []struct {
			value store.Viewer
			want  int
		}{
			{store.Viewer{Open: true}, 0},
			{store.Viewer{Open: true, Sees: []string{specResultsProject}}, 1},
			{store.Viewer{}, 0},
		} {
			if count := metadataRowCount(t, rig.database, viewer.value, `select count(*) from `+table+` where project_key = $1`, specResultsProject); count != viewer.want {
				t.Errorf("raw %s count = %d, want %d", table, count, viewer.want)
			}
		}
	}
}

func TestARunRefusedForSeveralProjectsIsAnsweredToAReaderOfThemAll(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	// These are the words that the releases before the policy stored.
	const refused = `example-org/example-repo, the repository GitHub names run 701 by, is the default repository of the projects ACME, OTHER: a run's results are recorded for the one project whose default repository the run's repository is, so Dispatch records them for none of these until one of them defaults to another repository`
	const unpaired = "the run is of neither pair of workflow and event"
	const refusedAlone, unread = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	seedExec(t, rig.database, "three refused runs", `
		insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, reason_code, reason, results)
		values ($1, 701, 1, $2, $3, 'push', $4, 'refused', 'REPOSITORY_NOT_THE_PROJECTS', $5, 0),
			($1, 702, 1, $2, $3, 'push', $4, 'refused', 'RUN_NOT_THE_PAIRS', $6, 0),
			($1, 703, 1, $2, $3, 'push', $7, 'refused', 'REPOSITORY_NOT_THE_PROJECTS', $5, 0)`,
		specResultsRepository, specResultsProject, specResultsWorkflowPath, specResultsCommit, refused, unpaired, refusedAlone)
	outsider := "refused-run-outsider@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	path := "/api/v1/projects/" + specResultsProject + "/results?commit=" + specResultsCommit
	answer := func(who string, response *httptest.ResponseRecorder) string {
		t.Helper()
		requireTaken(t, who, response, http.StatusOK)
		if !strings.Contains(response.Body.String(), unpaired) {
			t.Fatalf("%s: the refusal that names no other project is gone: %s", who, response.Body)
		}
		return response.Body.String()
	}
	public := answer("a full member while both are public", dispatchRequest(t, rig.handler, http.MethodGet, path, nil, outsider))
	if !strings.Contains(public, refused) {
		t.Fatalf("while both are public the answer changes the stored words: %s", public)
	}

	takeProjectFromTheReader(t, rig.database, rig.deps.Events, "OTHER")
	if inside := answer("a reader of both", rig.asPerson(t, http.MethodGet, path, nil)); inside != public {
		t.Errorf("a reader of both gets\n%s\nwant\n%s", inside, public)
	}
	if outside := answer("a reader outside OTHER", dispatchRequest(t, rig.handler, http.MethodGet, path, nil, outsider)); strings.Contains(outside, "OTHER") || strings.Contains(outside, `"run_id":"701"`) {
		t.Errorf("a reader outside OTHER reads its name or the run that names it: %s", outside)
	}
	results := "/api/v1/projects/" + specResultsProject + "/results?commit="
	hidden := dispatchRequest(t, rig.handler, http.MethodGet, results+refusedAlone, nil, outsider)
	never := dispatchRequest(t, rig.handler, http.MethodGet, results+unread, nil, outsider)
	requireTaken(t, "a commit whose one read is hidden", hidden, http.StatusOK)
	if hidden.Body.String() != never.Body.String() || strings.TrimSpace(hidden.Body.String()) != `{"results":[],"run_reads":[]}` {
		t.Errorf("a commit whose one read is hidden answers %s, want the answer of one that Dispatch never read: %s", hidden.Body, never.Body)
	}
}

func TestSuggestionReportsRequireBothTheirSourceAndTargetProjects(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "METS", "METT", 1)
	offered, askID := askTheQuestion(t, fixture, "/api/v1/issues/"+fixture.host+"/asks")
	if len(offered.OtherProjects) != 1 || offered.OtherProjects[0].ID != fixture.offered[0] {
		t.Fatalf("the real ask offered %+v, want %s", offered.OtherProjects, fixture.offered[0])
	}
	rows := readOfferRows(t, fixture.database, "source_ask_id = $1 and role = 'other_project'", askID)
	if len(rows) != 1 {
		t.Fatalf("stored %d offers, want one", len(rows))
	}
	takeProjectFromTheReader(t, fixture.database, fixture.deps.Events, "METT")
	outsider := "suggestion-outsider@example.com"
	seedMember(t, fixture.database, fixture.deps, outsider, "full", "")
	for _, path := range []string{"/api/v1/related-checks?project=METS", "/api/v2/related-check-stats?project=METS"} {
		inside := dispatchRequest(t, fixture.handler, http.MethodGet, path, nil, brokerTestPerson)
		outside := dispatchRequest(t, fixture.handler, http.MethodGet, path, nil, outsider)
		requireTaken(t, "authorized suggestion report", inside, http.StatusOK)
		requireTaken(t, "filtered suggestion report", outside, http.StatusOK)
		want := decodeBody[struct {
			Offers int `json:"other_project_offers"`
		}](t, inside)
		got := decodeBody[struct {
			Offers int `json:"other_project_offers"`
		}](t, outside)
		if want.Offers != 1 || got.Offers != 0 {
			t.Errorf("%s offers: authorized=%d outside=%d; want 1 and 0", path, want.Offers, got.Offers)
		}
	}
	for _, viewer := range []struct {
		value store.Viewer
		want  int
	}{
		{store.Viewer{Open: true, Sees: []string{"METS"}}, 0},
		{store.Viewer{Open: true, Sees: []string{"METT"}}, 0},
		{store.Viewer{Open: true, Sees: []string{"METS", "METT"}}, 1},
		{store.Viewer{}, 0},
	} {
		if count := metadataRowCount(t, fixture.database, viewer.value, `select count(*) from write_suggestions where id = $1`, rows[0].ID); count != viewer.want {
			t.Errorf("raw offer count = %d, want %d", count, viewer.want)
		}
	}
}

func TestDefinitionsAndReaderWordsKeepTheirSourceProject(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, nil)
	ask := rig.ask("The store keeps the words.")
	defined := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	takeProjectFromTheReader(t, rig.database, rig.served.deps.Events, "RWD")
	outsider := "definition-outsider@example.com"
	seedMember(t, rig.database, rig.served.deps, outsider, "full", "")
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/definitions"
		for _, field := range []string{"ask_id", "document"} {
			target := ask
			if field == "document" {
				target = rig.primaryDocument()
			}
			for _, words := range [][]string{{"store"}, {}} {
				body := map[string]any{field: target, "words": words}
				hidden := keyedRequest(t, rig.handler, http.MethodPost, path, body, outsider, uuid.NewString())
				body[field] = missingResult
				missing := keyedRequest(t, rig.handler, http.MethodPost, path, body, outsider, uuid.NewString())
				requireTaken(t, "hide Define before word validation", hidden, http.StatusNotFound)
				metadataMissingTwin(t, hidden, missing, target, missingResult)
			}
		}
		own := dispatchRequest(t, rig.handler, http.MethodGet, path+"/"+defined.ID, nil, "alice")
		requireTaken(t, "read own authorized definition", own, http.StatusOK)
		requireTaken(t, "hide another person's definition", dispatchRequest(t, rig.handler, http.MethodGet, path+"/"+defined.ID, nil, outsider), http.StatusNotFound)
	}
	token := mintPersonalToken(t, rig.handler, outsider, "word-privacy", nil).Token
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/words?reader=alice"
		inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		outside := agentRequest(t, rig.handler, http.MethodGet, path, nil, token)
		requireTaken(t, "read authorized words", inside, http.StatusOK)
		requireTaken(t, "filter private words for an agent", outside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), `"word":"store"`) || decodeBody[page[store.ReaderWord]](t, outside).Total != 0 {
			t.Errorf("word privacy: inside %s outside %s", inside.Body, outside.Body)
		}
	}
	for _, viewer := range []struct {
		value store.Viewer
		want  int
	}{
		{store.Viewer{Open: true}, 0},
		{store.Viewer{Open: true, Sees: []string{"RWD"}, Person: "alice"}, 1},
		{store.Viewer{}, 0},
	} {
		if count := metadataRowCount(t, rig.database, viewer.value, `select count(*) from definitions where id = $1`, defined.ID); count != viewer.want {
			t.Errorf("raw definition count = %d, want %d", count, viewer.want)
		}
		if count := metadataRowCount(t, rig.database, viewer.value, `select count(*) from word_questions where text_key = 'define:' || $1`, defined.ID); count != viewer.want {
			t.Errorf("raw word question count = %d, want %d", count, viewer.want)
		}
	}
}

func TestCheckStatesKeepTheirIssuePrivacyUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	settleOwedBy(t, rig.database, rig.settlerOf(t, rig.served.deps.systemWork(), "check states privacy", checkStatesHooks{}))
	takeProjectFromTheReader(t, rig.database, rig.served.deps.Events, ciJobProject)
	for table, want := range map[string]int{"check_states": 2, "check_state_sets": 1, "check_state_serials": 1} {
		for _, viewer := range []struct {
			value store.Viewer
			want  int
		}{
			{store.Viewer{Open: true}, 0},
			{store.Viewer{Open: true, Sees: []string{ciJobProject}}, want},
			{store.Viewer{}, 0},
		} {
			if count := metadataRowCount(t, rig.database, viewer.value, `select count(*) from `+table+` where issue_key = $1`, rig.issue); count != viewer.want {
				t.Errorf("raw %s count = %d, want %d", table, count, viewer.want)
			}
		}
	}
}

func TestDecisionKeepsAndEntriesKeepTheirProjectPrivacy(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "Private decision issue", nil)
	uploaded := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "choices.md", keptDocument)
	awaitSettledDocuments(t, rig.database)
	sum := decisionread.TextSum(":::decision{#d1 replaced=\"false\"}\n" + keptWords + "\n:::\n")
	kept := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/blocks/d1/keep",
		map[string]any{"text_sha256": sum}, brokerTestPerson)
	requireTaken(t, "keep decision d1", kept, http.StatusOK)
	rig.makePrivate(t)
	outsider := "decision-outsider@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + issue + "/decisions"
		inside := rig.asPerson(t, http.MethodGet, path, nil)
		requireTaken(t, "authorized decisions read", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), keptWords) {
			t.Fatalf("authorized decisions read omitted %q: %s", keptWords, inside.Body)
		}
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, outsider)
		missing := dispatchRequest(t, rig.handler, http.MethodGet, strings.Replace(path, issue, missingIssue, 1), nil, outsider)
		requireTaken(t, "hide decisions", hidden, http.StatusNotFound)
		metadataMissingTwin(t, hidden, missing, issue, missingIssue)
	}
	for _, row := range []struct{ method, path, missing string }{
		{http.MethodPost, "/api/v1/artifacts/" + uploaded.Artifact.ID + "/blocks/d1/keep", "/api/v1/artifacts/" + missingResult + "/blocks/d1/keep"},
		{http.MethodPut, "/api/v2/issues/" + issue + "/decisions/d1/state", "/api/v2/issues/" + missingIssue + "/decisions/d1/state"},
	} {
		send := func(path string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(row.method, path, strings.NewReader(`{`))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", outsider)
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			return rig.serve(request)
		}
		hidden, missing := send(row.path), send(row.missing)
		requireTaken(t, "hide decision keep write", hidden, http.StatusNotFound)
		metadataMissingTwin(t, hidden, missing, issue, missingIssue, uploaded.Artifact.ID, missingResult)
	}
	for _, viewer := range []struct {
		value store.Viewer
		want  int
	}{
		{store.Viewer{Open: true, Sees: []string{brokerTestProject}}, 0},
		{store.Viewer{Open: true, Sees: []string{privateTestProject}}, 1},
		{store.Viewer{}, 0},
	} {
		if count := metadataRowCount(t, rig.database, viewer.value, `select count(*) from decision_keeps where artifact_id = $1`, uploaded.Artifact.ID); count != viewer.want {
			t.Errorf("raw decision_keeps count = %d, want %d", count, viewer.want)
		}
	}
}

func TestMetadataRepeatableReadsHoldTheirRowsToTheirOwnSnapshotGrants(t *testing.T) {
	t.Parallel()
	t.Run("handoff bodies", func(t *testing.T) {
		t.Parallel()
		hook := &afterTheViewerRead{}
		rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
		seedSnapshotReader(t, rig.database)
		issue := rig.issue(t, privateTestProject, "Snapshot handoff issue", nil)
		written := rig.send(t, namingToken, http.MethodPost, "/api/v2/issues/"+issue+"/handoffs", map[string]any{
			"phase": "plan", "body": `{"summary":"snapshot-handoff-secret"}`,
		})
		requireTaken(t, "record snapshot handoff", written, http.StatusCreated)
		handoff := decodeBody[model.HandoffSummary](t, written)
		path := "/api/v1/issues/" + issue + "/handoffs/bodies?ids=" + handoff.ID
		awaitBackgroundWrites(t, rig.served)
		hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
		hook.armed.Store(true)
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader)
		if !hook.ran.Load() {
			t.Fatalf("%s did not resolve the viewer before the snapshot", path)
		}
		if strings.Contains(response.Body.String(), "snapshot-handoff-secret") || response.Code != http.StatusNotFound {
			t.Errorf("handoff bodies after revoke answered %d %s, want 404 without body", response.Code, response.Body)
		}
		owner := rig.asPerson(t, http.MethodGet, path, nil)
		if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), "snapshot-handoff-secret") {
			t.Fatalf("owner control: %d %s", owner.Code, owner.Body)
		}
		requireTwoViewerReads(t, rig.served, hook, path, func() int { return rig.asPerson(t, http.MethodGet, path, nil).Code })
	})
	t.Run("spec check results", func(t *testing.T) {
		t.Parallel()
		hook := &afterTheViewerRead{}
		rig := newSpecResultsRigOn(t, testServerOptions{tracer: hook})
		seedSnapshotReader(t, rig.database)
		result := stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)))
		path := "/api/v1/projects/" + specResultsProject + "/results?commit=" + specResultsCommit
		awaitBackgroundWrites(t, rig.served)
		hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, specResultsProject) }
		hook.armed.Store(true)
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader)
		if !hook.ran.Load() {
			t.Fatalf("%s did not resolve the viewer before the snapshot", path)
		}
		if strings.Contains(response.Body.String(), result.ID) {
			t.Errorf("spec results after revoke disclosed %s: %d %s", result.ID, response.Code, response.Body)
		}
		owner := rig.asPerson(t, http.MethodGet, path, nil)
		if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), result.ID) {
			t.Fatalf("owner control: %d %s", owner.Code, owner.Body)
		}
		requireTwoViewerReads(t, rig.served, hook, path, func() int { return rig.asPerson(t, http.MethodGet, path, nil).Code })
	})
	t.Run("decision entries", func(t *testing.T) {
		t.Parallel()
		hook := &afterTheViewerRead{}
		rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
		seedSnapshotReader(t, rig.database)
		issue := rig.issue(t, privateTestProject, "Snapshot decision issue", nil)
		uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "choices.md", keptDocument)
		awaitSettledDocuments(t, rig.database)
		path := "/api/v1/issues/" + issue + "/decisions"
		awaitBackgroundWrites(t, rig.served)
		hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
		hook.armed.Store(true)
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader)
		if !hook.ran.Load() {
			t.Fatalf("%s did not resolve the viewer before the snapshot", path)
		}
		if strings.Contains(response.Body.String(), keptWords) {
			t.Errorf("decisions after revoke disclosed %q: %d %s", keptWords, response.Code, response.Body)
		}
		owner := rig.asPerson(t, http.MethodGet, path, nil)
		if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), keptWords) {
			t.Fatalf("owner control: %d %s", owner.Code, owner.Body)
		}
		requireTwoViewerReads(t, rig.served, hook, path, func() int { return rig.asPerson(t, http.MethodGet, path, nil).Code })
	})
}

func TestCheckStateRowsRequireTheirVerificationSourceProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Visible derived check owner", nil)
	source := rig.issue(t, privateTestProject, "Private derived check source", nil)
	artifact := uploadDocument(t, rig.handler, "/api/v1/issues/"+source, "verification.md", twoChecks).Artifact.ID
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	key := checkStateKey{repo: ciJobRepository, head: eachHeadH1, check: "k1"}
	state := checkStateAt{check: "k1", version: 1, state: "no", reason: "no_result"}
	if err := upsertCheckState(t.Context(), tx, issue, key, &artifact, state, 0); err != nil {
		t.Fatal(err)
	}
	if err := upsertCheckStateSet(t.Context(), tx, issue, checkSetKey{repo: ciJobRepository, head: eachHeadH1},
		&artifact, headStates{checks: []string{"k1"}}, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t)
	for _, table := range []string{"check_states", "check_state_sets"} {
		for _, viewer := range []struct {
			value store.Viewer
			want  int
		}{
			{store.Viewer{Open: true, Sees: []string{brokerTestProject}}, 0},
			{store.Viewer{Open: true, Sees: []string{privateTestProject}}, 0},
			{store.Viewer{Open: true, Sees: []string{brokerTestProject, privateTestProject}}, 1},
			{store.Viewer{}, 0},
		} {
			if count := metadataRowCount(t, rig.database, viewer.value, `select count(*) from `+table+` where issue_key = $1`, issue); count != viewer.want {
				t.Errorf("raw %s source protection count = %d, want %d", table, count, viewer.want)
			}
		}
	}
}

func TestAStoredSuggestionOfAProjectDocumentKeepsItsTargetProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Suggestion source", nil)
	document := uploadProjectDocument(t, rig.handler, privateTestProject, "target.md", "Private suggestion words.\n")
	ctx := store.WithViewer(t.Context(), store.Viewer{
		Open: true, Sees: []string{brokerTestProject, privateTestProject}, Person: brokerTestPerson,
	})
	rig.served.persistSuggestions(ctx, suggestionSource{
		kind: "issue", issueKey: issue, actor: model.Actor{Kind: "user", ID: brokerTestPerson},
	}, &displaymodel.Suggestions{Related: []displaymodel.WriteSuggestion{{
		Kind: "artifact", ID: document,
		Owner: model.SearchOwner{Kind: "document", Project: privateTestProject, ArtifactID: document, Slug: "target-md"},
	}}})
	var id, project string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select id::text, coalesce(suggested_project_key, '') from write_suggestions
		where source_issue_key = $1 and suggested_id = $2`, issue, document).Scan(&id, &project); err != nil {
		t.Fatal(err)
	}
	if project != privateTestProject {
		t.Fatalf("suggested project = %q, want %s", project, privateTestProject)
	}
	rig.makePrivate(t)
	for _, viewer := range []struct {
		value store.Viewer
		want  int
	}{
		{store.Viewer{Open: true, Sees: []string{brokerTestProject}}, 0},
		{store.Viewer{Open: true, Sees: []string{privateTestProject}}, 0},
		{store.Viewer{Open: true, Sees: []string{brokerTestProject, privateTestProject}}, 1},
		{store.Viewer{}, 0},
	} {
		if count := metadataRowCount(t, rig.database, viewer.value, `select count(*) from write_suggestions where id = $1`, id); count != viewer.want {
			t.Errorf("raw document suggestion count = %d, want %d", count, viewer.want)
		}
	}
}
