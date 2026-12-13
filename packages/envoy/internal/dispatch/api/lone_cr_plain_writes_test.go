package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// A text a caller writes with a lone carriage return into a free-text field no reader takes for
// markdown is stored with a line feed there, as a markdown field's is
// (TestMarkdownFieldWritesStoreLineFeeds): an issue's title, written and edited; an external link's
// kind; a result's surface, run, negative control and retraction reason, the same
// retraction sent again through /api/v2 changing nothing over a reason an earlier write stored with
// its carriage return; what a CI job observed; a constraint's reference, value and where it was
// taken; a risk's early warning and prevention; a priority's title and owner, written and edited,
// an edit's expected.title matching a title an earlier write stored with a raw CR; and a retro's
// rating reason, the same rating sent again through /api/v2 changing nothing over a reason stored
// with a raw CR. Each is read back from the row the write stored, and is written through /api/v1,
// and through /api/v2 where both serve it. An identifier is never rewritten this way: a lone CR in
// one is refused (TestIssueIdentifierWritesRefuseALoneCR).
func TestPlainFieldWritesStoreLineFeeds(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	handler, database := rig.handler, rig.database
	const sent, again, more = "One\rtwo.", "Three\rfour.", "Five\rsix."
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("CP%c%c", 'A'+projects/26, 'A'+projects%26), "Line feeds of a plain field", "A spec\n").Key
	}
	answered := func(t *testing.T, response *httptest.ResponseRecorder, status int, what string) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, what, response, status)
	}
	post := func(t *testing.T, path string, body map[string]any, what string) *httptest.ResponseRecorder {
		t.Helper()
		return answered(t, dispatchRequest(t, handler, http.MethodPost, path, body, "alice"), http.StatusCreated, what)
	}
	patch := func(t *testing.T, path string, body map[string]any, what string) {
		t.Helper()
		answered(t, dispatchRequest(t, handler, http.MethodPatch, path, body, "alice"), http.StatusOK, what)
	}
	idOf := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	stored := func(t *testing.T, what, query string, args ...any) string {
		t.Helper()
		return storedText(t, database, what, query, args...)
	}
	attribute := func(t *testing.T, kind, id, name string) string {
		t.Helper()
		return stored(t, "the "+name+" of "+kind+" "+id,
			`select coalesce(attributes->>$3::text, '') from graph_nodes where kind = $1 and id = $2`, kind, id, name)
	}
	titleOf := func(t *testing.T, key string) string {
		t.Helper()
		return stored(t, "the title of "+key, `select title from issues where key = $1`, key)
	}
	resultIssue := func(t *testing.T) string {
		t.Helper()
		key := issue(t)
		uploadDocument(t, handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
		return key
	}
	record := func(t *testing.T, prefix, key string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := resultBody("k1", "pass", headCommit, fields)
		delete(body, "role")
		return dispatchRequest(t, handler, http.MethodPost, prefix+"/issues/"+key+"/results", body, "alice")
	}
	recorded := func(t *testing.T, response *httptest.ResponseRecorder) displaymodel.CheckResult {
		t.Helper()
		return decodeBody[recordedResult](t, answered(t, response, http.StatusCreated, "record the result")).Result
	}
	retract := func(t *testing.T, prefix, id string) *httptest.ResponseRecorder {
		t.Helper()
		if prefix == "/api/v2" {
			return dispatchRequest(t, handler, http.MethodPut, prefix+"/results/"+id+"/state", map[string]any{
				"state": "retracted", "reason": sent,
			}, "alice")
		}
		return retractAsPerson(t, handler, id, sent)
	}
	priorityAttribute := func(t *testing.T, id, name string) string {
		t.Helper()
		return stored(t, "the "+name+" of priority "+id,
			`select attributes->>$2::text from priority_nodes where kind = $3 and id = $1`, id, name, prioritystore.KindPriority)
	}
	daemonOf := func(key string) map[string]any {
		return daemonSessionOf(strings.Split(key, "-")[0])
	}
	stepAttribute := func(t *testing.T, id, name string) string {
		t.Helper()
		return stored(t, "the "+name+" of step "+id,
			`select attributes->>$2::text from workflow_nodes where kind = $3 and id = $1`, id, name, workflowstore.KindStep)
	}
	rate := func(t *testing.T, prefix, key, id, what string) {
		t.Helper()
		answered(t, sessionRequest(t, handler, http.MethodPut, prefix+"/issues/"+key+"/steps/"+id+"/rating",
			withFields(retroIdentity(daemonOf(key), 1), map[string]any{"rating": 3, "rating_reason": sent})), http.StatusOK, what)
	}

	issueTitle := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			key := decodeBody[model.Issue](t, post(t, prefix+"/issues", map[string]any{
				"project": strings.Split(issue(t), "-")[0], "title": sent, "force": true,
			}, "create the issue")).Key
			requireLineFeeds(t, "the written title", titleOf(t, key), sent)
		}
	}
	issueTitleEdited := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			key := issue(t)
			patch(t, prefix+"/issues/"+key, map[string]any{"title": again}, "edit the title")
			requireLineFeeds(t, "the edited title", titleOf(t, key), again)
		}
	}
	externalLink := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			key := issue(t)
			// A URL links one issue (issue_external_links_url), so each issue's link is its own. The
			// URL is an identifier, sent with no carriage return; the kind is free text.
			address := "https://example.com/tracker/" + key
			patch(t, prefix+"/issues/"+key, map[string]any{
				"external_links": []map[string]string{{"url": address, "kind": sent}},
			}, "link the issue")
			var link, kind string
			if err := database.Pool.QueryRow(t.Context(), `select url, kind from issue_external_links where issue_key = $1`, key).Scan(&link, &kind); err != nil {
				t.Fatalf("read the external link of %s: %v", key, err)
			}
			if link != address {
				t.Errorf("the link's URL is stored as %q, want %q as sent", link, address)
			}
			requireLineFeeds(t, "the link's kind", kind, sent)
		}
	}
	resultTexts := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			result := recorded(t, record(t, prefix, resultIssue(t), map[string]any{
				"surface": sent, "run": again, "negative_control": more,
			}))
			var surface, run, control string
			if err := database.Pool.QueryRow(t.Context(), `select surface, run, negative_control from check_results where id = $1::uuid`,
				result.ID).Scan(&surface, &run, &control); err != nil {
				t.Fatalf("read result %s: %v", result.ID, err)
			}
			requireLineFeeds(t, "the result's surface", surface, sent)
			requireLineFeeds(t, "the result's run", run, again)
			requireLineFeeds(t, "the result's negative control", control, more)
		}
	}
	retractionReason := func(prefix string, status int) func(t *testing.T) {
		return func(t *testing.T) {
			result := recorded(t, record(t, "/api/v1", resultIssue(t), nil))
			answered(t, retract(t, prefix, result.ID), status, "retract the result")
			retraction, held := storedRetraction(t, database, result.ID)
			if !held {
				t.Fatalf("result %s holds no retraction once it is retracted", result.ID)
			}
			requireLineFeeds(t, "the retraction's reason", retraction.Reason, sent)
		}
	}
	// The row holds the reason as an older write stored it. The same retraction sent again is 200
	// with no second result.retracted event and no rewrite of the reason.
	retractionRetried := func(t *testing.T) {
		key := resultIssue(t)
		result := recorded(t, record(t, "/api/v1", key, nil))
		answered(t, retract(t, "/api/v2", result.ID), http.StatusOK, "retract the result")
		seedExec(t, database, "the retraction with a raw CR in its reason",
			`update check_result_retractions set reason = $2 where result_id = $1`, result.ID, sent)
		answered(t, retract(t, "/api/v2", result.ID), http.StatusOK,
			"retract the result again with the same reason, over the one stored with a raw CR")
		if events := retractionEventsOn(t, database, key); events != 1 {
			t.Errorf("the same retraction sent again left %d result.retracted events, want the 1 that retracted the result", events)
		}
		if retraction, _ := storedRetraction(t, database, result.ID); retraction.Reason != sent {
			t.Errorf("the same retraction sent again left the reason %q, want the stored %q as it stood", retraction.Reason, sent)
		}
	}
	specObserved := func(t *testing.T) {
		specs := newSpecResultsRig(t)
		body := passOf(probeCheck)
		body["observed"] = sent
		id := stored201(t, specs.post(t, specResultsProject, specs.token(nil), body)).ID
		observed := storedText(t, specs.database, "what the job observed",
			`select attestation->'predicate'->>'observed' from spec_check_results where id = $1::uuid`, id)
		requireLineFeeds(t, "what the job observed", observed, sent)
	}
	constraintReference := func(t *testing.T) {
		constraint := decodeBody[constraintRead](t, post(t, "/api/v1/issues/"+rig.issue+"/constraints", map[string]any{
			"standard": "Every write is idempotent.", "reference": sent,
		}, "write the standard"))
		requireLineFeeds(t, "the constraint's reference", attribute(t, graphstore.KindConstraint, constraint.ID, graphstore.AttributeReference), sent)
	}
	constraintValue := func(t *testing.T) {
		constraint := decodeBody[constraintRead](t, post(t, "/api/v1/issues/"+rig.issue+"/constraints", map[string]any{
			"measurement": "The p99 of a write.", "value": sent, "taken_where": again,
		}, "write the measurement"))
		requireLineFeeds(t, "the constraint's value", attribute(t, graphstore.KindConstraint, constraint.ID, graphstore.AttributeValue), sent)
		requireLineFeeds(t, "where the constraint was taken", attribute(t, graphstore.KindConstraint, constraint.ID, graphstore.AttributeTakenWhere), again)
	}
	riskTexts := func(t *testing.T) {
		premortem := decodeBody[lensInvoked](t, post(t, "/api/v1/issues/"+rig.issue+"/lenses", map[string]any{
			"kind": graphstore.LensKindPreMortem, "on": rig.spec,
		}, "invoke the pre-mortem"))
		risk := decodeBody[riskWritten](t, post(t, "/api/v1/issues/"+rig.issue+"/risks", map[string]any{
			"lens": premortem.Address, "heading": "Writes queue.", "early_warning": sent, "prevention": again,
		}, "write the risk"))
		requireLineFeeds(t, "the risk's early warning", attribute(t, graphstore.KindRisk, risk.ID, graphstore.AttributeEarlyWarning), sent)
		requireLineFeeds(t, "the risk's prevention", attribute(t, graphstore.KindRisk, risk.ID, graphstore.AttributePrevention), again)
	}
	priorityWritten := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			title := "Plain\rfields, " + strings.TrimPrefix(prefix, "/api/")
			id := idOf(t, post(t, prefix+"/priorities", map[string]any{"title": title, "owner": sent}, "create the priority"))
			requireLineFeeds(t, "the written title", priorityAttribute(t, id, prioritystore.AttributeTitle), title)
			requireLineFeeds(t, "the written owner", priorityAttribute(t, id, prioritystore.AttributeOwner), sent)
		}
	}
	priorityEdited := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			id := idOf(t, post(t, prefix+"/priorities", map[string]any{
				"title": "Edited plain fields, " + strings.TrimPrefix(prefix, "/api/"),
			}, "create the priority"))
			patch(t, prefix+"/priorities/"+id, map[string]any{"title": again, "owner": more}, "edit the title and the owner")
			requireLineFeeds(t, "the edited title", priorityAttribute(t, id, prioritystore.AttributeTitle), again)
			requireLineFeeds(t, "the edited owner", priorityAttribute(t, id, prioritystore.AttributeOwner), more)
		}
	}
	// The row holds the title as an older write stored it, and the edit names it as it was read.
	priorityExpectedTitle := func(t *testing.T) {
		const held = "Held\rtitle."
		id := idOf(t, post(t, "/api/v1/priorities", map[string]any{"title": "Expected over a stored CR"}, "create the priority"))
		seedExec(t, database, "the priority's title with a raw CR",
			`update priority_nodes set attributes = attributes || jsonb_build_object('title', $2::text) where kind = $3 and id = $1`,
			id, held, prioritystore.KindPriority)
		patch(t, "/api/v1/priorities/"+id, map[string]any{"title": again, "expected": map[string]any{"title": held}},
			"edit the title over the one stored with a raw CR, named as it was read")
		requireLineFeeds(t, "the title edited over the stored one", priorityAttribute(t, id, prioritystore.AttributeTitle), again)
	}
	ratingReason := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			key, retro := issue(t), uuid.NewString()
			rate(t, prefix, key, retro, "rate the retro")
			requireLineFeeds(t, "the rating's reason", stepAttribute(t, retro, workflowstore.AttributeRatingReason), sent)
		}
	}
	// The record holds the reason as an older write stored it. The same rating sent again is 200
	// with no tuple appended and no rewrite of the reason.
	ratingRetried := func(t *testing.T) {
		key, retro := issue(t), uuid.NewString()
		rate(t, "/api/v2", key, retro, "rate the retro")
		seedExec(t, database, "the retro's record with a raw CR in its rating's reason",
			`update workflow_nodes set attributes = jsonb_set(attributes, '{rating_reason}', to_jsonb($2::text)) where kind = $3 and id = $1`,
			retro, sent, workflowstore.KindStep)
		tuples := func() int64 {
			t.Helper()
			return countRows(t, database, `select count(*) from workflow_tuples where from_kind = $1 and from_id = $2`, workflowstore.KindStep, retro)
		}
		before := tuples()
		rate(t, "/api/v2", key, retro, "rate the retro again with the same reason, over the one stored with a raw CR")
		if after := tuples(); after != before {
			t.Errorf("the same rating sent again left %d tuples of the retro, want the %d it held", after, before)
		}
		if reason := stepAttribute(t, retro, workflowstore.AttributeRatingReason); reason != sent {
			t.Errorf("the same rating sent again left the reason %q, want the stored %q as it stood", reason, sent)
		}
	}

	for _, entry := range []struct {
		name  string
		write func(t *testing.T)
	}{
		{"POST /api/v1/issues: title", issueTitle("/api/v1")},
		{"POST /api/v2/issues: title", issueTitle("/api/v2")},
		{"PATCH /api/v1/issues/{key}: title", issueTitleEdited("/api/v1")},
		{"PATCH /api/v2/issues/{key}: title", issueTitleEdited("/api/v2")},
		{"PATCH /api/v1/issues/{key}: external_links kind", externalLink("/api/v1")},
		{"PATCH /api/v2/issues/{key}: external_links kind", externalLink("/api/v2")},
		{"POST /api/v1/issues/{key}/results: surface, run and negative_control", resultTexts("/api/v1")},
		{"POST /api/v2/issues/{key}/results: surface, run and negative_control", resultTexts("/api/v2")},
		{"POST /api/v1/results/{id}/retract: reason", retractionReason("/api/v1", http.StatusCreated)},
		{"PUT /api/v2/results/{id}/state retracted: reason", retractionReason("/api/v2", http.StatusOK)},
		{"PUT /api/v2/results/{id}/state retracted again over a reason stored with a raw CR: no change", retractionRetried},
		{"POST /api/v1/projects/{key}/results: observed", specObserved},
		{"POST /api/v1/issues/{key}/constraints: reference", constraintReference},
		{"POST /api/v1/issues/{key}/constraints: value and taken_where", constraintValue},
		{"POST /api/v1/issues/{key}/risks: early_warning and prevention", riskTexts},
		{"POST /api/v1/priorities: title and owner", priorityWritten("/api/v1")},
		{"POST /api/v2/priorities: title and owner", priorityWritten("/api/v2")},
		{"PATCH /api/v1/priorities/{id}: title and owner", priorityEdited("/api/v1")},
		{"PATCH /api/v2/priorities/{id}: title and owner", priorityEdited("/api/v2")},
		{"PATCH /api/v1/priorities/{id}: expected.title over a title stored with a raw CR", priorityExpectedTitle},
		{"PUT /api/v1/issues/{key}/steps/{id}/rating: rating_reason", ratingReason("/api/v1")},
		{"PUT /api/v2/issues/{key}/steps/{id}/rating: rating_reason", ratingReason("/api/v2")},
		{"PUT /api/v2/issues/{key}/steps/{id}/rating again over a reason stored with a raw CR: no change", ratingRetried},
	} {
		t.Run(entry.name, entry.write)
	}
}

