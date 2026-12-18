package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// negativeControlChecks is a Verification document holding a check of each `when`: nc-default
// names none and so runs before the merge, the schema's default; nc-before names before_merge;
// nc-after runs after the merge and nc-trunk on the default branch.
const negativeControlChecks = ":::check{#nc-default surface=\"cli\" run=\"go test ./...\"}\n" +
	"A pass states the negative control that would have caught its failure.\n" +
	":::\n\n" +
	":::check{#nc-before when=\"before_merge\" surface=\"cli\" run=\"go test ./...\"}\n" +
	"A pre-merge check that says when it runs.\n" +
	":::\n\n" +
	":::check{#nc-after when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#nc-trunk when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

// statedNegativeControl is a negative control a result states.
const statedNegativeControl = "Removed the refusal from recordCheckResult and the test read 201."

// negativeControlInput is what a result's input carries as its negative control: nothing at all
// when sent is false, value when it is true.
type negativeControlInput struct {
	name  string
	sent  bool
	value string
}

// emptyNegativeControls are the negative controls a pass is refused for: the field absent, the
// empty string, and whitespace alone.
var emptyNegativeControls = []negativeControlInput{
	{name: "no negative_control", sent: false},
	{name: "an empty negative_control", sent: true, value: ""},
	{name: "a negative_control of whitespace alone", sent: true, value: " \t\n "},
}

// negativeControlCheckBlocks are the checks of negativeControlChecks, each with the words a failure
// names it by, its `when` among them: the two that run before the merge, then the after_merge and
// the default_branch check.
var negativeControlCheckBlocks = []struct{ id, what string }{
	{id: "nc-default", what: "check nc-default, which names no when"},
	{id: "nc-before", what: "before_merge check nc-before"},
	{id: "nc-after", what: "after_merge check nc-after"},
	{id: "nc-trunk", what: "default_branch check nc-trunk"},
}

// negativeControlBody is resultBody for one check and verdict at headCommit, carrying control
// as its negative control.
func negativeControlBody(check, verdict string, control negativeControlInput, fields map[string]any) map[string]any {
	body := resultBody(check, verdict, headCommit, fields)
	delete(body, "negative_control")
	if control.sent {
		body["negative_control"] = control.value
	}
	return body
}

// checkResultRowsOf counts the check_results rows recorded against one check block.
func checkResultRowsOf(t *testing.T, database *store.Store, blockID string) int {
	t.Helper()
	return int(countRows(t, database, `select count(*) from check_results where check_block_id = $1`, blockID))
}

// storedCheckResultRow is one check_results row as stored, every column and the row version
// (xmin) beside it, so a test can tell that nothing rewrote the row.
func storedCheckResultRow(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(),
		`select r.xmin::text || ' ' || row_to_json(r)::text from check_results r where r.id = $1`, id).Scan(&row); err != nil {
		t.Fatalf("read the stored result %s: %v", id, err)
	}
	return row
}

