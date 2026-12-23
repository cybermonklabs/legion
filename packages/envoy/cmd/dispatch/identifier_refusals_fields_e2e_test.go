//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func init() {
	for _, spec := range []struct {
		id      string
		method  string
		pattern string
	}{
		{"r03-put-api-v1-asks-id-followers-session-id-path-session-id", http.MethodPut, "/api/v1/asks/{id}/followers/{session_id}"},
		{"r03-delete-api-v1-asks-id-followers-session-id-path-session-id", http.MethodDelete, "/api/v1/asks/{id}/followers/{session_id}"},
		{"r03-put-api-v2-asks-id-followers-session-id-path-session-id", http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}"},
		{"r03-delete-api-v2-asks-id-followers-session-id-path-session-id", http.MethodDelete, "/api/v2/asks/{id}/followers/{session_id}"},
		{"r03-put-api-v1-comments-id-followers-session-id-path-session-id", http.MethodPut, "/api/v1/comments/{id}/followers/{session_id}"},
		{"r03-delete-api-v1-comments-id-followers-session-id-path-session-id", http.MethodDelete, "/api/v1/comments/{id}/followers/{session_id}"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: spec.method, Pattern: spec.pattern, Field: "path:session_id", Branch: "default"},
			fieldRowStandardForms,
			fieldRowBuildFollowerPath,
		)
	}

	for _, spec := range []struct {
		id     string
		method string
	}{
		{"r03-put-api-v2-asks-id-followers-session-id-path-session-id-blank", http.MethodPut},
		{"r03-delete-api-v2-asks-id-followers-session-id-path-session-id-blank", http.MethodDelete},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: spec.method, Pattern: "/api/v2/asks/{id}/followers/{session_id}", Field: "path:session_id", Branch: "blank"},
			[]string{"only", "ordinary", "lf", "crlf"},
			fieldRowBuildFollowerPath,
		)
	}

	// issue-labels-create-v1 is registered by the core reference builder.
	registerIdentifierWritingBuilder(
		"issue-labels-create-v2",
		identifierEntryKey{Method: http.MethodPost, Pattern: "/api/v2/issues", Field: "labels[]", Branch: "default"},
		fieldRowStandardForms,
		fieldRowBuildIssueLabelsCreateV2,
	)

	for _, spec := range []struct {
		id      string
		pattern string
		field   string
		branch  string
	}{
		{"r05-patch-api-v1-issues-key-labels", "/api/v1/issues/{key}", "labels[]", "default"},
		{"r05-patch-api-v1-issues-key-labels-add", "/api/v1/issues/{key}", "labels_add[]", "default"},
		{"r05-patch-api-v2-issues-key-labels-plain", "/api/v2/issues/{key}", "labels[]", "plain"},
		{"r05-patch-api-v2-issues-key-labels-add-plain", "/api/v2/issues/{key}", "labels_add[]", "plain"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPatch, Pattern: spec.pattern, Field: spec.field, Branch: spec.branch},
			fieldRowStandardForms,
			fieldRowBuildIssuePatchLabels,
		)
	}

	for _, spec := range []struct {
		id      string
		method  string
		pattern string
	}{
		{"r06-get-api-v1-issues-q-label", http.MethodGet, "/api/v1/issues"},
		{"r06-head-api-v1-issues-q-label", http.MethodHead, "/api/v1/issues"},
		{"r06-get-api-v2-issues-q-label", http.MethodGet, "/api/v2/issues"},
		{"r06-head-api-v2-issues-q-label", http.MethodHead, "/api/v2/issues"},
		{"r06-get-api-v2-projects-key-issues-q-label", http.MethodGet, "/api/v2/projects/{key}/issues"},
		{"r06-head-api-v2-projects-key-issues-q-label", http.MethodHead, "/api/v2/projects/{key}/issues"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: spec.method, Pattern: spec.pattern, Field: "?label", Branch: "default"},
			fieldRowReadForms,
			fieldRowBuildLabelFilterRead,
		)
	}

	for _, spec := range []struct {
		id      string
		pattern string
		branch  string
	}{
		{"r07-patch-api-v1-issues-key-external-links-url", "/api/v1/issues/{key}", "default"},
		{"r07-patch-api-v2-issues-key-external-links-url-plain", "/api/v2/issues/{key}", "plain"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPatch, Pattern: spec.pattern, Field: "external_links[].url", Branch: spec.branch},
			fieldRowStandardForms,
			fieldRowBuildExternalLinksURL,
		)
	}

	for _, spec := range []struct {
		id      string
		pattern string
	}{
		{"r08-put-api-v1-issues-key-steps-id-commit-set-fix-check-daemon", "/api/v1/issues/{key}/steps/{id}/commit-set"},
		{"r08-put-api-v2-issues-key-steps-id-commit-set-fix-check-daemon", "/api/v2/issues/{key}/steps/{id}/commit-set"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPut, Pattern: spec.pattern, Field: "fix_check", Branch: "daemon"},
			fieldRowStandardForms,
			fieldRowBuildStepFixCheck,
		)
	}

	for _, spec := range []struct {
		id      string
		pattern string
		field   string
		branch  string
	}{
		{"r09-post-api-v1-issues-key-artifacts-name-json", "/api/v1/issues/{key}/artifacts", "name", "json"},
		{"r09-post-api-v1-issues-key-artifacts-form-name-multipart-form", "/api/v1/issues/{key}/artifacts", "form:name", "multipart-form"},
		{"r09-post-api-v1-issues-key-artifacts-q-name-multipart-query", "/api/v1/issues/{key}/artifacts", "?name", "multipart-query"},
		{"r09-post-api-v2-issues-key-artifacts-name-json", "/api/v2/issues/{key}/artifacts", "name", "json"},
		{"r09-post-api-v2-issues-key-artifacts-form-name-multipart-form", "/api/v2/issues/{key}/artifacts", "form:name", "multipart-form"},
		{"r09-post-api-v1-projects-key-artifacts-name-json", "/api/v1/projects/{key}/artifacts", "name", "json"},
		{"r09-post-api-v1-projects-key-artifacts-form-name-multipart-form", "/api/v1/projects/{key}/artifacts", "form:name", "multipart-form"},
		{"r09-post-api-v1-projects-key-artifacts-q-name-multipart-query", "/api/v1/projects/{key}/artifacts", "?name", "multipart-query"},
		{"r09-post-api-v2-projects-key-artifacts-name-json", "/api/v2/projects/{key}/artifacts", "name", "json"},
		{"r09-post-api-v2-projects-key-artifacts-form-name-multipart-form", "/api/v2/projects/{key}/artifacts", "form:name", "multipart-form"},
		{"r09-post-api-v1-agents-session-id-artifacts-name-agent-json-document", "/api/v1/agents/{session_id}/artifacts", "name", "agent-json-document"},
		{"r09-post-api-v1-agents-session-id-artifacts-form-name-multipart-form", "/api/v1/agents/{session_id}/artifacts", "form:name", "multipart-form"},
		{"r09-post-api-v1-agents-session-id-artifacts-q-name-multipart-query", "/api/v1/agents/{session_id}/artifacts", "?name", "multipart-query"},
		{"r09-post-api-v2-agents-session-id-artifacts-name-agent-json-document", "/api/v2/agents/{session_id}/artifacts", "name", "agent-json-document"},
		{"r09-post-api-v2-agents-session-id-artifacts-form-name-multipart-form", "/api/v2/agents/{session_id}/artifacts", "form:name", "multipart-form"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPost, Pattern: spec.pattern, Field: spec.field, Branch: spec.branch},
			fieldRowStandardForms,
			fieldRowBuildArtifactUpload,
		)
	}

	for _, spec := range []struct {
		id      string
		pattern string
	}{
		{"r10-patch-api-v1-artifacts-id-name", "/api/v1/artifacts/{id}"},
		{"r10-patch-api-v2-artifacts-id-name", "/api/v2/artifacts/{id}"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPatch, Pattern: spec.pattern, Field: "name", Branch: "default"},
			fieldRowStandardForms,
			fieldRowBuildArtifactRename,
		)
	}
}