func loneCRScreenshotSpelling(shot, form string) string {
	middle := len(shot) / 2
	switch form {
	case loneCRFormInterior:
		return shot[:middle] + "\r" + shot[middle:]
	case loneCRFormLeading:
		return "\r" + shot
	case loneCRFormTrailing, loneCRFormAfterRef:
		return shot + "\r"
	case loneCRFormAfterRefTail:
		return shot + "\rSIDETAIL"
	case loneCRFormOnly:
		return "\r"
	case loneCRFormLF:
		return shot + "\nSIDETAIL"
	case loneCRFormCRLF:
		return shot + "\r\nSIDETAIL"
	}
	return shot
}

func loneCRScreenshotFixture(t *testing.T, rig *loneCRFieldRig, prefix string) (key, shot string) {
	t.Helper()
	if held, ok := rig.fixtures["screenshots "+prefix]; ok {
		key, shot, _ = strings.Cut(held, " ")
		return key, shot
	}
	key = rig.newIssue(t, rig.project(t, "SHT"), "A spec\n").Key
	uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
	shot = "dispatch://" + key + "/artifact/" + uploadImage(t, rig.handler, key, "shot.png", "pixels").Artifact.Slug
	rig.fixtures["screenshots "+prefix] = key + " " + shot
	return key, shot
}