// A pass states the negative control that turned its check red on purpose, whatever the check's
// `when`. Each writer of a role's result, the record and its dry run under /api/v1 and under
// /api/v2 (negativeControlRoutes), refuses a pass whose negative_control is absent, empty or
// whitespace alone with 400 NEGATIVE_CONTROL_REQUIRED, naming the field and the check's block id
// and storing nothing, for a check of each `when`: before_merge, after_merge, default_branch and
// none named. A check the issue does not hold answers 400 UNKNOWN_CHECK first. The same pass
// stating a negative control is recorded, 201, and the dry run answers it 200, storing nothing
// (requireTheRouteRefusesAPassWithNoNegativeControl). A row stored before this rule, whose
// negative_control is the empty string the column defaults to, still reads back with its verdict,
// its commit and its role, its check still lists it, and no row is rewritten. No backfill runs:
// the backfill's passes leave that row as it was stored, and so does every migration numbered above
// releasedBeforeTheRule, run over a row stored before it
// (requireNoMigrationRewritesAPassStoredBeforeTheRule).
func TestEachResultWriterRefusesAPassWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "RESNC", "Negative controls", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", negativeControlChecks)

	// A pass of the pre-merge check stored before the rule, by SQL: its negative_control is the
	// column's default, the empty string.
	var version int
	var digest string
	if err := database.Pool.QueryRow(ctx, `
		select d.changed_version, d.text_sha256 from document_blocks d
		where d.artifact_id = $1::uuid and d.block_id = 'nc-default' and d.type = 'check'
	`, verification.Artifact.ID).Scan(&version, &digest); err != nil {
		t.Fatalf("read the indexed check nc-default: %v", err)
	}
	var storedID string
	if err := database.Pool.QueryRow(ctx, `
		insert into check_results (
			issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, actor
		)
		values ($1, $1, $2::uuid, 'nc-default', $3, $4, 'tester', $5, 'pass', '{"kind":"user","id":"alice"}')
		returning id::text
	`, issue.Key, verification.Artifact.ID, version, digest, mergeCommit).Scan(&storedID); err != nil {
		t.Fatalf("store a pass with no negative control as the release before this rule stored one: %v", err)
	}
	storedBefore := storedCheckResultRow(t, database, storedID)

	for _, route := range negativeControlRoutes(handler, issue.Key) {
		requireTheRouteRefusesAPassWithNoNegativeControl(t, database, issue.Key, route)
	}

	// The row stored before the rule reads back under its check with its verdict, its commit and
	// its role, and nothing - neither the read nor any record since - rewrote it.
	var stored *displaymodel.CheckResult
	results := checkOf(t, readResults(t, handler, issue.Key), "nc-default").Results
	for index := range results {
		if results[index].ID == storedID {
			stored = &results[index]
		}
	}
	if stored == nil {
		t.Fatalf("nc-default's results = %+v, want the pass stored before the rule among them", results)
	}
	if stored.Verdict != "pass" || stored.CommitSHA != mergeCommit || stored.Role != "tester" || stored.NegativeControl != "" {
		t.Fatalf("the pass stored before the rule reads back as %+v, want a pass at %s by tester with no negative control",
			*stored, mergeCommit)
	}
	if after := storedCheckResultRow(t, database, storedID); after != storedBefore {
		t.Fatalf("the pass stored before the rule was rewritten:\nbefore %s\nafter  %s", storedBefore, after)
	}

	// No backfill runs over it: the backfill's passes, which a boot of this build runs
	// (graphcensus.Backfill, as `envoy-dispatch backfill-graph-store` runs them), leave the row as
	// it was stored, its row version and every column.
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("run the backfill's passes over the store holding the pass stored before the rule: %v", err)
	}
	if after := storedCheckResultRow(t, database, storedID); after != storedBefore {
		t.Fatalf("the backfill's passes rewrote the pass stored before the rule with no negative control, and no backfill may run over it:\nbefore %s\nafter  %s",
			storedBefore, after)
	}
	requireNoMigrationRewritesAPassStoredBeforeTheRule(t)
}

// releasedBeforeTheRule is a migration main released before this rule: a store migrated through it
// and no further holds a pass as a release before the rule stored one, and every migration numbered
// above it, main's later ones and any added after them, runs over a row stored through it.
const releasedBeforeTheRule = 20261116035709