func fieldRowBuildFollowerPath(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	trimmed := strings.TrimSpace(sent)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row3 follower %s %s", entry.ID, form))

	isComment := strings.Contains(entry.Pattern, "/comments/")
	var targetID string
	var pathPrefix string
	var extraTables []string
	if isComment {
		targetID = fieldRowCreateComment(t, env.Stack, issueKey, "Thread root for follower test")
		pathPrefix = "/api/v1/comments/" + targetID + "/followers/"
		extraTables = []string{"comment_thread_follows"}
	} else {
		targetID = fieldRowCreateAsk(t, env.Stack, issueKey, "Follower ask question?")
		if entry.Version == 2 {
			pathPrefix = "/api/v2/asks/" + targetID + "/followers/"
		} else {
			pathPrefix = "/api/v1/asks/" + targetID + "/followers/"
		}
		extraTables = []string{"ask_followers"}
	}

	if entry.Method == http.MethodDelete && trimmed != "" {
		kind := "ask"
		if isComment {
			kind = "comment"
		}
		fieldRowSeedFollowerSQL(t, env.Stack, kind, targetID, trimmed)
	}

	req := identifierBuiltRequest{
		Method:               entry.Method,
		Path:                 pathPrefix + fieldRowPathEscape(sent),
		Credential:           credPersonCookie,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens("path:session_id", form, left, right),
		ExtraTables:          extraTables,
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: entry.Method + " " + entry.Pattern,
		ExpectedWarningField: "session_id",
		AfterComparison:      fieldRowBindDynamicResponse,
	}
	if entry.Version == 1 && !fieldRowV1AwaitsV2(entry.Method, entry.Pattern) &&
		slices.ContainsFunc(entry.Compat, func(c identifierInventoryCompat) bool { return c.Form == form }) {
		// A v1 refusal whose path value holds a lone CR answers the route's unfilled successor Link
		// (api/v1_successor.go successorWriter, unfilledFor) where B fills it with the value. A route
		// that awaits its /api/v2 route names no successor, so B and H both link GET /api/v2.
		req.R4Permissions = append(req.R4Permissions, identifierR4TransformPermission("header:Link", r4PermittedTransform{
			RuleID: "R4/unfilled-successor-link", Kind: r4TransformUnfilledSuccessorLink,
			Expected: `</api/v2>; rel="successor-version"; title="` + entry.Method + " " + strings.Replace(entry.Pattern, "/api/v1/", "/api/v2/", 1) + `"`,
		}))
	}

	if entry.Method == http.MethodPut && form != "only" && fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			if isComment {
				fieldRowAssertWarningRowExists(t, stack,
					`SELECT COUNT(*) FROM comment_thread_follows WHERE comment_id = $1::uuid AND session_id = $2 AND follows = true`,
					targetID, trimmed)
			} else {
				fieldRowAssertWarningRowExists(t, stack,
					`SELECT COUNT(*) FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2`,
					targetID, trimmed)
			}
		}
	}
	if entry.Method == http.MethodDelete && form != "only" && fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			if isComment {
				fieldRowAssertWarningRowExists(t, stack,
					`SELECT COUNT(*) FROM comment_thread_follows WHERE comment_id = $1::uuid AND session_id = $2 AND follows = false`,
					targetID, trimmed)
			} else {
				var n int
				if err := stack.Pool.QueryRow(context.Background(),
					`SELECT COUNT(*) FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2`,
					targetID, trimmed).Scan(&n); err != nil || n != 0 {
					t.Fatalf("W unfollow did not delete ask_followers row: count=%d err=%v", n, err)
				}
			}
		}
	}
	req.RecipientSeeds = fieldRowFollowerSeeds(entry, trimmed)
	return req
}

