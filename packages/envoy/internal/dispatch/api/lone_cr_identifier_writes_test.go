package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func storedText(t *testing.T, database *store.Store, what, query string, args ...any) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&text); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return text
}

var loneCRAllFourRefused = []string{loneCRFormInterior, loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly}

var loneCRThreeRefused = []string{loneCRFormInterior, loneCRFormLeading, loneCRFormTrailing}

func loneCROnlyCompat(code string) map[string]loneCRCompatAnswer {
	return map[string]loneCRCompatAnswer{loneCRFormOnly: {status: http.StatusBadRequest, code: code}}
}

func loneCRShortID() string { return strings.ReplaceAll(uuid.NewString(), "-", "")[:10] }

// requireLoneCRWholeSetRefused sends a whole-set write that pairs a valid change with a legacy
// member holding a lone CR, and requires the refusal to leave every effect, the valid change
// included, as it stood.
func requireLoneCRWholeSetRefused(t *testing.T, rig *loneCRFieldRig, label string, request *http.Request, code string, fieldTerms []string, legacy string, keyed bool) {
	t.Helper()
	if keyed {
		request.Header.Set("Idempotency-Key", uuid.NewString())
	}
	before := rig.snapshot(t)
	response := loneCRServe(rig.handler, request)
	after := rig.snapshot(t)
	requireLoneCRRefusal(t, label, response, http.StatusBadRequest, code, fieldTerms, legacy, keyed)
	assertLoneCRSnapshotUnchanged(t, label, before, after)
}

func loneCRIssueCreateCase(version int, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "POST " + prefix + "/issues labels[]", entryID: entry,
		fieldTerms: []string{"labels"}, code: "LABELS_INPUT", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("LABELS_INPUT"),
		base: "SIDEAAA-LABEL",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			project := rig.project(t, "LBC")
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, prefix+"/issues", map[string]any{
					"project": project, "title": "Labelled " + uuid.NewString(), "force": true, "labels": []string{sent},
				}, "alice", "", ""),
				check: func(t *testing.T, response *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					key := decodeBody[model.Issue](t, response).Key
					if got := issueLabels(t, rig.database, key); !slices.Equal(got, []string{strings.TrimSpace(sent)}) {
						t.Errorf("stored labels do not hold the existing trim of the sent label (digest %s)", loneCRValueDigest(sent))
					}
					if n := issueEventCount(t, rig.database, key, "issue.created"); n != 1 {
						t.Errorf("issue.created events = %d, want 1", n)
					}
				},
			}
		},
	}
}

func loneCRIssuePatchLabelsCase(version int, field, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "PATCH " + prefix + "/issues/{key} " + field + "[]", entryID: entry,
		fieldTerms: []string{field}, code: "LABELS_INPUT", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("LABELS_INPUT"),
		base: "SIDEAAA-PATCH",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "LBP"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, prefix+"/issues/"+key, map[string]any{field: []string{sent}}, "alice", "", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					labels := issueLabels(t, rig.database, key)
					if !slices.Contains(labels, strings.TrimSpace(sent)) {
						t.Errorf("stored labels do not hold the existing trim of the sent label (digest %s)", loneCRValueDigest(sent))
					}
					var eventLabels []string
					payload := storedText(t, rig.database, "the label event", `select payload->'labels' from events where issue_key = $1 and type = 'issue.updated' order by id desc limit 1`, key)
					if err := json.Unmarshal([]byte(payload), &eventLabels); err != nil || !slices.Equal(eventLabels, labels) {
						t.Errorf("issue.updated labels do not match the stored labels (%v)", err)
					}
				},
			}
		},
	}
}

func loneCRLabelFilterCase(method, pattern string) loneCRFieldCase {
	return loneCRFieldCase{
		name:   method + " " + pattern + " ?label (exact read)",
		compat: loneCROnlyCompat("LABELS_INPUT"),
		base:   "SIDEAAA-FILTER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, sent string) loneCRFieldAttempt {
			project := rig.nextProject(t, "LBF")
			key := rig.newIssue(t, project, "").Key
			stored := strings.TrimSpace(sent)
			if stored != "" {
				seedExec(t, rig.database, "the stored label a filter reads", `update issues set labels = array[$2::text] where key = $1`, key, stored)
			}
			target := strings.ReplaceAll(pattern, "{key}", project)
			query := url.Values{"label": {sent}}
			if !strings.Contains(pattern, "{key}") {
				query.Set("project", project)
			}
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, method, target+"?"+query.Encode(), nil, "alice", "", ""),
				check: func(t *testing.T, response *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					assertLoneCRSnapshotUnchanged(t, "a label read", before, after)
					if method == http.MethodHead {
						return
					}
					var rows []displaymodel.IssueSummary
					if strings.HasPrefix(pattern, "/api/v1/") {
						rows = decodeBody[[]displaymodel.IssueSummary](t, response)
					} else {
						rows = decodeBody[page[displaymodel.IssueSummary]](t, response).Items
					}
					if len(rows) != 1 || rows[0].Key != key {
						t.Errorf("the %s filter answered %d rows, want only the issue whose stored label it names exactly", form, len(rows))
					}
				},
			}
		},
	}
}

func loneCRExternalLinkCase(version int, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "PATCH " + prefix + "/issues/{key} external_links[].url", entryID: entry,
		fieldTerms: []string{"external_links", "url"}, code: "INVALID_URL", keyed: true,
		refuses: []string{loneCRFormLeading, loneCRFormTrailing},
		compat: map[string]loneCRCompatAnswer{
			loneCRFormInterior: {status: http.StatusBadRequest, code: "INVALID_URL"},
			loneCRFormOnly:     {status: http.StatusBadRequest, code: "INVALID_URL"},
		},
		spell: func(base, form string) string {
			switch form {
			case loneCRFormLF:
				return base + "\n"
			case loneCRFormCRLF:
				return base + "\r\n"
			}
			return loneCRSpell(base, form)
		},
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, _ string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "LNK"), "").Key
			base := "https://example.com/tracker/SIDEAAA-" + loneCRShortID()
			sent := loneCRSpell(base, form)
			switch form {
			case loneCRFormLF:
				sent = base + "\n"
			case loneCRFormCRLF:
				sent = base + "\r\n"
			}
			return loneCRFieldAttempt{
				sent:    sent,
				request: loneCRJSONRequest(t, http.MethodPatch, prefix+"/issues/"+key, map[string]any{"external_links": []map[string]string{{"url": sent}}}, "alice", "", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					if got := storedText(t, rig.database, "the link", `select coalesce(string_agg(url, '|'), '') from issue_external_links where issue_key = $1`, key); got != sent {
						t.Errorf("stored link is not the URL as sent (digest %s)", loneCRValueDigest(sent))
					}
					if issueEventCount(t, rig.database, key, "issue.updated") < 1 {
						t.Error("the link write appended no issue.updated event")
					}
				},
			}
		},
	}
}