// requireNoMigrationRewritesAPassStoredBeforeTheRule holds that no migration numbered above
// releasedBeforeTheRule is a backfill of a result stored before the rule. On a store this tree's
// runner migrated through releasedBeforeTheRule and no further, it writes by SQL a project, an
// issue, its Verification document and a pass of nc-default whose negative_control is the column's
// default, the empty string, as a release before the rule stored one. It then migrates the store
// through this tree's newest migration, as this build's boot does, so that every migration numbered
// above releasedBeforeTheRule runs over the row, and finds the row as it was stored: its row
// version, and every column it held then holding the same value, negative_control still the empty
// string.
func requireNoMigrationRewritesAPassStoredBeforeTheRule(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	key := fmt.Sprintf("this tree's runner through %d (a migration main released before the rule)", releasedBeforeTheRule)
	database := storetest.OpenFrom(t, key, func(databaseURL string) error {
		earlier, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer earlier.Pool.Close()
		return earlier.MigrateThrough(ctx, releasedBeforeTheRule)
	})
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('NCOLD', 'Negative controls before the rule', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('NCOLD-1', 'NCOLD', 1, 'A pass stored before the rule', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("write the project and the issue as the release before the rule wrote them: %v", err)
	}
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('NCOLD-1', 'NCOLD', 'verification-md', 'verification.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&document); err != nil {
		t.Fatalf("write the Verification document as the release before the rule wrote it: %v", err)
	}
	var stored string
	if err := database.Pool.QueryRow(ctx, `
		insert into check_results (
			issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, actor
		)
		values ('NCOLD-1', 'NCOLD-1', $1::uuid, 'nc-default', 1, md5('nc-default'), 'tester', $2, 'pass', '{"kind":"user","id":"alice"}')
		returning id::text
	`, document, mergeCommit).Scan(&stored); err != nil {
		t.Fatalf("store a pass with no negative control as the release before the rule stored one: %v", err)
	}
	var versionBefore, rowBefore string
	if err := database.Pool.QueryRow(ctx,
		`select r.xmin::text, to_jsonb(r)::text from check_results r where r.id = $1::uuid`, stored).Scan(&versionBefore, &rowBefore); err != nil {
		t.Fatalf("read the pass stored before the rule: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store holding the pass stored before the rule through every migration above %d: %v", releasedBeforeTheRule, err)
	}
	var versionAfter, rowAfter string
	var held bool
	if err := database.Pool.QueryRow(ctx,
		`select r.xmin::text, to_jsonb(r)::text, to_jsonb(r) @> $2::jsonb from check_results r where r.id = $1::uuid`,
		stored, rowBefore).Scan(&versionAfter, &rowAfter, &held); err != nil {
		t.Fatalf("read the pass stored before the rule after the migrations above %d: %v", releasedBeforeTheRule, err)
	}
	if versionAfter != versionBefore || !held {
		t.Fatalf("the migrations above %d rewrote the pass stored before the rule with no negative control, and no backfill may run over it:\nbefore xmin %s %s\nafter  xmin %s %s",
			releasedBeforeTheRule, versionBefore, rowBefore, versionAfter, rowAfter)
	}
}

// A fail needs no negative control: it is the check seen failing. Each writer of a role's result
// (negativeControlRoutes) takes a fail of a check of each `when` whose negative_control is absent,
// empty or whitespace alone: the record stores it with the field as sent and appends
// result.recorded, and the dry run answers 200 and stores nothing.
func TestAFailWithNoNegativeControlIsStillRecorded(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESNF", "Fails with no negative control", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", negativeControlChecks)

	for _, route := range negativeControlRoutes(handler, issue.Key) {
		eventsBefore := resultEventsOn(t, database, issue.Key)
		stored := 0
		for _, check := range negativeControlCheckBlocks {
			for _, control := range emptyNegativeControls {
				rowsBefore := checkResultRowsOf(t, database, check.id)
				route.requireAccepted(t, route.send(t, negativeControlBody(check.id, "fail", control, map[string]any{"failed": 1})),
					route.prefix+"a fail of "+check.what+" with "+control.name, "fail", control)
				want := rowsBefore
				if route.stores {
					want++
					stored++
				}
				if rows := checkResultRowsOf(t, database, check.id); rows != want {
					t.Fatalf("%sa fail of %s with %s took its rows from %d to %d, want %d",
						route.prefix, check.what, control.name, rowsBefore, rows, want)
				}
			}
		}
		if events := resultEventsOn(t, database, issue.Key); events != eventsBefore+stored {
			t.Fatalf("%s%s holds %d result.recorded events after the fails, want %d",
				route.prefix, issue.Key, events, eventsBefore+stored)
		}
	}
}