// fieldRowFollowerSeeds is the recipient seeds of a v2 ask follow or unfollow of trimmed, the path
// value as B trims it: a person's event, which notifies (events.Broker.Notify, events/broker.go:661-673
// at ccd91893), on an issue the case made with no route and no claim, whose author route names the
// session the write added or removed, and no other rule reaches anyone (addAuthorRoutes,
// outbox/publisher.go:1806-1901). Nil for a comment thread's follow and for v1.
func fieldRowFollowerSeeds(entry identifierInventoryEntry, trimmed string) *identifierRecipientSeeds {
	if entry.Version != 2 || strings.Contains(entry.Pattern, "/comments/") {
		return nil
	}
	kind := "ask.follower_added"
	if entry.Method == http.MethodDelete {
		kind = "ask.follower_removed"
	}
	return &identifierRecipientSeeds{
		Events:         []identifierSelectEvent{{Kind: kind, Notify: true, Owned: true, OnIssue: true}},
		Actor:          identifierSelectActor{Kind: "user", ID: idRefPersonEmail},
		AuthorSessions: []string{trimmed},
	}
}

// TestIdentifierFieldRowFollowerSeedsPredictBsRecipients holds fieldRowFollowerSeeds to the
// recipients B's write_recipients named for the r03 path-session-id unfollows in the final run at H
// 3d119549 (r03-on-1, DELETE /api/v2/asks/{id}/followers/{session_id}): the session the path names,
// as B trims it, routed. A v2 follow names the same session; a comment thread's follow and v1 get
// no seeds.
func TestIdentifierFieldRowFollowerSeedsPredictBsRecipients(t *testing.T) {
	t.Parallel()
	entry := func(method, pattern string, version int) identifierInventoryEntry {
		return identifierInventoryEntry{Method: method, Pattern: pattern, Version: version}
	}
	unfollow := entry(http.MethodDelete, "/api/v2/asks/{id}/followers/{session_id}", 2)
	for _, c := range []struct{ sent, routed string }{
		{"FL32AE1EL-clean-FR7C07F1R", "FL32AE1EL-clean-FR7C07F1R"},
		{"FL5871C0L\nFR2558D2R", "FL5871C0L\nFR2558D2R"},
		{"FLDA6486L\rFR8AA0B7R", "FLDA6486L\rFR8AA0B7R"},
		{"\rFLAE4820L-FR7DE832R", "FLAE4820L-FR7DE832R"},
		{"FL4889C4L-FR4EE1A9R\r", "FL4889C4L-FR4EE1A9R"},
	} {
		seeds := fieldRowFollowerSeeds(unfollow, strings.TrimSpace(c.sent))
		if seeds == nil {
			t.Fatalf("%q: a v2 unfollow gives no seeds", c.sent)
		}
		p, err := identifierSeededPrediction(*seeds)
		want := []expectedRecipientItem{{Kind: "session", ID: c.routed, State: "routed"}}
		if err != nil || !p.Known || fmt.Sprint(p.Items) != fmt.Sprint(want) || len(p.Events) != 1 || p.Events[0].Kind != "ask.follower_removed" {
			t.Errorf("%q: got %+v, %v; want one ask.follower_removed routed to %q", c.sent, p, err, c.routed)
		}
	}
	if seeds := fieldRowFollowerSeeds(entry(http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}", 2), "ses-f"); seeds == nil || seeds.Events[0].Kind != "ask.follower_added" {
		t.Errorf("a v2 follow must name ask.follower_added, got %+v", seeds)
	}
	for _, e := range []identifierInventoryEntry{
		entry(http.MethodDelete, "/api/v1/asks/{id}/followers/{session_id}", 1),
		entry(http.MethodDelete, "/api/v1/comments/{id}/followers/{session_id}", 1),
	} {
		if seeds := fieldRowFollowerSeeds(e, "ses-f"); seeds != nil {
			t.Errorf("%s %s must give no seeds, got %+v", e.Method, e.Pattern, seeds)
		}
	}
}