func loneCRFixCheckCase(version int, entry string, keyed bool) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "PUT " + prefix + "/issues/{key}/steps/{id}/commit-set fix_check", entryID: entry,
		fieldTerms: []string{"fix_check"}, code: contracts.StepInputCode, keyed: keyed,
		refuses: loneCRAllFourRefused,
		base:    "SIDEAAA-CHECK",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			project := rig.project(t, "FIX")
			key := rig.newIssue(t, project, "").Key
			daemon := daemonSessionOf(project)
			id := uuid.NewString()
			putStepOK(t, rig.handler, key, id, implementerStart(daemon))
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPut, commitSetPath(prefix, key, id), withFields(stepIdentity(daemon), map[string]any{"fix_check": sent}), "", "agent-token", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					if got := storedText(t, rig.database, "the fix check", `select attributes->>'fix_check' from workflow_nodes where id = $1`, id); got != sent {
						t.Errorf("the fix check is not stored as sent (digest %s)", loneCRValueDigest(sent))
					}
					assertLoneCRSomeTableChanged(t, "the fix check", before, after, "workflow_nodes")
				},
			}
		},
	}
}

var loneCRIssueFieldCases = []loneCRFieldCase{
	loneCRIssueCreateCase(1, "issue-labels-create-v1"),
	loneCRIssueCreateCase(2, "issue-labels-create-v2"),
	loneCRIssuePatchLabelsCase(1, "labels", "r05-patch-api-v1-issues-key-labels"),
	loneCRIssuePatchLabelsCase(1, "labels_add", "r05-patch-api-v1-issues-key-labels-add"),
	loneCRIssuePatchLabelsCase(2, "labels", "r05-patch-api-v2-issues-key-labels-plain"),
	loneCRIssuePatchLabelsCase(2, "labels_add", "r05-patch-api-v2-issues-key-labels-add-plain"),
	loneCRLabelFilterCase(http.MethodGet, "/api/v1/issues"),
	loneCRLabelFilterCase(http.MethodHead, "/api/v1/issues"),
	loneCRLabelFilterCase(http.MethodGet, "/api/v2/issues"),
	loneCRLabelFilterCase(http.MethodHead, "/api/v2/issues"),
	loneCRLabelFilterCase(http.MethodGet, "/api/v2/projects/{key}/issues"),
	loneCRLabelFilterCase(http.MethodHead, "/api/v2/projects/{key}/issues"),
	loneCRExternalLinkCase(1, "r07-patch-api-v1-issues-key-external-links-url"),
	loneCRExternalLinkCase(2, "r07-patch-api-v2-issues-key-external-links-url-plain"),
	loneCRFixCheckCase(1, "r08-put-api-v1-issues-key-steps-id-commit-set-fix-check-daemon", false),
	loneCRFixCheckCase(2, "r08-put-api-v2-issues-key-steps-id-commit-set-fix-check-daemon", true),
}

// Labels, external links and a step's fix_check refuse a lone CR before any write. The label
// filter, a read, keeps its exact match of a stored legacy label. A whole-set write that repeats a
// legacy member is refused and applies none of its valid change.
func TestIssueIdentifierWritesRefuseALoneCR(t *testing.T) {
	t.Parallel()
	rig := newLoneCRFieldRig(t, testServerOptions{})
	runLoneCRFieldCases(t, rig, loneCRIssueFieldCases)

	legacyLabel := "SIDEAAA\rLEGACY"
	for _, version := range []int{1, 2} {
		prefix := fmt.Sprintf("/api/v%d", version)
		for _, field := range []string{"labels", "labels_add"} {
			t.Run(prefix+" whole set "+field+" with a legacy label", func(t *testing.T) {
				key := rig.newIssue(t, rig.project(t, "LBW"), "").Key
				seedExec(t, rig.database, "a legacy label", `update issues set labels = array[$2::text] where key = $1`, key, legacyLabel)
				requireLoneCRWholeSetRefused(t, rig, prefix+" "+field,
					loneCRJSONRequest(t, http.MethodPatch, prefix+"/issues/"+key, map[string]any{field: []string{"SIDE-NEW-LABEL", legacyLabel}}, "alice", "", ""),
					"LABELS_INPUT", []string{field}, legacyLabel, true)
			})
		}
		t.Run(prefix+" whole set external_links with a legacy URL", func(t *testing.T) {
			key := rig.newIssue(t, rig.project(t, "LNW"), "").Key
			legacy := "https://example.com/legacy/SIDEAAA-" + loneCRShortID()
			wantStatus(t, "an ordinary link", dispatchRequest(t, rig.handler, http.MethodPatch, prefix+"/issues/"+key,
				map[string]any{"external_links": []map[string]string{{"url": legacy}}}, "alice"), http.StatusOK)
			seedExec(t, rig.database, "a legacy link stored with a CR after it", `update issue_external_links set url = url || chr(13) where issue_key = $1`, key)
			requireLoneCRWholeSetRefused(t, rig, prefix+" external_links",
				loneCRJSONRequest(t, http.MethodPatch, prefix+"/issues/"+key, map[string]any{"external_links": []map[string]string{
					{"url": legacy + "\r"}, {"url": "https://example.com/new/SIDE-" + loneCRShortID()},
				}}, "alice", "", ""),
				"INVALID_URL", []string{"external_links", "url"}, legacy+"\r", true)
		})
	}
}