// A closed issue answers 409 ISSUE_CLOSED first: the refusal of a pass that states no negative
// control sits after the closed-issue refusal in recordCheckResult, so a pass of a check that runs
// before the merge is refused ISSUE_CLOSED on a closed issue whatever its negative_control holds,
// and nothing is stored. A closed issue takes a result of its after_merge and default_branch
// checks, so it refuses a pass of each whose negative_control is absent, empty or whitespace alone
// with 400 NEGATIVE_CONTROL_REQUIRED, storing nothing, and records the same pass stating one. The
// record answers alike under /api/v1 and /api/v2.
func TestAClosedIssueRefusesABeforeMergeResultFirst(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESNX", "Closed negative controls", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", negativeControlChecks)
	if closed := dispatchRequest(t, handler, http.MethodPatch, owner, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close the issue: status=%d body=%s", closed.Code, closed.Body.String())
	}

	stated := negativeControlInput{name: "a stated negative_control", sent: true, value: statedNegativeControl}
	controls := append(append([]negativeControlInput{}, emptyNegativeControls...), stated)
	for _, route := range negativeControlRoutes(handler, issue.Key) {
		// The dry run leaves a closed issue to the record, which judges it under the issue's lock.
		if !route.stores {
			continue
		}
		eventsBefore := resultEventsOn(t, database, issue.Key)
		for _, check := range negativeControlCheckBlocks[:2] {
			for _, control := range controls {
				refused := route.send(t, negativeControlBody(check.id, "pass", control, nil))
				want := route.codeName(apicode.IssueClosed)
				if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != want {
					t.Errorf("%sa pass of %s with %s on a closed issue: status=%d body=%s, want 409 %s first",
						route.prefix, check.what, control.name, refused.Code, refused.Body.String(), want)
				}
			}
			if rows := checkResultRowsOf(t, database, check.id); rows != 0 {
				t.Errorf("%sthe refused passes of %s on a closed issue stored %d rows, want none", route.prefix, check.what, rows)
			}
		}
		if events := resultEventsOn(t, database, issue.Key); events != eventsBefore {
			t.Errorf("%s%s holds %d result.recorded events after refusals alone, want %d",
				route.prefix, issue.Key, events, eventsBefore)
		}

		for _, check := range negativeControlCheckBlocks[2:] {
			rowsBefore := checkResultRowsOf(t, database, check.id)
			for _, control := range emptyNegativeControls {
				route.requireRefused(t, route.send(t, negativeControlBody(check.id, "pass", control, nil)),
					route.prefix+"a pass of "+check.what+" with "+control.name+" on a closed issue", check.id)
			}
			if rows := checkResultRowsOf(t, database, check.id); rows != rowsBefore {
				t.Errorf("%sthe refused passes of %s on a closed issue took its rows from %d to %d, want none stored",
					route.prefix, check.what, rowsBefore, rows)
			}
			route.requireAccepted(t, route.send(t, negativeControlBody(check.id, "pass", stated, nil)),
				route.prefix+"a pass of "+check.what+" stating its negative control on a closed issue", "pass", stated)
		}
	}
}

// negativeControlRoute is one of the four writers of a role's result, each of which judges its
// negative control: the record (POST .../results), which stores a result it takes and answers 201,
// and its dry run (POST .../results/dry-run), which stores nothing and answers 200 with the line the
// record would print, each under /api/v1 and under /api/v2. prefix starts each failure a case of
// the route prints, and codeName is the name the route's version answers a code by.
type negativeControlRoute struct {
	prefix   string
	status   int
	stores   bool
	codeName func(apicode.Code) string
	send     func(t *testing.T, body map[string]any) *httptest.ResponseRecorder
}

// negativeControlRoutes are the record and the dry run of a result on issueKey, under /api/v1 and
// then under /api/v2.
func negativeControlRoutes(handler http.Handler, issueKey string) []negativeControlRoute {
	post := func(target string) func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, target, body, "alice")
		}
	}
	return []negativeControlRoute{
		{prefix: "POST /api/v1/issues/{key}/results: ", status: http.StatusCreated, stores: true, codeName: apicode.Code.V1Name,
			send: func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
				return recordResult(t, handler, issueKey, body)
			}},
		{prefix: "POST /api/v1/issues/{key}/results/dry-run: ", status: http.StatusOK, stores: false, codeName: apicode.Code.V1Name,
			send: post("/api/v1/issues/" + issueKey + "/results/dry-run")},
		{prefix: "POST /api/v2/issues/{key}/results: ", status: http.StatusCreated, stores: true, codeName: apicode.Code.Name,
			send: post("/api/v2/issues/" + issueKey + "/results")},
		{prefix: "POST /api/v2/issues/{key}/results/dry-run: ", status: http.StatusOK, stores: false, codeName: apicode.Code.Name,
			send: post("/api/v2/issues/" + issueKey + "/results/dry-run")},
	}
}