func loneCRScreenshotCase(version int, dryRun bool, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	path := "/results"
	if dryRun {
		path = "/results/dry-run"
	}
	row := loneCRFieldCase{
		name: "POST " + prefix + "/issues/{key}" + path + " screenshots[]", entryID: entry,
		fieldTerms: []string{"screenshots"}, code: apicode.ResultInput.Name(), keyed: true,
		refuses: loneCRAllFourRefused, spell: loneCRScreenshotSpelling,
	}
	if !dryRun {
		row.forms, row.ordinaryStatus = loneCRRecordingScreenshotForms, http.StatusCreated
		row.refuses = []string{loneCRFormAfterRef, loneCRFormAfterRefTail}
		row.compat = map[string]loneCRCompatAnswer{}
		for _, form := range []string{loneCRFormInterior, loneCRFormLeading, loneCRFormOnly} {
			row.compat[form] = loneCRCompatAnswer{status: http.StatusBadRequest, code: apicode.ResultInput.Name()}
		}
	}
	row.arrange = func(t *testing.T, rig *loneCRFieldRig, form, _ string) loneCRFieldAttempt {
		key, shot := loneCRScreenshotFixture(t, rig, prefix)
		sent := loneCRScreenshotSpelling(shot, form)
		body := resultBody("k1", "pass", headCommit, map[string]any{"screenshots": []string{sent}})
		delete(body, "role")
		return loneCRFieldAttempt{
			sent:    sent,
			request: loneCRJSONRequest(t, http.MethodPost, prefix+"/issues/"+key+path, body, "alice", "", ""),
			check: func(t *testing.T, response *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
				if dryRun {
					if decodeBody[resultDryRun](t, response).Line == "" {
						t.Error("the dry run answered no line")
					}
					assertLoneCRSnapshotUnchanged(t, "the dry run", before, after, loneCRKeyTables...)
					return
				}
				result := decodeBody[recordedResult](t, response).Result
				var screenshots []string
				if err := rig.database.Pool.QueryRow(t.Context(), `select screenshots from check_results where id = $1::uuid`, result.ID).Scan(&screenshots); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(screenshots, []string{sent}) || !slices.Equal(result.Screenshots, screenshots) {
					t.Errorf("the result does not hold the screenshot as sent (digest %s)", loneCRValueDigest(sent))
				}
				if countRows(t, rig.database, `select count(*) from events where type = 'result.recorded' and payload->>'result_id' = $1`, result.ID) != 1 {
					t.Error("the result has no recording event")
				}
			},
		}
	}
	return row
}

var loneCRScreenshotCases = []loneCRFieldCase{
	loneCRScreenshotCase(1, false, "r21-post-api-v1-issues-key-results-screenshots-recording"),
	loneCRScreenshotCase(1, true, "r21-post-api-v1-issues-key-results-dry-run-screenshots-dry-run"),
	loneCRScreenshotCase(2, false, "r21-post-api-v2-issues-key-results-screenshots-recording"),
	loneCRScreenshotCase(2, true, "r21-post-api-v2-issues-key-results-dry-run-screenshots-dry-run"),
}

// A recording keeps the existing reference check, which refuses a lone CR before or inside the
// reference, and newly refuses one after a valid reference. A dry run, which runs no reference
// check, refuses every lone-CR form. LF and CR LF after the reference stay as they are.
func TestResultScreenshotsRefuseALoneCRAndKeepTheExistingReferenceCheck(t *testing.T) {
	t.Parallel()
	rig := newLoneCRFieldRig(t, testServerOptions{})
	runLoneCRFieldCases(t, rig, loneCRScreenshotCases)
}