func loneCRUploadCase(version int, target, transport, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	field := "name"
	switch transport {
	case "multipart-form":
		field = "form:name"
	case "multipart-query":
		field = "?name"
	}
	row := loneCRFieldCase{
		name: "POST " + prefix + "/" + target + "/{owner}/artifacts " + field, entryID: entry,
		fieldTerms: []string{"name"}, code: "INVALID_ARTIFACT", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("INVALID_ARTIFACT"),
		base: "SIDEAAA-NOTES",
	}
	if target == "agents" && transport == "json" {
		row.entryID, row.refuses = "", nil
		row.compat = map[string]loneCRCompatAnswer{loneCRFormOnly: {status: http.StatusBadRequest, code: "INVALID_ARTIFACT"}}
		for _, form := range []string{loneCRFormInterior, loneCRFormLeading, loneCRFormTrailing, loneCRFormOrdinary, loneCRFormLF, loneCRFormCRLF} {
			row.compat[form] = loneCRCompatAnswer{status: http.StatusBadRequest, code: "ARTIFACT_INPUT"}
		}
	}
	row.arrange = func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
		owner, column := "", ""
		switch target {
		case "issues":
			owner, column = rig.newIssue(t, rig.project(t, "UPI"), "").Key, "issue_key"
		case "projects":
			owner, column = rig.nextProject(t, "UPP"), "project_key"
		default:
			owner, column = uuid.NewString(), "session_id"
		}
		path := prefix + "/" + target + "/" + owner + "/artifacts"
		content := []byte("payload " + uuid.NewString())
		var request *http.Request
		switch transport {
		case "json":
			request = loneCRJSONRequest(t, http.MethodPost, path, map[string]any{"name": sent, "content": "# Notes " + uuid.NewString() + "\n"}, "alice", "", "")
		default:
			fields := map[string]string{"name": sent}
			if transport == "multipart-query" {
				fields = map[string]string{}
				path += "?" + url.Values{"name": {sent}}.Encode()
			}
			body, bodyType, err := apitest.MultipartUpload(fields, "notes.bin", "application/octet-stream", content)
			if err != nil {
				t.Fatal(err)
			}
			request = httptest.NewRequest(http.MethodPost, path, body)
			request.Header.Set("Content-Type", bodyType)
			request.Header.Set("X-Dispatch-User", "alice")
		}
		return loneCRFieldAttempt{
			request: request,
			check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
				if countRows(t, rig.database, `select count(*) from artifacts where `+column+` = $1 and name = $2`, owner, strings.TrimSpace(sent)) != 1 {
					t.Errorf("the upload did not store the existing trim of the sent name (digest %s)", loneCRValueDigest(sent))
				}
				if transport != "json" {
					assertLoneCRProbeChanged(t, "the upload", "files", before, after)
				}
			},
		}
	}
	return row
}

func loneCRRenameCase(version int, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "PATCH " + prefix + "/artifacts/{id} name", entryID: entry,
		fieldTerms: []string{"name"}, code: "INVALID_ARTIFACT", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("INVALID_ARTIFACT"),
		base: "SIDEAAA-TITLE",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "REN"), "").Key
			document := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "plain-"+loneCRShortID()+".md", "# Plain\n").Artifact
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, prefix+"/artifacts/"+document.ID, map[string]any{"name": sent}, "alice", "", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					if got := storedText(t, rig.database, "the name", `select name from artifacts where id = $1::uuid`, document.ID); got != strings.TrimSpace(sent) {
						t.Errorf("the rename did not store the existing trim of the sent name (digest %s)", loneCRValueDigest(sent))
					}
					if countRows(t, rig.database, `select count(*) from events where type = 'artifact.renamed' and payload->'artifact'->>'id' = $1`, document.ID) != 1 {
						t.Error("the rename appended no artifact.renamed event")
					}
				},
			}
		},
	}
}

func loneCRGroupPath(version int) string {
	if version == 1 {
		return "/api/v1/delivery/session-groups"
	}
	return "/api/v2/session-groups"
}

func loneCRCreateGroup(t *testing.T, rig *loneCRFieldRig, version int, members ...string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, loneCRGroupPath(version), map[string]any{"name": "Crew " + uuid.NewString(), "sessions": members}, "alice")
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, wantStatus(t, "create a group", response, http.StatusCreated)).ID
}

func loneCRGroupCase(version int, method, field, entry string) loneCRFieldCase {
	path := loneCRGroupPath(version)
	pattern := path
	if method == http.MethodPatch {
		pattern += "/{id}"
	}
	terms := strings.TrimSuffix(field, "[]")
	row := loneCRFieldCase{
		name: method + " " + pattern + " " + field, entryID: entry,
		fieldTerms: []string{terms}, code: "SESSION_GROUP_INPUT", keyed: true,
		refuses: loneCRThreeRefused, compat: loneCROnlyCompat("SESSION_GROUP_INPUT"),
	}
	if method == http.MethodPost {
		row.ordinaryStatus = http.StatusCreated
	}
	row.arrange = func(t *testing.T, rig *loneCRFieldRig, form, _ string) loneCRFieldAttempt {
		sent := loneCRSpell("SIDEAAA-"+loneCRShortID(), form)
		stored := strings.TrimSpace(sent)
		var request *http.Request
		groupID := ""
		switch {
		case method == http.MethodPost && field == "name":
			request = loneCRJSONRequest(t, method, path, map[string]any{"name": sent, "sessions": []string{"member-" + uuid.NewString()}}, "alice", "", "")
		case method == http.MethodPost:
			request = loneCRJSONRequest(t, method, path, map[string]any{"name": "Crew " + uuid.NewString(), "sessions": []string{sent}}, "alice", "", "")
		default:
			placeholder := "member-" + uuid.NewString()
			groupID = loneCRCreateGroup(t, rig, version, placeholder, "kept-"+uuid.NewString())
			if field == "remove[]" && stored != "" {
				seedExec(t, rig.database, "the member a remove names", `update delivery_session_group_members set session_id = $2 where session_id = $1`, placeholder, stored)
			}
			var value any = sent
			if field != "name" {
				value = []string{sent}
			}
			request = loneCRJSONRequest(t, method, path+"/"+groupID, map[string]any{strings.TrimSuffix(field, "[]"): value}, "alice", "", "")
		}
		return loneCRFieldAttempt{
			sent:    sent,
			request: request,
			check: func(t *testing.T, response *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
				id := groupID
				if id == "" {
					id = decodeBody[struct {
						ID string `json:"id"`
					}](t, response).ID
				}
				switch field {
				case "name":
					if got := storedText(t, rig.database, "the group name", `select name from delivery_session_groups where id = $1::uuid`, id); got != stored {
						t.Errorf("the group name is not the existing trim of the sent name (digest %s)", loneCRValueDigest(sent))
					}
				case "remove[]":
					if countRows(t, rig.database, `select count(*) from delivery_session_group_members where group_id = $1::uuid and session_id = $2`, id, stored) != 0 {
						t.Errorf("the remove left the member (digest %s)", loneCRValueDigest(sent))
					}
				default:
					if countRows(t, rig.database, `select count(*) from delivery_session_group_members where group_id = $1::uuid and session_id = $2`, id, stored) != 1 {
						t.Errorf("the group holds no member under the existing trim of the sent id (digest %s)", loneCRValueDigest(sent))
					}
				}
			},
		}
	}
	return row
}