// fieldRowAwaitingV2 is the /api/v1 routes that name no Successor, since their /api/v2 route has
// not landed: v1-awaiting-v2-routes.txt at 298a7f84, a file main removed with its test
// (67919bf4c8). identifierParseV1Routes refuses a route file that names no Successor and is not
// here, so a route added or answered at /api/v2 later fails by name.
var fieldRowAwaitingV2 = map[string]bool{
	"GET /api/v1/artifacts/{id}/spec-form":                         true,
	"PUT /api/v1/asks/{id}/agreement":                              true,
	"DELETE /api/v1/comments/{id}/followers/{session_id}":          true,
	"PUT /api/v1/comments/{id}/followers/{session_id}":             true,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": true,
	"GET /api/v1/issues/{key}/constraints":                         true,
	"POST /api/v1/issues/{key}/constraints":                        true,
	"GET /api/v1/issues/{key}/handoffs/bodies":                     true,
	"POST /api/v1/issues/{key}/nodes/{id}/findings":                true,
	"POST /api/v1/issues/{key}/nodes/{id}/pointers":                true,
	"POST /api/v1/issues/{key}/nodes/{id}/settle":                  true,
	"POST /api/v1/issues/{key}/nodes/{id}/state":                   true,
	"GET /api/v1/issues/{key}/proposed":                            true,
	"POST /api/v1/issues/{key}/risks":                              true,
	"GET /api/v1/me/agreements":                                    true,
	"POST /api/v1/me/inbox/dismiss-by-type":                        true,
	"POST /api/v1/me/inbox/read-by-type":                           true,
	"GET /api/v1/me/reviews":                                       true,
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail":           true,
	"GET /api/v1/people":                                           true,
	"GET /api/v1/projects/{key}/results":                           true,
	"POST /api/v1/projects/{key}/results":                          true,
	"GET /api/v1/projects/{key}/spec-sources":                      true,
	"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}":    true,
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}":       true,
}

