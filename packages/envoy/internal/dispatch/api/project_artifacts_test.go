package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func createProjectDocument(t *testing.T, handler http.Handler, project, name, content string) model.Artifact {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts", map[string]string{
		"name": name, "content": content,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project document: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact
}

func TestCreateProjectDocumentJSONAndMultipart(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]string{
		"name": "Design notes", "content": "# Design notes\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create JSON project document: status=%d body=%s", created.Code, created.Body.String())
	}
	first := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, created)
	if first.Artifact.IssueKey != nil || first.Artifact.Project != "CORE" || first.Artifact.Primary || first.Artifact.Slug != "design-notes" || first.Artifact.RefKey != "CORE/design-notes" || first.Version.Number != 1 {
		t.Fatalf("project document = %#v version=%#v", first.Artifact, first.Version)
	}

	image := multipartRequest(t, handler, "/api/v1/projects/CORE/artifacts", map[string]string{"name": "diagram.png"}, "diagram.png", "image/png", pngBytes("diagram"), "alice")
	if image.Code != http.StatusCreated {
		t.Fatalf("create project image: status=%d body=%s", image.Code, image.Body.String())
	}
	imageUpload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, image)
	if imageUpload.Artifact.Kind != "image" || imageUpload.Artifact.IssueKey != nil || imageUpload.Artifact.Project != "CORE" {
		t.Fatalf("project image = %#v", imageUpload.Artifact)
	}

	updated := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Revised notes\n",
		"precondition": uploadBase(t, handler, first.Artifact.ID),
	}, "alice")
	if updated.Code != http.StatusCreated {
		t.Fatalf("update JSON project document: status=%d body=%s", updated.Code, updated.Body.String())
	}
	second := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, updated)
	if second.Artifact.ID != first.Artifact.ID || second.Version.Number != 2 {
		t.Fatalf("project document update = %#v version=%#v, want artifact %q version 2", second.Artifact, second.Version, first.Artifact.ID)
	}
}

// If this test fails because it is brittle, delete it.
func TestListProjectArtifactsIncludesIssueArtifactsExceptPrimaries(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice"))
	if uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n",
	}, "alice"); uploaded.Code != http.StatusCreated {
		t.Fatalf("upload issue artifact: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	projectDocument := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list project artifacts: status=%d body=%s", listed.Code, listed.Body.String())
	}
	artifacts := decodeBody[[]model.Artifact](t, listed)
	if len(artifacts) != 2 || artifacts[0].Slug != "notes-md" || artifacts[0].IssueKey == nil || *artifacts[0].IssueKey != issue.Key || artifacts[1].ID != projectDocument.ID || artifacts[1].IssueKey != nil {
		t.Fatalf("project artifacts = %#v", artifacts)
	}

	unlinked := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts?unlinked=true", nil, "alice")
	if unlinked.Code != http.StatusOK {
		t.Fatalf("list unlinked project artifacts: status=%d body=%s", unlinked.Code, unlinked.Body.String())
	}
	if values := decodeBody[[]model.Artifact](t, unlinked); len(values) != 1 || values[0].ID != projectDocument.ID {
		t.Fatalf("unlinked project artifacts = %#v", values)
	}

	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/artifacts", nil, "alice")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"PROJECT_NOT_FOUND"`) {
		t.Fatalf("list unknown project artifacts: status=%d body=%s", missing.Code, missing.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestProjectArtifactSlugRoutesMirrorIssueRoutes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	artifact := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	base := "/api/v1/projects/CORE/artifacts/" + artifact.Slug

	details := dispatchRequest(t, handler, http.MethodGet, base, nil, "alice")
	if details.Code != http.StatusOK || !strings.Contains(details.Body.String(), `"slug":"`+artifact.Slug+`"`) {
		t.Fatalf("read project document: status=%d body=%s", details.Code, details.Body.String())
	}
	text := dispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Design notes\n"`) {
		t.Fatalf("read project document text: status=%d body=%s", text.Code, text.Body.String())
	}
	version := dispatchRequest(t, handler, http.MethodGet, base+"/versions/1", nil, "alice")
	if version.Code != http.StatusOK || !strings.Contains(version.Body.String(), `"number":1`) {
		t.Fatalf("read project document version: status=%d body=%s", version.Code, version.Body.String())
	}
	named := dispatchRequest(t, handler, http.MethodPost, base+"/versions", map[string]string{"summary": "Initial review"}, "alice")
	if named.Code != http.StatusCreated || !strings.Contains(named.Body.String(), `"named":true`) {
		t.Fatalf("name project document version: status=%d body=%s", named.Code, named.Body.String())
	}
	edited := dispatchRequest(t, handler, http.MethodPost, base+"/edits", map[string]any{
		"ops": []model.EditOp{{Op: "replace", Find: "notes", With: "plan"}},
	}, "alice")
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"applied":1`) {
		t.Fatalf("edit project document: status=%d body=%s", edited.Code, edited.Body.String())
	}
	text = dispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), "Design plan") {
		t.Fatalf("read edited project document: status=%d body=%s", text.Code, text.Body.String())
	}
	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts/missing", nil, "alice")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"ARTIFACT_NOT_FOUND"`) {
		t.Fatalf("read missing project artifact: status=%d body=%s", missing.Code, missing.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestProjectUploadRejectsUnknownProjectAndPrimary(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	unknown := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/NOPE/artifacts", map[string]string{
		"name": "Design notes", "content": "# Design notes\n",
	}, "alice")
	if unknown.Code != http.StatusNotFound || !strings.Contains(unknown.Body.String(), `"code":"PROJECT_NOT_FOUND"`) {
		t.Fatalf("upload to unknown project: status=%d body=%s", unknown.Code, unknown.Body.String())
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	primary := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Design notes\n", "primary": true,
	}, "alice")
	if primary.Code != http.StatusBadRequest || !strings.Contains(primary.Body.String(), `"code":"ARTIFACT_INPUT"`) {
		t.Fatalf("upload primary project artifact: status=%d body=%s", primary.Code, primary.Body.String())
	}
}