func loneCRDeployCase(version int, field, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "POST " + prefix + "/deploys " + field, entryID: entry,
		fieldTerms: []string{field}, code: "DEPLOY_INPUT", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRAllFourRefused,
		base:    "SIDEAAA-RESOURCE",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			program := "lone-cr-" + loneCRShortID()
			body := map[string]any{"repo": "acme/lonecr", "program": program, "commit": afterMergeC1, "url": "https://deploys.example/run", "config_fingerprint": "configuration"}
			body[field] = sent
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, prefix+"/deploys", body, "alice", "", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					if got := storedText(t, rig.database, field, `select `+field+` from deploys where repo = 'acme/lonecr' and program = $1`, program); got != sent {
						t.Errorf("the deploy's %s is not stored as sent (digest %s)", field, loneCRValueDigest(sent))
					}
					assertLoneCRProbeChanged(t, "the deploy", "github", before, after)
				},
			}
		},
	}
}

var loneCRSettingsTexts = map[string]string{
	"deploy_workflow_path": "deploy.yaml", "pr_checks_workflow_path": "checks.yaml", "production_apply_step_name": "apply step",
	"staging_e2e_job_name": "e2e job", "staging_apply_job_name": "staging apply", "pr_checks_rollup_job_name": "rollup job",
}

var loneCRSettingsLists = map[string]string{"production_job_names": "release job", "population_authors": "author", "excluded_repos": "acme/old"}

func loneCRSettingsBody() map[string]any {
	body := map[string]any{"deploy_repo": "acme/widgets"}
	for key, text := range loneCRSettingsTexts {
		body[key] = text
	}
	for key, text := range loneCRSettingsLists {
		body[key] = []string{text}
	}
	return body
}

func loneCRSettingsCase(version int, field, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	_, list := loneCRSettingsLists[field]
	name := field
	if list {
		name += "[]"
	}
	row := loneCRFieldCase{
		name: "PUT " + prefix + "/settings/delivery " + name, entryID: entry,
		fieldTerms: []string{field}, code: "DELIVERY_SETTINGS_INPUT",
		refuses: loneCRAllFourRefused,
		base:    "SIDEAAA-SETTING",
	}
	switch field {
	case "deploy_workflow_path", "pr_checks_workflow_path", "production_job_names":
		row.refuses, row.compat = loneCRThreeRefused, loneCROnlyCompat("DELIVERY_SETTINGS_INPUT")
	}
	row.arrange = func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
		body := loneCRSettingsBody()
		if list {
			body[field] = []string{sent}
		} else {
			body[field] = sent
		}
		want := sent
		if field == "production_job_names" || strings.HasSuffix(field, "_name") {
			want = strings.TrimSpace(sent)
		}
		return loneCRFieldAttempt{
			request: loneCRJSONRequest(t, http.MethodPut, prefix+"/settings/delivery", body, "alice", "", ""),
			check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
				if got := storedText(t, rig.database, field, `select coalesce(array_to_string(array[`+field+`]::text[], '|'), '') from delivery_settings`); got != want {
					t.Errorf("delivery_settings.%s does not hold the field's existing policy for the sent value (digest %s)", field, loneCRValueDigest(sent))
				}
				assertLoneCRProbeChanged(t, "the settings write", "github", before, after)
			},
		}
	}
	return row
}

// loneCRNewIssueSettingsCase sends the new-issue settings with field holding the value, under
// alice's sign-in, and the other field empty. The stored setting is the value trimmed.
func loneCRNewIssueSettingsCase(version int, field string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	row := loneCRFieldCase{
		name: "PUT " + prefix + "/settings/new-issue " + field, entryID: fmt.Sprintf("r22-put-api-v%d-settings-new-issue-%s", version, field),
		fieldTerms: []string{field}, code: "INVALID_BODY", keyed: version == 2,
		refuses: loneCRAllFourRefused, base: "SIDEAAA-NEWISSUE",
	}
	if field == "session" {
		// An interior CR, LF or CRLF leaves no session id, which the route refuses as it always
		// has.
		invalid := loneCRCompatAnswer{status: http.StatusBadRequest, code: "INVALID_BODY"}
		row.refuses = []string{loneCRFormLeading, loneCRFormTrailing, loneCRFormOnly}
		row.compat = map[string]loneCRCompatAnswer{loneCRFormInterior: invalid, loneCRFormLF: invalid, loneCRFormCRLF: invalid}
	}
	row.arrange = func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
		body := map[string]any{"label": "", "session": ""}
		body[field] = sent
		return loneCRFieldAttempt{
			request: loneCRJSONRequest(t, http.MethodPut, prefix+"/settings/new-issue", body, "alice", "", ""),
			check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
				if got := storedText(t, rig.database, field, `select coalesce((select `+field+` from new_issue_settings where singleton), '')`); got != strings.TrimSpace(sent) {
					t.Errorf("new_issue_settings.%s does not hold the value trimmed (digest %s)", field, loneCRValueDigest(sent))
				}
			},
		}
	}
	return row
}