func fieldRowV1AwaitsV2(method, pattern string) bool {
	return fieldRowAwaitingV2[method+" "+pattern]
}

func fieldRowBuildIssueLabelsCreateV2(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	label := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, fmt.Sprintf("%s|%d", entry.ID, env.Seq), form, env.Seq)
	payload, err := json.Marshal(map[string]any{
		"project": project,
		"title":   fmt.Sprintf("Row4 label create v2 %s", form),
		"labels":  []string{label},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 "/api/v2/issues",
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens("labels[]", form, left, right),
		ExtraTables:          []string{"issues", "artifacts", "near_copy_checks"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "POST /api/v2/issues",
		ExpectedWarningField: "labels",
		AfterComparison:      fieldRowBindIssueAfterComparison,
	}
	if form != "only" && fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			var created struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(ans.body, &created); err != nil || created.Key == "" {
				t.Fatalf("W decode v2 issue: err=%v body=%s", err, string(ans.body))
			}
			var stored []string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT labels FROM issues WHERE key = $1`, created.Key).Scan(&stored); err != nil {
				t.Fatalf("W read labels for %s: %v", created.Key, err)
			}
			if !slices.Contains(stored, strings.TrimSpace(label)) {
				t.Fatalf("W did not store trimmed label on %s", created.Key)
			}
		}
	}
	return req
}

func fieldRowBuildIssuePatchLabels(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	label := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row5 patch %s %s", entry.Field, form))

	jsonField := "labels"
	if entry.Field == "labels_add[]" {
		jsonField = "labels_add"
	}
	path := fmt.Sprintf("/api/v%d/issues/%s", entry.Version, issueKey)
	payload, err := json.Marshal(map[string]any{
		jsonField: []string{label},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPatch,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens(entry.Field, form, left, right),
		ExtraTables:          []string{"issues"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "PATCH " + entry.Pattern,
		ExpectedWarningField: jsonField,
		AfterComparison:      fieldRowBindIssueAfterComparison,
	}
	if form != "only" && fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			var stored []string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT labels FROM issues WHERE key = $1`, issueKey).Scan(&stored); err != nil {
				t.Fatalf("W read patched labels for %s: %v", issueKey, err)
			}
			if !slices.Contains(stored, strings.TrimSpace(label)) {
				t.Fatalf("W did not store patched label on %s", issueKey)
			}
		}
	}
	return req
}