func TestTheProjectArtifactListKeepsASecondaryDocumentsApproval(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "ACME")
	issue := asOfIssue(t, world.handler, map[string]any{
		"project": "ACME", "title": "List the secondary approval", "spec": "# Spec\n\nReview both documents.\n",
	})
	owner := "/api/v1/issues/" + issue.Key
	first := uploadDocument(t, world.handler, owner, "verification.md", "# Verification\n\nOne.\n")
	second := uploadDocument(t, world.handler, owner, "verification.md", "# Verification\n\nTwo.\n")
	request := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, asOfSessionWrite(t, world.handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"include_verification": true})).Ask
	if request.Approval == nil || len(request.Approval.Documents) != 2 ||
		request.Approval.Documents[0].ArtifactID != issue.PrimaryArtifactID ||
		request.Approval.Documents[1].ArtifactID != second.Artifact.ID {
		t.Fatalf("approval request = %#v, want the spec then its secondary document", request.Approval)
	}
	projectDocument := createProjectDocument(t, world.handler, "ACME", "Design notes", "# Design notes\n")
	world.settle(t)
	wantApproval := &model.ArtifactApproval{
		State: "awaiting", LatestVersion: second.Version.Number, AskID: &request.ID,
		RequestedBy: &request.Author, WaitingOn: "human", Documents: request.Approval.Documents,
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + second.Artifact.ID,
		"/api/v1/projects/ACME/artifacts",
		"/api/v1/projects/ACME/artifacts?unlinked=false",
	} {
		response := dispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		var verification model.Artifact
		if target == "/api/v1/artifacts/"+second.Artifact.ID {
			verification = decodeBody[model.Artifact](t, response)
		} else {
			artifacts := decodeBody[[]model.Artifact](t, response)
			if len(artifacts) != 2 || artifacts[0].ID != second.Artifact.ID || artifacts[1].ID != projectDocument.ID {
				t.Fatalf("GET %s: artifacts = %#v, want the secondary then the unlinked document without the primary", target, artifacts)
			}
			verification = artifacts[0]
		}
		if !reflect.DeepEqual(verification.Approval, wantApproval) {
			t.Errorf("GET %s: approval = %#v, want %#v", target, verification.Approval, wantApproval)
		}
		if len(verification.Versions) != 2 || verification.Versions[0].Number != first.Version.Number ||
			verification.Versions[1].Number != second.Version.Number {
			t.Errorf("GET %s: versions = %#v, want both versions in order", target, verification.Versions)
		}
	}
	unlinked := dispatchRequest(t, world.handler, http.MethodGet, "/api/v1/projects/ACME/artifacts?unlinked=true", nil, "alice")
	if unlinked.Code != http.StatusOK {
		t.Fatalf("list unlinked project artifacts: status=%d body=%s", unlinked.Code, unlinked.Body.String())
	}
	if artifacts := decodeBody[[]model.Artifact](t, unlinked); len(artifacts) != 1 || artifacts[0].ID != projectDocument.ID ||
		artifacts[0].Approval == nil || artifacts[0].Approval.State != "draft" || len(artifacts[0].Versions) != 1 {
		t.Fatalf("unlinked artifacts = %#v, want only the draft project document with its version", artifacts)
	}
}