// requireAccepted holds that route took a result of verdict stating control: the record stores the
// verdict and the negative control as sent, and the dry run answers the line naming the verdict at
// headCommit.
func (route negativeControlRoute) requireAccepted(t *testing.T, response *httptest.ResponseRecorder, what, verdict string, control negativeControlInput) {
	t.Helper()
	if response.Code != route.status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), route.status)
	}
	if route.stores {
		if result := decodeBody[recordedResult](t, response).Result; result.Verdict != verdict ||
			result.NegativeControl != control.value {
			t.Fatalf("%s was recorded as verdict %q, negative_control %q; want %q and %q",
				what, result.Verdict, result.NegativeControl, verdict, control.value)
		}
		return
	}
	want := verdict + " at " + headCommit
	if line := decodeBody[resultDryRun](t, response).Line; !strings.Contains(line, want) {
		t.Fatalf("%s answered line %q, want it to name %s", what, line, want)
	}
}

// requireRefused holds that route refused a pass of check with 400 NEGATIVE_CONTROL_REQUIRED, its
// error naming the field negative_control and the check.
func (route negativeControlRoute) requireRefused(t *testing.T, response *httptest.ResponseRecorder, what, check string) {
	t.Helper()
	want := route.codeName(apicode.NegativeControlRequired)
	code, message := refusalOf(t, response)
	if response.Code != http.StatusBadRequest || code != want {
		t.Errorf("%s: status=%d body=%s, want 400 %s", what, response.Code, response.Body.String(), want)
		return
	}
	if !strings.Contains(message, "negative_control") || !strings.Contains(message, check) {
		t.Errorf("the refusal of %s says %q, want it to name the field negative_control and the check %s", what, message, check)
	}
}

// requireTheRouteRefusesAPassWithNoNegativeControl holds that route answers a pass of a check the
// issue does not hold 400 UNKNOWN_CHECK whatever its negative_control, and, for a check of each
// `when`, refuses a pass whose negative_control is absent, empty or whitespace alone with 400
// NEGATIVE_CONTROL_REQUIRED, storing nothing, and takes the same pass stating a negative control.
// The record stores and appends an event for each pass stating its negative control, and the dry
// run stores no row and appends no event for any call.
func requireTheRouteRefusesAPassWithNoNegativeControl(t *testing.T, database *store.Store, issueKey string, route negativeControlRoute) {
	t.Helper()
	eventsBefore := resultEventsOn(t, database, issueKey)
	for _, control := range emptyNegativeControls {
		unknown := route.send(t, negativeControlBody("nc-missing", "pass", control, nil))
		want := route.codeName(apicode.UnknownCheck)
		if code, _ := refusalOf(t, unknown); unknown.Code != http.StatusBadRequest || code != want {
			t.Errorf("%sa pass of nc-missing, a check the issue does not hold, with %s: status=%d body=%s, want 400 %s first",
				route.prefix, control.name, unknown.Code, unknown.Body.String(), want)
		}
	}
	stored := 0
	for _, check := range negativeControlCheckBlocks {
		rowsBefore := checkResultRowsOf(t, database, check.id)
		for _, control := range emptyNegativeControls {
			route.requireRefused(t, route.send(t, negativeControlBody(check.id, "pass", control, nil)),
				route.prefix+"a pass of "+check.what+" with "+control.name, check.id)
		}
		if rows := checkResultRowsOf(t, database, check.id); rows != rowsBefore {
			t.Errorf("%sthe refused passes of %s took its rows from %d to %d, want none stored",
				route.prefix, check.what, rowsBefore, rows)
		}
		control := negativeControlInput{sent: true, value: statedNegativeControl}
		route.requireAccepted(t, route.send(t, negativeControlBody(check.id, "pass", control, nil)),
			route.prefix+"a pass of "+check.what+" stating its negative control", "pass", control)
		want := rowsBefore
		if route.stores {
			want++
			stored++
		}
		if rows := checkResultRowsOf(t, database, check.id); rows != want {
			t.Errorf("%sthe pass of %s stating its negative control took its rows from %d to %d, want %d",
				route.prefix, check.what, rowsBefore, rows, want)
		}
	}
	if events := resultEventsOn(t, database, issueKey); events != eventsBefore+stored {
		t.Errorf("%s%s holds %d result.recorded events after the passes, want %d",
			route.prefix, issueKey, events, eventsBefore+stored)
	}
}