func loneCRBroadcastCase(version int, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "POST " + prefix + "/broadcasts session_ids[]", entryID: entry,
		fieldTerms: []string{"session_ids"}, code: "BROADCAST_INPUT", keyed: true, ordinaryStatus: http.StatusCreated,
		refuses: loneCRAllFourRefused,
		// The session-route grammar check refuses an id that keeps a line feed inside after the trim.
		compat: map[string]loneCRCompatAnswer{
			loneCRFormLF:   {status: http.StatusBadRequest, code: "BROADCAST_INPUT"},
			loneCRFormCRLF: {status: http.StatusBadRequest, code: "BROADCAST_INPUT"},
		},
		base: "SIDEAAA-GONE",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			request := loneCRJSONRequest(t, http.MethodPost, prefix+"/broadcasts", map[string]any{
				"body": "Ship it " + uuid.NewString(), "delivery": "btw", "session_ids": []string{"s1", sent},
			}, "alice", "", uuid.NewString())
			return loneCRFieldAttempt{
				request: request,
				check: func(t *testing.T, response *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					id := decodeBody[broadcastResponse](t, response).ID
					awaitBroadcastDeliveries(t, rig.handler, id)
					key := request.Header.Get("Idempotency-Key")
					if got := storedText(t, rig.database, "the recovery point", `select recovery->'excluded'->0->>'session_id' from request_keys where idempotency_key = $1`, key); got != strings.TrimSpace(sent) {
						t.Errorf("the recovery point does not hold the existing trim of the excluded id (digest %s)", loneCRValueDigest(sent))
					}
					assertLoneCRProbeChanged(t, "the broadcast", "listener", before, after)
				},
			}
		},
	}
}

var loneCRDocumentDeliveryFieldCases = []loneCRFieldCase{
	loneCRUploadCase(1, "issues", "json", "r09-post-api-v1-issues-key-artifacts-name-json"),
	loneCRUploadCase(1, "issues", "multipart-form", "r09-post-api-v1-issues-key-artifacts-form-name-multipart-form"),
	loneCRUploadCase(1, "issues", "multipart-query", "r09-post-api-v1-issues-key-artifacts-q-name-multipart-query"),
	loneCRUploadCase(1, "projects", "json", "r09-post-api-v1-projects-key-artifacts-name-json"),
	loneCRUploadCase(1, "projects", "multipart-form", "r09-post-api-v1-projects-key-artifacts-form-name-multipart-form"),
	loneCRUploadCase(1, "projects", "multipart-query", "r09-post-api-v1-projects-key-artifacts-q-name-multipart-query"),
	loneCRUploadCase(1, "agents", "json", ""),
	loneCRUploadCase(1, "agents", "multipart-form", "r09-post-api-v1-agents-session-id-artifacts-form-name-multipart-form"),
	loneCRUploadCase(1, "agents", "multipart-query", "r09-post-api-v1-agents-session-id-artifacts-q-name-multipart-query"),
	loneCRUploadCase(2, "issues", "json", "r09-post-api-v2-issues-key-artifacts-name-json"),
	loneCRUploadCase(2, "issues", "multipart-form", "r09-post-api-v2-issues-key-artifacts-form-name-multipart-form"),
	loneCRUploadCase(2, "projects", "json", "r09-post-api-v2-projects-key-artifacts-name-json"),
	loneCRUploadCase(2, "projects", "multipart-form", "r09-post-api-v2-projects-key-artifacts-form-name-multipart-form"),
	loneCRUploadCase(2, "agents", "json", ""),
	loneCRUploadCase(2, "agents", "multipart-form", "r09-post-api-v2-agents-session-id-artifacts-form-name-multipart-form"),
	loneCRRenameCase(1, "r10-patch-api-v1-artifacts-id-name"),
	loneCRRenameCase(2, "r10-patch-api-v2-artifacts-id-name"),
	loneCRGroupCase(1, http.MethodPost, "name", "r11-post-api-v1-delivery-session-groups-name"),
	loneCRGroupCase(1, http.MethodPatch, "name", "r11-patch-api-v1-delivery-session-groups-id-name"),
	loneCRGroupCase(2, http.MethodPost, "name", "r11-post-api-v2-session-groups-name"),
	loneCRGroupCase(2, http.MethodPatch, "name", "r11-patch-api-v2-session-groups-id-name"),
	loneCRGroupCase(1, http.MethodPost, "sessions[]", "r12-post-api-v1-delivery-session-groups-sessions"),
	loneCRGroupCase(1, http.MethodPatch, "add[]", "r12-patch-api-v1-delivery-session-groups-id-add"),
	loneCRGroupCase(1, http.MethodPatch, "remove[]", "r12-patch-api-v1-delivery-session-groups-id-remove"),
	loneCRGroupCase(2, http.MethodPost, "sessions[]", "r12-post-api-v2-session-groups-sessions"),
	loneCRGroupCase(2, http.MethodPatch, "add[]", "r12-patch-api-v2-session-groups-id-add"),
	loneCRGroupCase(2, http.MethodPatch, "remove[]", "r12-patch-api-v2-session-groups-id-remove"),
	loneCRDeployCase(1, "url", "r13-post-api-v1-deploys-url"),
	loneCRDeployCase(1, "config_fingerprint", "r13-post-api-v1-deploys-config-fingerprint"),
	loneCRDeployCase(2, "url", "r13-post-api-v2-deploys-url"),
	loneCRDeployCase(2, "config_fingerprint", "r13-post-api-v2-deploys-config-fingerprint"),
	loneCRSettingsCase(1, "deploy_workflow_path", "r14-put-api-v1-settings-delivery-deploy-workflow-path"),
	loneCRSettingsCase(1, "pr_checks_workflow_path", "r14-put-api-v1-settings-delivery-pr-checks-workflow-path"),
	loneCRSettingsCase(1, "production_apply_step_name", "r14-put-api-v1-settings-delivery-production-apply-step-name"),
	loneCRSettingsCase(1, "staging_e2e_job_name", "r14-put-api-v1-settings-delivery-staging-e2e-job-name"),
	loneCRSettingsCase(1, "staging_apply_job_name", "r14-put-api-v1-settings-delivery-staging-apply-job-name"),
	loneCRSettingsCase(1, "pr_checks_rollup_job_name", "r14-put-api-v1-settings-delivery-pr-checks-rollup-job-name"),
	loneCRSettingsCase(1, "production_job_names", "r14-put-api-v1-settings-delivery-production-job-names"),
	loneCRSettingsCase(1, "population_authors", "r14-put-api-v1-settings-delivery-population-authors"),
	loneCRSettingsCase(1, "excluded_repos", "r14-put-api-v1-settings-delivery-excluded-repos"),
	loneCRSettingsCase(2, "deploy_workflow_path", "r14-put-api-v2-settings-delivery-deploy-workflow-path"),
	loneCRSettingsCase(2, "pr_checks_workflow_path", "r14-put-api-v2-settings-delivery-pr-checks-workflow-path"),
	loneCRSettingsCase(2, "production_apply_step_name", "r14-put-api-v2-settings-delivery-production-apply-step-name"),
	loneCRSettingsCase(2, "staging_e2e_job_name", "r14-put-api-v2-settings-delivery-staging-e2e-job-name"),
	loneCRSettingsCase(2, "staging_apply_job_name", "r14-put-api-v2-settings-delivery-staging-apply-job-name"),
	loneCRSettingsCase(2, "pr_checks_rollup_job_name", "r14-put-api-v2-settings-delivery-pr-checks-rollup-job-name"),
	loneCRSettingsCase(2, "production_job_names", "r14-put-api-v2-settings-delivery-production-job-names"),
	loneCRSettingsCase(2, "population_authors", "r14-put-api-v2-settings-delivery-population-authors"),
	loneCRSettingsCase(2, "excluded_repos", "r14-put-api-v2-settings-delivery-excluded-repos"),
	loneCRBroadcastCase(1, "r15-post-api-v1-broadcasts-session-ids"),
	loneCRBroadcastCase(2, "r15-post-api-v2-broadcasts-session-ids"),
	loneCRNewIssueSettingsCase(1, "label"),
	loneCRNewIssueSettingsCase(1, "session"),
	loneCRNewIssueSettingsCase(2, "label"),
	loneCRNewIssueSettingsCase(2, "session"),
	{
		name: "PUT /api/v1/me/issues/{key}/state dismissed[]", entryID: "r16-put-api-v1-me-issues-key-state-dismissed",
		fieldTerms: []string{"dismissed"}, code: "INVALID_STATE", refuses: loneCRAllFourRefused, base: "SIDEAAA-MARKER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "DIS"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{"dismissed": []string{sent}}, "alice", "", ""),
				check:   loneCRMarkerStored(rig, key, sent),
			}
		},
	},
	{
		name: "PATCH /api/v2/me/marks/{kind}/{id} pinned_items[] kind:issue", entryID: "r17-patch-api-v2-me-marks-kind-id-pinned-items-kind-issue",
		fieldTerms: []string{"pinned_items"}, code: "INVALID_STATE", keyed: true, refuses: loneCRAllFourRefused, base: "SIDEAAA-MARKER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "PIN"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, "/api/v2/me/marks/issue/"+key, map[string]any{"pinned_items": []string{sent}}, "alice", "", ""),
				check:   loneCRMarkerStored(rig, key, sent),
			}
		},
	},
	{
		name: "PATCH /api/v2/me/marks items[].pinned_items[] items:issue", entryID: "r17-patch-api-v2-me-marks-items-pinned-items-items-issue",
		fieldTerms: []string{"pinned_items"}, code: "INVALID_STATE", keyed: true, refuses: loneCRAllFourRefused, base: "SIDEAAA-MARKER",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			key := rig.newIssue(t, rig.project(t, "PIN"), "").Key
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
					{"kind": "issue", "id": key, "pinned_items": []string{sent}},
				}}, "alice", "", ""),
				check: loneCRMarkerStored(rig, key, sent),
			}
		},
	},
}