// projectOrderPlanProjects and projectOrderPlanArtifacts are the fixture of the project list's
// tests of artifacts_project_order (seedProjectOrderArtifacts): each project holds a small share of
// a table of many projects' artifacts. projectOrderPlanListed is how many of a project's artifacts
// the list holds: all but its issues' specs.
const (
	projectOrderPlanProjects  = 40
	projectOrderPlanArtifacts = 400
	projectOrderPlanListed    = projectOrderPlanArtifacts - projectOrderPlanArtifacts/8
)

// seedProjectOrderArtifacts writes, through r, projectOrderPlanProjects projects of
// projectOrderPlanArtifacts artifacts each and answers their keys. The artifacts are written with
// the triggers off, as a restore writes them, the projects' interleaved as writes over time
// interleave them: the list's statements read artifacts and its marks' tables, which no trigger of
// an artifact's insert writes. Every fourth artifact is an issue's document, every second of those
// its issue's spec, and each project's runs of five were created at one instant each, as one
// write's are. The table is vacuumed and analyzed, as autovacuum leaves a table of this size.
func seedProjectOrderArtifacts(t *testing.T, r *crossRankRig) []string {
	t.Helper()
	ctx := context.Background()
	projects := make([]string, projectOrderPlanProjects)
	for index := range projects {
		projects[index] = fmt.Sprintf("PL%02d", index+1)
	}
	createTestProject(t, r.h, projects...)
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatalf("turn the triggers off: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, ref_key)
		select a.issue_key, a.project_key, 'doc-' || a.g, 'doc-' || a.g || '.md', 'doc', a.g % 8 = 0,
		       '{"kind":"user","id":"alice"}', timestamptz '2026-01-01' + ((a.g / 5) * cardinality($1::text[]) + a.n) * interval '1 second',
		       coalesce(a.issue_key, a.project_key) || '/doc-' || a.g
		from (
			select p.key as project_key, p.n, g, case when g % 4 = 0 then p.key || '-' || (g / 4) end as issue_key
			from unnest($1::text[]) with ordinality as p(key, n)
			cross join generate_series(1, $2::int) g
		) a
		order by a.g, a.n`, projects, projectOrderPlanArtifacts); err != nil {
		t.Fatalf("seed the projects' artifacts: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Pool.Exec(ctx, `vacuum analyze artifacts`); err != nil {
		t.Fatal(err)
	}
	return projects
}

// listProjectOrderPage reads target, a page of a project's artifacts, through r as a marked request
// whose statements r's trace records, and answers the page.
func listProjectOrderPage(t *testing.T, r *crossRankRig, target string) page[json.RawMessage] {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	response := <-r.send(ctx, target, http.MethodGet, target, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return decodeBody[page[json.RawMessage]](t, response)
}

// projectOrderStatement is the statement of trace's request target whose text answers match, and
// fails t where there is none.
func projectOrderStatement(t *testing.T, trace *crossRankTrace, target string, match func(string) bool) *crossRankStatement {
	t.Helper()
	for _, statement := range trace.of(target) {
		if match(statement.SQL) {
			return &statement
		}
	}
	t.Fatalf("GET %s sent no such statement: %v", target, trace.of(target))
	return nil
}

// isProjectOrderCount and isProjectOrderPage tell the list's count and its page among the
// statements a list of artifacts sends (answerArtifactList).
func isProjectOrderCount(sql string) bool {
	return strings.HasPrefix(strings.TrimSpace(sql), "select count(*) from artifacts where")
}

func isProjectOrderPage(sql string) bool {
	return strings.Contains(sql, "order by created_at, id limit")
}

// A page of one project's artifacts (GET /api/v2/projects/{key}/artifacts) reads its count and
// its page through artifacts_project_order, keyed on its first column, project_key: each reads no
// more rows of artifacts than the project holds, and the page reads the index in the page's order,
// created_at and then the id's text, so no sort takes the project's rows into it, those created at
// one instant among them. It holds on a table of 40 projects' artifacts, issues' specs among them,
// under the plan made for the request's values, run and measured, and the generic plan a cached
// statement settles on. Without the index each statement reads every row of artifacts, and the
// page sorts its project's rows to answer one page.
func TestTheProjectArtifactListReadsItsCountAndPageThroughTheProjectOrderIndex(t *testing.T) {
	t.Parallel()
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	ctx := context.Background()
	projects := seedProjectOrderArtifacts(t, r)
	target := "/api/v2/projects/" + projects[17] + "/artifacts?limit=20"
	if listed := listProjectOrderPage(t, r, target); len(listed.Items) != 20 || listed.Total != projectOrderPlanListed {
		t.Fatalf("GET %s listed %d rows of %d, want a page of 20 of the project's %d artifacts but its specs",
			target, len(listed.Items), listed.Total, projectOrderPlanListed)
	}
	keys := explaintest.NewIndexKeys(r.db.Pool)
	for _, read := range []struct {
		name      string
		statement *crossRankStatement
		ordered   bool
	}{
		{name: "the list's count", statement: projectOrderStatement(t, trace, target, isProjectOrderCount)},
		{name: "the list's page", statement: projectOrderStatement(t, trace, target, isProjectOrderPage), ordered: true},
	} {
		custom := explaintest.AnalyzedPlanUnder(t, ctx, r.db.Pool, read.statement.SQL, nil, read.statement.Args...)
		requireProjectOrderRead(t, keys, read.name+", planned for the request's values", custom, read.ordered, true)
		generic := genericPlanOf(t, ctx, r, read.statement.SQL)
		requireProjectOrderRead(t, keys, read.name+", under the generic plan", generic, read.ordered, false)
	}
}

// projectOrderWithoutIndexes are the settings under which a read of artifacts reads no index: the
// list's page then reads the table whole and sorts what it keeps, as it did before
// artifacts_project_order.
var projectOrderWithoutIndexes = []string{
	"set local enable_indexscan = off", "set local enable_indexonlyscan = off", "set local enable_bitmapscan = off",
}

// The pages of one project's artifacts answer the rows, in the order, that the same page statement
// answers when it reads no index, ties on created_at included: every page of 20 of a project whose
// runs of five artifacts were created at one instant each (seedProjectOrderArtifacts), each read
// through GET /api/v2/projects/{key}/artifacts, whose page statement reads artifacts_project_order,
// lists the ids the server's page statement answers for the same pages with every index read off
// (projectOrderWithoutIndexes), which reads the table and sorts. A control that orders each run's
// ties the other way answers the pages otherwise. The uuid's own order is no such control: a uuid's
// canonical text, lower-case hex digits with its hyphens at fixed places, compares as its bytes do.
func TestTheProjectArtifactListAnswersTheOrderItAnswersWithoutTheIndex(t *testing.T) {
	t.Parallel()
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	ctx := context.Background()
	project := seedProjectOrderArtifacts(t, r)[17]
	var listed []string
	var statement *crossRankStatement
	for offset := 0; offset < projectOrderPlanListed; offset += 20 {
		target := fmt.Sprintf("/api/v2/projects/%s/artifacts?limit=20&offset=%d", project, offset)
		for _, item := range listProjectOrderPage(t, r, target).Items {
			var row struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(item, &row); err != nil {
				t.Fatalf("GET %s: decode a row: %v", target, err)
			}
			listed = append(listed, row.ID)
		}
		if statement == nil {
			statement = projectOrderStatement(t, trace, target, isProjectOrderPage)
		}
	}
	if len(listed) != projectOrderPlanListed {
		t.Fatalf("the pages of %s list %d artifacts, want its %d", project, len(listed), projectOrderPlanListed)
	}
	keys := explaintest.NewIndexKeys(r.db.Pool)
	keys.RequireIndexKeyed(t, explaintest.AnalyzedPlanUnder(t, ctx, r.db.Pool, statement.SQL, nil, statement.Args...),
		"artifacts_project_order", "the list's page", explaintest.CondRequired)
	unindexed := explaintest.AnalyzedPlanUnder(t, ctx, r.db.Pool, statement.SQL, projectOrderWithoutIndexes, statement.Args...)
	for _, node := range explaintest.Nodes(t, unindexed) {
		if node.Index == "artifacts_project_order" {
			t.Fatalf("the list's page with every index read off still reads artifacts_project_order (%s):\n%s", node, explaintest.Outline(t, unindexed))
		}
	}
	if before := projectOrderPageIDs(t, r, statement.SQL, project); !slices.Equal(listed, before) {
		t.Errorf("the pages of %s list\n%v\nwhere the page statement that reads no index lists\n%v", project, listed, before)
	}
	reversed := strings.Replace(statement.SQL, "order by created_at, id limit", "order by created_at, id desc limit", 1)
	if control := projectOrderPageIDs(t, r, reversed, project); slices.Equal(listed, control) {
		t.Errorf("the control, which orders each run's ties the other way, lists the pages of %s as the list does, so the comparison tells no order of ties apart", project)
	}
}

// projectOrderPageIDs is the id of each row statement, a page statement of the list of project's
// artifacts, answers for every page of 20 of project, in order, read with every index read off
// (projectOrderWithoutIndexes).
func projectOrderPageIDs(t *testing.T, r *crossRankRig, statement, project string) []string {
	t.Helper()
	ctx := context.Background()
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range projectOrderWithoutIndexes {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var ids []string
	for offset := 0; offset < projectOrderPlanListed; offset += 20 {
		rows, err := tx.Query(ctx, statement, project, 20, offset)
		if err != nil {
			t.Fatalf("read the page at %d: %v", offset, err)
		}
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				rows.Close()
				t.Fatalf("read a row of the page at %d: %v", offset, err)
			}
			id, _ := values[0].(string)
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the page at %d: %v", offset, err)
		}
	}
	return ids
}

// requireProjectOrderRead holds plan, a plan of a project artifact list's count or page, to reading
// artifacts through artifacts_project_order under a condition on project_key, and never by a
// sequential scan; where ordered, the page's, to no sort above its read of that index, which
// answers the page in its order; and where analyzed, run and measured, to reading no more rows of
// artifacts than the project holds, every row a Filter or a recheck removed included
// (explaintest.ScanReads), a Bitmap Index Scan's rows counted once, in the Bitmap Heap Scan that
// reads them. The count may read the index alone, by an index-only scan, or the index and the heap
// pages it names, by a bitmap heap scan: a vacuum marks a heap page all-visible only where every
// transaction still open in the database sees each row on it, and the planner reads the heap for
// the rest. subject names the plan in each failure.
func requireProjectOrderRead(t *testing.T, keys *explaintest.IndexKeys, subject string, plan json.RawMessage, ordered, analyzed bool) {
	t.Helper()
	explaintest.LogPlan(t, subject, plan)
	if explaintest.SeqScansRelation(t, plan, "artifacts") {
		t.Errorf("%s reads artifacts sequentially:\n%s", subject, explaintest.Outline(t, plan))
	}
	keys.RequireIndexKeyed(t, plan, "artifacts_project_order", subject, explaintest.CondRequired)
	nodes := explaintest.Nodes(t, plan)
	for _, node := range nodes {
		if node.Index != "artifacts_project_order" {
			continue
		}
		for above := node.Parent; ordered && above >= 0; above = nodes[above].Parent {
			if nodes[above].Type == "Sort" || nodes[above].Type == "Incremental Sort" {
				t.Errorf("%s sorts what it reads of artifacts_project_order (%s):\n%s", subject, nodes[above], explaintest.Outline(t, plan))
			}
		}
	}
	if !analyzed {
		return
	}
	var read float64
	var reads []string
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation != "artifacts" || scan.Node.Type == "Bitmap Index Scan" {
			continue
		}
		read += scan.RowsRead
		reads = append(reads, scan.String())
	}
	t.Logf("%s reads:\n  %s", subject, strings.Join(reads, "\n  "))
	if read > projectOrderPlanArtifacts {
		t.Errorf("%s reads %.0f rows of artifacts, more than the project's %d of the table's %d:\n%s",
			subject, read, projectOrderPlanArtifacts, projectOrderPlanProjects*projectOrderPlanArtifacts, explaintest.Outline(t, plan))
	}
}