func fieldRowBuildLabelFilterRead(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	if form != "only" {
		issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row6 filter %s %s", entry.ID, form))
		if _, err := env.Stack.Pool.Exec(context.Background(),
			`UPDATE issues SET labels = ARRAY[$2::text] WHERE key = $1`, issueKey, strings.TrimSpace(sent)); err != nil {
			t.Fatalf("%s seed label on %s: %v", env.Stack.Role, issueKey, err)
		}
	}
	var path string
	switch entry.Pattern {
	case "/api/v2/projects/{key}/issues":
		path = "/api/v2/projects/" + project + "/issues?" + url.Values{"label": {sent}}.Encode()
	default:
		path = entry.Pattern + "?" + url.Values{"project": {project}, "label": {sent}}.Encode()
	}
	return identifierBuiltRequest{
		Method:               entry.Method,
		Path:                 path,
		Credential:           credPersonalPerson,
		SideTokens:           fieldRowSideTokens("?label", form, left, right),
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: entry.Method + " " + entry.Pattern,
		ExpectedWarningField: "label",
		AfterComparison:      fieldRowBindDynamicResponse,
	}
}

func fieldRowBuildExternalLinksURL(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sentURL := fieldRowURLFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row7 link %s", form))
	path := fmt.Sprintf("/api/v%d/issues/%s", entry.Version, issueKey)
	payload, err := json.Marshal(map[string]any{
		"external_links": []map[string]string{{"url": sentURL}},
		"actor":          map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPatch,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens("external_links[].url", form, left, right),
		ExtraTables:          []string{"issue_external_links", "issues"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "PATCH " + entry.Pattern,
		ExpectedWarningField: "external_links.url",
		AfterComparison:      fieldRowBindExternalLinksIssueAfterComparison,
	}
	if form == "leading" || form == "trailing" {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM issue_external_links WHERE issue_key = $1 AND url = $2`,
				issueKey, sentURL)
		}
	}
	return req
}

func fieldRowBuildStepFixCheck(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row8 step %s", form))
	stepID := fieldRowDeterministicUUID(entry.ID + "|" + form + "|" + issueKey)
	fieldRowPutStep(t, env.Stack, issueKey, stepID, project)

	path := fmt.Sprintf("/api/v%d/issues/%s/steps/%s/commit-set", entry.Version, issueKey, stepID)
	payload, err := json.Marshal(map[string]any{
		"actor":      map[string]string{"kind": "session", "id": "legion-daemon:" + project},
		"task":       "default",
		"step":       2,
		"kind":       "step",
		"role":       "implementer",
		"type":       "implementation",
		"generation": 1,
		"fix_check":  sent,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPut,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credSharedAgent,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens("fix_check", form, left, right),
		ExtraTables:          []string{"workflow_nodes", "workflow_tuples"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "PUT " + entry.Pattern,
		ExpectedWarningField: "fix_check",
		AfterComparison:      fieldRowBindDynamicResponse,
	}
	if fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM workflow_nodes WHERE id = $1 AND attributes->>'fix_check' = $2`,
				stepID, sent)
		}
	}
	return req
}