func loneCRMarkerStored(rig *loneCRFieldRig, key, sent string) func(t *testing.T, response *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
	return func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
		if got := storedText(t, rig.database, "the marker", `select dismissed->>0 from user_issue_state where issue_key = $1 and login = 'alice'`, key); got != sent {
			t.Errorf("the marker is not stored as sent (digest %s)", loneCRValueDigest(sent))
		}
		project, _, _ := strings.Cut(key, "-")
		if got := storedText(t, rig.database, "the event's marker", `select payload->'state'->'dismissed'->>0 from events where type = 'user_state.updated' and project_key = $1 order by id desc limit 1`, project); got != sent {
			t.Errorf("user_state.updated does not carry the marker as sent (digest %s)", loneCRValueDigest(sent))
		}
	}
}

// Uploads, renames, session groups, deploys, delivery settings, broadcasts and dismissed and
// pinned markers refuse a lone CR before any row, blob, listener call or GitHub read. A whole set
// that repeats a legacy member is refused and applies none of its valid change.
func TestDocumentAndDeliveryIdentifierWritesRefuseALoneCR(t *testing.T) {
	t.Parallel()
	live := true
	sends := []map[string]any{}
	listener := &loneCRHTTPProbe{}
	listenerServer := httptest.NewServer(listener.wrap(sessionListenerHandler(t, &live, &sends)))
	testcleanup.Add(t, listenerServer.Close)
	github := &loneCRHTTPProbe{}
	fake := &fakeGitHubApp{
		installations: map[string]string{"acme/widgets": "read", "acme/lonecr": "read"},
		repos:         map[string]*fakeArchitectureRepo{"acme/lonecr": {commit: afterMergeC1}},
	}
	options := loneCRGitHubOptions(t, fake, github)
	fileStore := newLoneCRRecordingFileStore()
	options.envoyURL, options.files = listenerServer.URL, fileStore
	rig := newLoneCRFieldRig(t, options,
		loneCRFieldProbe{name: "files", read: func(*testing.T) string { return fileStore.snapshot() }},
		loneCRFieldProbe{name: "github", read: func(*testing.T) string { return github.snapshot() }},
		loneCRFieldProbe{name: "listener", read: func(*testing.T) string { return listener.snapshot() }},
	)
	runLoneCRFieldCases(t, rig, loneCRDocumentDeliveryFieldCases)

	legacyMember := "SIDEAAA\rLEGACY-" + loneCRShortID()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("/api/v%d whole set: add a member and remove a legacy one", version), func(t *testing.T) {
			member := legacyMember + fmt.Sprint(version)
			placeholder := "member-" + uuid.NewString()
			id := loneCRCreateGroup(t, rig, version, placeholder)
			seedExec(t, rig.database, "a legacy member", `update delivery_session_group_members set session_id = $2 where session_id = $1`, placeholder, member)
			requireLoneCRWholeSetRefused(t, rig, "group remove",
				loneCRJSONRequest(t, http.MethodPatch, loneCRGroupPath(version)+"/"+id, map[string]any{"add": []string{"SIDE-NEW-" + loneCRShortID()}, "remove": []string{member}}, "alice", "", ""),
				"SESSION_GROUP_INPUT", []string{"remove"}, member, true)
		})
		t.Run(fmt.Sprintf("/api/v%d whole set: settings with a legacy author", version), func(t *testing.T) {
			wantStatus(t, "ordinary settings", dispatchRequest(t, rig.handler, http.MethodPut, fmt.Sprintf("/api/v%d/settings/delivery", version), loneCRSettingsBody(), "alice"), http.StatusOK)
			legacy := "SIDEAAA\rAUTHOR"
			seedExec(t, rig.database, "a legacy author", `update delivery_settings set population_authors = array[$1::text]`, legacy)
			body := loneCRSettingsBody()
			body["deploy_workflow_path"] = "changed-" + loneCRShortID() + ".yaml"
			body["population_authors"] = []string{legacy}
			requireLoneCRWholeSetRefused(t, rig, "settings",
				loneCRJSONRequest(t, http.MethodPut, fmt.Sprintf("/api/v%d/settings/delivery", version), body, "alice", "", ""),
				"DELIVERY_SETTINGS_INPUT", []string{"population_authors"}, legacy, false)
		})
	}
	t.Run("whole set: dismissed with a legacy marker", func(t *testing.T) {
		key := rig.newIssue(t, rig.project(t, "DIS"), "").Key
		wantStatus(t, "an ordinary marker", dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{"dismissed": []string{"SIDE-KEPT"}}, "alice"), http.StatusOK)
		legacy := "SIDEAAA\rMARKER"
		seedExec(t, rig.database, "a legacy marker", `update user_issue_state set dismissed = jsonb_build_array($2::text) where issue_key = $1`, key, legacy)
		requireLoneCRWholeSetRefused(t, rig, "dismissed",
			loneCRJSONRequest(t, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{"dismissed": []string{legacy, "SIDE-NEW-MARKER"}}, "alice", "", ""),
			"INVALID_STATE", []string{"dismissed"}, legacy, false)
	})
	t.Run("whole set: pinned items with a legacy marker", func(t *testing.T) {
		key := rig.newIssue(t, rig.project(t, "PIN"), "").Key
		wantStatus(t, "an ordinary marker", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks/issue/"+key, map[string]any{"pinned_items": []string{"SIDE-KEPT"}}, "alice"), http.StatusOK)
		legacy := "SIDEAAA\rMARKER"
		seedExec(t, rig.database, "a legacy marker", `update user_issue_state set dismissed = jsonb_build_array($2::text) where issue_key = $1`, key, legacy)
		requireLoneCRWholeSetRefused(t, rig, "pinned_items",
			loneCRJSONRequest(t, http.MethodPatch, "/api/v2/me/marks/issue/"+key, map[string]any{"pinned_items": []string{legacy, "SIDE-NEW-MARKER"}}, "alice", "", ""),
			"INVALID_STATE", []string{"pinned_items"}, legacy, true)
	})
	t.Run("whole set: a bulk marks write whose later item holds a lone CR", func(t *testing.T) {
		first := rig.newIssue(t, rig.project(t, "PIN"), "").Key
		second := rig.newIssue(t, rig.project(t, "PIN"), "").Key
		bad := "SIDEAAA\rMARKER"
		requireLoneCRWholeSetRefused(t, rig, "items",
			loneCRJSONRequest(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
				{"kind": "issue", "id": first, "pinned_items": []string{"SIDE-VALID-MARKER"}},
				{"kind": "issue", "id": second, "pinned_items": []string{bad}},
			}}, "alice", "", ""),
			"INVALID_STATE", []string{"pinned_items"}, bad, true)
	})
}

func loneCRInterruptCase(version int, entry string) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	return loneCRFieldCase{
		name: "POST " + prefix + "/agents/{session_id}/interrupts turn_id", entryID: entry,
		fieldTerms: []string{"turn_id"}, code: "INTERRUPT_INPUT", keyed: true, refuses: loneCRAllFourRefused,
		base: "SIDEAAA-TURN",
		arrange: func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
			message := sendWithdrawalMessage(t, rig.handler, "", interruptTestSession)
			setStopped(t, rig.stream, interruptTestSession, message.ID)
			return loneCRFieldAttempt{
				request: loneCRJSONRequest(t, http.MethodPost, prefix+interruptTestPath, agentInterruptInput{TurnID: sent}, "alice", "", ""),
				check: func(t *testing.T, _ *httptest.ResponseRecorder, before, after loneCRStateSnapshot) {
					if got := storedText(t, rig.database, "the withdrawal's turn", `select payload->>'turn_id' from events where type = 'message.withdrawn' and payload->>'message_id' = $1`, message.ID); got != sent {
						t.Errorf("message.withdrawn does not carry the turn as sent (digest %s)", loneCRValueDigest(sent))
					}
					assertLoneCRProbeChanged(t, "the interrupt", "stop requests", before, after)
					assertLoneCRProbeChanged(t, "the interrupt", "stop log", before, after)
				},
			}
		},
	}
}

func loneCRDesignGateCase(version int, entry string, keyed bool) loneCRFieldCase {
	method, pattern, field := http.MethodPut, "/api/v1/issues/{key}/design-gates", "gates[].artifact_id"
	if version == 2 {
		method, pattern, field = http.MethodPatch, "/api/v2/issues/{key}", "design_gates[].artifact_id"
	}
	return loneCRFieldCase{
		name: method + " " + pattern + " " + field, entryID: entry,
		fieldTerms: []string{"artifact_id"}, code: "INVALID_ISSUE", keyed: keyed, refuses: loneCRAllFourRefused,
		arrange: func(t *testing.T, rig *loneCRFieldRig, form, _ string) loneCRFieldAttempt {
			created := rig.newIssue(t, rig.project(t, "GAT"), "A spec\n")
			sent := loneCRSpell(created.PrimaryArtifactID, form)
			gates := []map[string]any{{"step": model.GatedStepSpec, "artifact_id": sent}}
			var request *http.Request
			if version == 1 {
				request = loneCRJSONRequest(t, method, "/api/v1/issues/"+created.Key+"/design-gates", map[string]any{"gates": gates, "actor": sessionActor()}, "", "agent-token", "")
			} else {
				request = loneCRJSONRequest(t, method, "/api/v2/issues/"+created.Key, map[string]any{"design_gates": gates}, "alice", "", "")
			}
			return loneCRFieldAttempt{
				sent:    sent,
				request: request,
				check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
					if got := storedText(t, rig.database, "the gate's document", `select artifact_id from design_gates where issue = $1 and step = $2`, created.Key, model.GatedStepSpec); got != sent {
						t.Errorf("design_gates.artifact_id is not stored as sent (digest %s)", loneCRValueDigest(sent))
					}
				},
			}
		},
	}
}