func fieldRowBuildArtifactUpload(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)

	var path string
	var column, owner string
	switch {
	case strings.Contains(entry.Pattern, "/issues/"):
		issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row9 issue upload %s %s", entry.Branch, form))
		path = fmt.Sprintf("/api/v%d/issues/%s/artifacts", entry.Version, issueKey)
		column, owner = "issue_key", issueKey
	case strings.Contains(entry.Pattern, "/projects/"):
		path = fmt.Sprintf("/api/v%d/projects/%s/artifacts", entry.Version, project)
		column, owner = "project_key", project
	case strings.Contains(entry.Pattern, "/agents/"):
		owner = fieldRowDeterministicUUID(entry.ID + "|" + form)
		path = fmt.Sprintf("/api/v%d/agents/%s/artifacts", entry.Version, owner)
		column = "session_id"
	default:
		t.Fatalf("unexpected row 9 pattern %q", entry.Pattern)
	}

	var body string
	headers := http.Header{}
	actorJSON := `{"kind":"session","id":"` + idRefSharedAgentSess + `"}`
	switch entry.Branch {
	case "json", "agent-json-document":
		raw, err := json.Marshal(map[string]any{
			"name":    sent,
			"content": "# Synthetic notes\n",
			"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		if err != nil {
			t.Fatal(err)
		}
		body = string(raw)
	case "multipart-form", "multipart-query":
		filename, mediaType, fileBytes := "notes.md", "text/markdown", []byte("# Synthetic notes\n")
		if column == "session_id" {
			filename, mediaType, fileBytes = "notes.bin", "application/octet-stream", []byte("synthetic binary payload")
		}
		parts := []fieldRowMPPart{
			{Field: "actor", Body: []byte(actorJSON)},
			{Field: "file", Filename: filename, ContentType: mediaType, Body: fileBytes},
		}
		if entry.Branch == "multipart-form" {
			parts = append([]fieldRowMPPart{{Field: "name", Body: []byte(sent)}}, parts...)
		} else {
			path += "?" + url.Values{"name": {sent}}.Encode()
		}
		mpBytes, ct := fieldRowBuildMultipart(t, parts)
		body = string(mpBytes)
		headers.Set("Content-Type", ct)
	default:
		t.Fatalf("unexpected row 9 branch %q", entry.Branch)
	}

	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 path,
		Body:                 body,
		Headers:              headers,
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens(entry.Field, form, left, right),
		ExtraTables:          []string{"artifacts", "artifact_versions", "artifact_version_counts", "artifact_version_forms"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "POST " + entry.Pattern,
		ExpectedWarningField: "name",
		AfterComparison:      fieldRowBindDynamicResponse,
	}

	if entry.Branch == "agent-json-document" {
		wantCode := "ARTIFACT_INPUT"
		if form == "only" {
			wantCode = "INVALID_ARTIFACT"
		}
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowRequireCode(t, ans, wantCode)
		}
		req.AfterComparison = func(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
			t.Helper()
			fieldRowRequireCode(t, leftAns, wantCode)
			fieldRowRequireCode(t, rightAns, wantCode)
			fieldRowBindDynamicResponse(t, built, leftStack, rightStack, leftAns, rightAns, binder)
		}
	} else if form != "only" && fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM artifacts WHERE `+column+` = $1 AND name = $2`,
				owner, strings.TrimSpace(sent))
		}
	}
	return req
}

func fieldRowBuildArtifactRename(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row10 rename %s", form))
	docID, _ := fieldRowUploadDocument(t, env.Stack, issueKey, "plain-source.md", "# Source\n")
	path := fmt.Sprintf("/api/v%d/artifacts/%s", entry.Version, docID)
	payload, err := json.Marshal(map[string]any{
		"name":  sent,
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	// artifact_rename checks blank trimmed name before warnOfALoneCR, so "only" ("\r") emits 0 warnings.
	expectWarn := fieldRowIsLoneCRForm(form) && form != "only"
	req := identifierBuiltRequest{
		Method:               http.MethodPatch,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens("name", form, left, right),
		ExtraTables:          []string{"artifacts", "artifact_versions"},
		ExpectWarning:        expectWarn,
		ExpectedWarningRoute: "PATCH " + entry.Pattern,
		ExpectedWarningField: "name",
		AfterComparison:      fieldRowBindDynamicResponse,
	}
	if expectWarn {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM artifacts WHERE id = $1::uuid AND name = $2`,
				docID, strings.TrimSpace(sent))
		}
	}
	return req
}