// loneCRControllerCase sends the lone-CR forms in field, the controller's session or, with
// session null, its status_session, which alone then names the controller.
func loneCRControllerCase(version int, field, entry string, daemon, keyed bool) loneCRFieldCase {
	prefix := fmt.Sprintf("/api/v%d", version)
	project := brokerTestProject
	if version == 2 {
		project = otherControllerProject
	}
	row := loneCRFieldCase{
		name: "PUT " + prefix + "/projects/{key}/controller " + field, entryID: entry,
		fieldTerms: []string{field}, code: "INVALID_PROJECT", keyed: keyed,
		refuses: []string{loneCRFormInterior},
		compat: map[string]loneCRCompatAnswer{
			loneCRFormLeading:  {status: http.StatusBadRequest, code: "INVALID_PROJECT"},
			loneCRFormTrailing: {status: http.StatusBadRequest, code: "INVALID_PROJECT"},
			loneCRFormOnly:     {status: http.StatusBadRequest, code: "INVALID_PROJECT"},
		},
		base: "ses_SIDEAAA_controller",
	}
	if !daemon {
		row.name += " (not the project's daemon)"
		row.entryID, row.refuses = "", nil
		for _, form := range []string{loneCRFormInterior, loneCRFormOrdinary, loneCRFormLF, loneCRFormCRLF} {
			row.compat[form] = loneCRCompatAnswer{status: http.StatusForbidden, code: "ROLE_HOLDER_FORBIDDEN"}
		}
	}
	row.arrange = func(t *testing.T, rig *loneCRFieldRig, _, sent string) loneCRFieldAttempt {
		token := "daemon-" + project
		if !daemon {
			token = "lone-cr-not-the-daemon-" + project
			rig.controller.saySession(token, project, "ses_not_the_daemon")
		}
		body := map[string]any{"session": sent, "revision": rig.nextRevision(project)}
		if field == "status_session" {
			body["session"], body["status_session"] = nil, sent
		}
		request := rig.caller.presenting(t, http.MethodPut, prefix+"/projects/"+project+"/controller", token, body)
		return loneCRFieldAttempt{
			request: request,
			check: func(t *testing.T, _ *httptest.ResponseRecorder, _, _ loneCRStateSnapshot) {
				if got := storedText(t, rig.database, "the controller", `select coalesce(`+field+`, '') || '|' || coalesce(published_`+field+`, '') from project_controllers where project_key = $1`, project); got != sent+"|"+sent {
					t.Errorf("the controller's %s is not stored as sent (digest %s)", field, loneCRValueDigest(sent))
				}
				if field != "session" {
					return
				}
				if got := storedText(t, rig.database, "the controller event", `select payload->>'session' from events where project_key = $1 and type = 'project.controller_changed' order by id desc limit 1`, project); got != sent {
					t.Errorf("project.controller_changed does not carry the session as sent (digest %s)", loneCRValueDigest(sent))
				}
			},
		}
	}
	return row
}

var loneCRSessionGateFieldCases = []loneCRFieldCase{
	loneCRInterruptCase(1, "r18-post-api-v1-agents-session-id-interrupts-turn-id"),
	loneCRInterruptCase(2, "r18-post-api-v2-agents-session-id-interrupts-turn-id"),
	loneCRDesignGateCase(1, "r19-put-api-v1-issues-key-design-gates-gates-artifact-id", false),
	loneCRDesignGateCase(2, "r19-patch-api-v2-issues-key-design-gates-artifact-id-plain", true),
	loneCRControllerCase(1, "session", "r20-put-api-v1-projects-key-controller-session-daemon", true, false),
	loneCRControllerCase(2, "session", "r20-put-api-v2-projects-key-controller-session-daemon", true, true),
	loneCRControllerCase(1, "session", "", false, false),
	loneCRControllerCase(2, "session", "", false, true),
	loneCRControllerCase(1, "status_session", "r20-put-api-v1-projects-key-controller-status-session-daemon", true, false),
	loneCRControllerCase(2, "status_session", "r20-put-api-v2-projects-key-controller-status-session-daemon", true, true),
	loneCRControllerCase(1, "status_session", "", false, false),
	loneCRControllerCase(2, "status_session", "", false, true),
}

// An interrupt's turn, a design gate's document and a project controller's session or status
// session refuse a lone CR before the relay, the stop request and its log line, and before any
// gate or controller row. A controller session the existing trim check refuses keeps its answer.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault) to read the stop log line.
func TestSessionAndGateIdentifierWritesRefuseALoneCR(t *testing.T) {
	stream := agentstream.NewMemory()
	listener := newQueueingListener(t, map[string]fakeSession{interruptTestSession: {title: "stop target", capabilities: []string{"steer"}}})
	rig := newLoneCRControllerFieldRig(t, testServerOptions{agentStream: stream, envoyURL: listener.url})
	rig.stream = stream
	rig.logs = captureLog(t)
	rig.probes = append(rig.probes,
		loneCRFieldProbe{name: "stop requests", read: func(*testing.T) string { return strings.Join(stream.Interrupts(interruptTestSession), "\n") }},
		loneCRFieldProbe{name: "stop log", read: func(*testing.T) string {
			return fmt.Sprint(strings.Count(rig.logs.String(), `msg="dispatch: agent stop"`))
		}},
	)
	runLoneCRFieldCases(t, rig, loneCRSessionGateFieldCases)
}
