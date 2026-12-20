//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type actRowMount struct {
	method, pattern string
	arms            []string
	personalOnly    bool
	approve         bool
}

func actRowSlug(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	}), "-")
}

func actRowID(method, pattern, field, branch string) string {
	return "r02-" + actRowSlug(method) + "-" + actRowSlug(pattern) + "-" + actRowSlug(strings.ReplaceAll(field, "?", "q-")) + "-" + actRowSlug(branch)
}

// actRowStepID is the random (version 4) uuid a case's acceptance run takes, the same on every side
// of one case.
func actRowStepID(entryID, form string, seq int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d|acceptance", entryID, form, seq)))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func init() {
	for _, v := range []string{"v1", "v2"} {
		p := "/api/" + v
		for _, mount := range []actRowMount{
			{http.MethodDelete, p + "/artifacts/{id}", nil, false, false},
			{http.MethodPatch, p + "/artifacts/{id}", nil, true, false},
			{http.MethodPost, p + "/artifacts/{id}/restores", nil, true, false},
			{http.MethodPatch, p + "/comments/{id}", nil, true, false},
			{http.MethodDelete, p + "/comments/{id}", nil, true, false},
			{http.MethodPatch, p + "/messages/{id}", nil, true, false},
			{http.MethodDelete, p + "/messages/{id}", nil, true, false},
			{http.MethodPost, p + "/me/agent-tokens", nil, true, true},
			{http.MethodPatch, p + "/me/agent-tokens/{id}", nil, true, true},
			{http.MethodDelete, p + "/me/agent-tokens/{id}", nil, false, true},
			{http.MethodPost, p + "/agents/{session_id}/interrupts", nil, false, false},
			{http.MethodPost, p + "/agents/{session_id}/messages", nil, false, false},
			{http.MethodPost, p + "/broadcasts", nil, false, false},
			{http.MethodPost, p + "/definitions", nil, false, false},
			{http.MethodPost, p + "/asks/{id}/rewrites", nil, false, false},
			{http.MethodDelete, p + "/issues/{key}/subscribers/{session_id}", []string{"?session|other-session", "actor.id|other-session"}, false, false},
			{http.MethodDelete, p + "/artifacts/{id}/subscribers/{session_id}", []string{"?session|other-session", "actor.id|other-session"}, false, false},
			{http.MethodPut, p + "/asks/{id}/followers/{session_id}", []string{"?session|other-session", "actor.id|other-session"}, false, false},
			{http.MethodDelete, p + "/asks/{id}/followers/{session_id}", []string{"?session|other-session", "actor.id|other-session"}, false, false},
			{http.MethodPost, p + "/artifacts/{id}/reviews", []string{"?session", "actor.id"}, false, true},
			{http.MethodPut, p + "/issues/{key}/steps/{id}", []string{"?session", "actor.id"}, false, false},
			{http.MethodPut, p + "/issues/{key}/steps/{id}/commit-set", []string{"?session", "actor.id"}, false, false},
		} {
			actRowRegisterMount(mount)
		}
	}
	for _, mount := range []actRowMount{
		{http.MethodPost, "/api/v1/artifacts/{id}/rebuild", nil, false, false},
		{http.MethodPost, "/api/v2/artifacts/{id}/rebuilds", nil, false, false},
		{http.MethodPost, "/api/v1/artifacts/{id}/versions/{number}/reviews", []string{"?session", "actor.id"}, false, true},
		{http.MethodPost, "/api/v1/artifacts/{id}/blocks/{block_id}/keep", nil, false, true},
		{http.MethodPut, "/api/v2/issues/{key}/decisions/{block_id}/state", []string{"?session|state:kept"}, false, true},
		{http.MethodPost, "/api/v1/agents/{session_id}/stream/_test/publish", nil, false, false},
		{http.MethodPost, "/api/v2/_test/agents/{session_id}/stream/publish", nil, false, false},
		{http.MethodPut, "/api/v1/comments/{id}/followers/{session_id}", []string{"?session|other-session", "actor.id|other-session"}, false, false},
		{http.MethodDelete, "/api/v1/comments/{id}/followers/{session_id}", []string{"?session|other-session", "actor.id|other-session"}, false, false},
		{http.MethodPatch, "/api/v1/asks/{id}", []string{"?session|reword", "actor.id|reword"}, false, false},
		{http.MethodPatch, "/api/v2/asks/{id}", []string{"?session|asked_of", "?session|reword", "actor.id|reword"}, false, false},
		{http.MethodPut, "/api/v1/asks/{id}/asked-of", nil, false, false},
		{http.MethodPost, "/api/v1/asks/{id}/answer", []string{"?session", "actor.id"}, false, false},
		{http.MethodPost, "/api/v1/asks/{id}/decline", []string{"?session", "actor.id"}, false, false},
		{http.MethodPut, "/api/v1/asks/{id}/agreement", nil, false, false},
		{http.MethodPut, "/api/v2/asks/{id}/state", []string{"?session|state:answered", "actor.id|state:answered", "?session|state:declined", "actor.id|state:declined", "actor.id|state:answered/unchanged", "actor.id|state:declined/unchanged"}, false, false},
		{http.MethodPost, "/api/v1/comments/{id}/accept", nil, true, false},
		{http.MethodPost, "/api/v1/comments/{id}/reject", nil, true, false},
		{http.MethodPost, "/api/v1/comments/{id}/reopen", nil, true, false},
		{http.MethodPut, "/api/v2/comments/{id}/body", nil, true, false},
		{http.MethodPut, "/api/v2/comments/{id}/state", []string{"?session|state:open", "?session|state:accepted", "?session|state:rejected"}, true, false},
		{http.MethodPut, "/api/v1/me/agents/{session_id}/state", nil, false, false},
		{http.MethodPut, "/api/v1/me/asks/{id}/snooze", nil, false, false},
		{http.MethodDelete, "/api/v1/me/asks/{id}/snooze", nil, false, false},
		{http.MethodPut, "/api/v1/me/documents/{id}/read", nil, false, false},
		{http.MethodPut, "/api/v1/me/issues/{key}/state", []string{"?session", "actor.id"}, false, false},
		{http.MethodPut, "/api/v1/me/threads/{id}/read", nil, false, false},
		{http.MethodPut, "/api/v1/projects/{key}/default-assignee", nil, false, false},
		{http.MethodDelete, "/api/v1/projects/{key}/proven-sessions", nil, false, false},
		{http.MethodDelete, "/api/v1/projects/{key}/spec-sources/{owner}/{repo}", nil, false, false},
		{http.MethodPatch, "/api/v2/projects/{key}", []string{"?session|default_assignee", "?session|proven_sessions"}, false, false},
		{http.MethodPost, "/api/v1/issues/{key}/nodes/{id}/state", []string{"?session|person-credential"}, false, false},
		{http.MethodPost, "/api/v1/issues/{key}/nodes/{id}/settle", []string{"?session|person-credential"}, false, false},
		{http.MethodPost, "/api/v1/me/inbox/read", nil, false, false},
		{http.MethodPost, "/api/v1/me/inbox/read-by-type", nil, false, false},
		{http.MethodPost, "/api/v1/me/inbox/dismiss", nil, false, false},
		{http.MethodPost, "/api/v1/me/inbox/dismiss-by-type", nil, false, false},
		{http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", []string{"?session|kind:issue", "?session|kind:agent", "?session|kind:document", "?session|kind:thread", "?session|kind:message", "?session|kind:ask", "actor.id|kind:issue"}, false, false},
		{http.MethodPatch, "/api/v2/me/marks", []string{"?session|items", "?session|filter", "items[].actor.id|items:issue"}, false, false},
		{http.MethodPost, "/api/v1/credential-requests/machine-lookup", nil, false, true},
		{http.MethodPost, "/api/v1/credential-requests/{id}/approve", nil, false, true},
		{http.MethodPost, "/api/v1/credential-requests/{id}/deny", nil, false, true},
		{http.MethodPost, "/api/v1/credential-requests/{id}/dismiss", nil, false, false},
		{http.MethodPost, "/api/v1/credential-grants/{id}/revoke", nil, false, true},
		{http.MethodPost, "/api/v1/machine-logins/{id}/revoke", nil, false, true},
		{http.MethodPost, "/api/v1/signins/{id}/revoke", nil, false, true},
		{http.MethodPost, "/api/v2/machine-login-lookups", nil, false, true},
		{http.MethodDelete, "/api/v2/credential-grants/{id}", nil, false, true},
		{http.MethodDelete, "/api/v2/machine-logins/{id}", nil, false, true},
		{http.MethodDelete, "/api/v2/me/signins/{id}", nil, false, true},
		{http.MethodPut, "/api/v2/credential-requests/{id}/state", []string{"?session|state:approved", "?session|state:denied", "?session|state:dismissed"}, false, false},
	} {
		actRowRegisterMount(mount)
	}
}

func actRowRegisterMount(m actRowMount) {
	arms := m.arms
	if len(arms) == 0 {
		arms = []string{"?session"}
	}
	credentials := []string{"person-token", "broker-own-session", "broker-other-session"}
	if m.personalOnly {
		credentials = credentials[:1]
	}
	for _, arm := range arms {
		field, prefix, _ := strings.Cut(arm, "|")
		for _, credential := range credentials {
			branch := credential
			if prefix != "" {
				branch = prefix + "/" + credential
			}
			forms := actRowFormsPerson
			if credential == "broker-own-session" {
				forms = actRowFormsBrokerOwn
			} else if credential == "broker-other-session" {
				forms = actRowFormsBrokerOth
			}
			if strings.Contains(prefix, "reword") {
				if credential == "person-token" && field == "actor.id" {
					forms = actRowFormsRewordActP
				} else if credential == "person-token" {
					forms = actRowFormsRewordQ
				} else if credential == "broker-own-session" && field == "actor.id" {
					forms = actRowFormsRewordActB
				}
			}
			if strings.Contains(prefix, "/unchanged") && credential == "broker-own-session" {
				forms = actRowFormsPerson
			}
			approve := m.approve || strings.Contains(m.pattern, "credential-requests") && (prefix == "state:approved" || prefix == "state:denied")
			actRowRegisterDefs([]actRowEntryDef{{
				ID: actRowID(m.method, m.pattern, field, branch), Method: m.method, Pattern: m.pattern,
				Field: field, Branch: branch, Forms: forms, NeedsApprove: approve,
			}}, actRowBuildWrite)
		}
	}
}

func actRowSetInput(entry identifierInventoryEntry, path string, body map[string]any, session string) identifierBuiltRequest {
	if body == nil {
		body = map[string]any{}
	}
	if entry.Field == "?session" {
		path = actRowAppendQueryParam(path, "session", session)
	} else {
		body["actor"] = map[string]string{"kind": "session", "id": session}
	}
	raw := ""
	if len(body) > 0 || entry.Method != http.MethodDelete {
		raw = actRowJSON(body)
	}
	return identifierBuiltRequest{Method: entry.Method, Path: path, Body: raw}
}

func actRowJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func actRowBuildWrite(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string, cred actRowCredKind, session string, tokens []identifierSideTokenPair) identifierBuiltRequest {
	t.Helper()
	pattern := entry.Pattern
	version := "/api/v1"
	if entry.Version == 2 {
		version = "/api/v2"
	}
	path := pattern
	body := map[string]any{}
	var headers http.Header
	switch {
	case strings.Contains(pattern, "credential-") || strings.Contains(pattern, "machine-login") || strings.Contains(pattern, "signins/"):
		path = strings.ReplaceAll(path, "{id}", "actrow-record")
		if strings.Contains(pattern, "machine-lookup") || strings.Contains(pattern, "machine-login-lookups") {
			body["code"] = "ACTROW"
		}
		if strings.HasPrefix(entry.Branch, "state:") {
			state, _, _ := strings.Cut(strings.TrimPrefix(entry.Branch, "state:"), "/")
			body["state"] = state
		}
	case strings.Contains(pattern, "/me/agent-tokens"):
		if strings.Contains(pattern, "{id}") {
			path = strings.ReplaceAll(path, "{id}", actRowSeedAgentToken(t, env, form))
		}
		if entry.Method == http.MethodPost {
			tokName := fmt.Sprintf("actrow-created-%d", env.Seq)
			body["name"] = tokName
			actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.CreatedTokenName = tokName })
			actRowNoteTokenName(env.Stack, tokName)
		}
		if entry.Method != http.MethodDelete {
			body["scopes"] = []string{"person"}
		}
	case strings.Contains(pattern, "/stream/"):
		path = strings.ReplaceAll(path, "{session_id}", idRefBrokerSession)
		body = map[string]any{"v": 1, "type": "actrow"}
	case strings.HasSuffix(pattern, "/interrupts"):
		path = strings.ReplaceAll(path, "{session_id}", actRowEnsureInterruptResponder(t, env.Stack))
		body["turn_id"] = "actrow-turn"
	case strings.HasSuffix(pattern, "/agents/{session_id}/messages"):
		path = strings.ReplaceAll(path, "{session_id}", actRowMessageTarget)
		msgBody := fmt.Sprintf("Act row message %d", env.Seq)
		body["body"], body["delivery"] = msgBody, "steer"
		actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.MessageBody = msgBody })
	case strings.HasSuffix(pattern, "/broadcasts"):
		bcBody := fmt.Sprintf("Act row broadcast %d", env.Seq)
		body["body"], body["delivery"] = bcBody, "steer"
		body["session_ids"] = []string{actRowEnsureBroadcastSession(t, env.Stack)}
		actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.BroadcastBody = bcBody })
		actRowNoteBroadcastBody(env.Stack, bcBody)
	case strings.Contains(pattern, "/subscribers/"):
		var topic string
		if strings.Contains(pattern, "/issues/") {
			issue := actRowSeedIssue(t, env, "Subscriber owner")
			path = strings.ReplaceAll(path, "{key}", issue.Key)
			topic = "notifications.dispatch.issue." + issue.Key + ".>"
		} else {
			id, slug := actRowSeedProjectDoc(t, env, fmt.Sprintf("subscriber-%d.md", env.Seq), "Subscriber document.\n")
			path = strings.ReplaceAll(path, "{id}", id)
			topic = "notifications.dispatch.document." + env.Project + "." + slug + ".>"
		}
		path = strings.ReplaceAll(path, "{session_id}", actRowSubscriberTarget)
		actRowRegisterListenerSession(t, env.Stack, actRowSubscriberTarget, "Subscriber target", []string{topic})
	case strings.Contains(pattern, "/followers/"):
		issue := actRowSeedIssue(t, env, "Follower owner")
		var id string
		if strings.Contains(pattern, "/comments/") {
			id = actRowSeedPersonComment(t, env, issue.Key, "Follower thread.")
		} else {
			id = actRowSeedAsk(t, env, issue.Key, "Which follower test should proceed?")
		}
		path = strings.ReplaceAll(path, "{id}", id)
		path = strings.ReplaceAll(path, "{session_id}", actRowFollowerTarget)
		if entry.Method == http.MethodDelete {
			seedPath := strings.ReplaceAll(pattern, "{id}", id)
			seedPath = strings.ReplaceAll(seedPath, "{session_id}", actRowFollowerTarget)
			ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPut, seedPath, "{}")
			if ans.status != 204 && ans.status != 200 {
				t.Fatalf("seed follower before removal: status=%d", ans.status)
			}
		}
	case strings.Contains(pattern, "/asks/") && !strings.Contains(pattern, "/me/asks/"):
		issue := actRowSeedIssue(t, env, "Ask owner")
		id := actRowSeedAsk(t, env, issue.Key, "Which option should the actor select?")
		path = strings.ReplaceAll(path, "{id}", id)
		switch {
		case strings.HasSuffix(pattern, "/answer") || strings.HasPrefix(entry.Branch, "state:answered"):
			body["selected"], body["expected_edited_at"] = []string{"Yes"}, nil
			if entry.Version == 2 {
				body["state"] = "answered"
			}
		case strings.HasSuffix(pattern, "/decline") || strings.HasPrefix(entry.Branch, "state:declined"):
			if entry.Version == 2 {
				body["state"], body["reason"] = "declined", "Not this option."
			} else {
				body["note"] = "Not this option."
			}
		case strings.HasSuffix(pattern, "/asked-of") || strings.HasPrefix(entry.Branch, "asked_of/"):
			body["asked_of"] = idRefPersonEmail
		case strings.HasSuffix(pattern, "/agreement"):
			body["answer_event_id"], body["agreed"] = actRowSeedAnswer(t, env, id), true
		case strings.HasSuffix(pattern, "/rewrites"):
		default:
			body["question"] = "Which revised option should proceed?"
			if entry.Field == "?session" {
				if cred == actRowCredPersonal {
					actorSession := strings.TrimSpace(session)
					if actorSession == "" {
						actorSession = actRowRewordSession
					}
					body["actor"] = map[string]string{"kind": "session", "id": actorSession}
				}
			} else {
				body["actor"] = map[string]string{"kind": "session", "id": session}
			}
		}
		if strings.Contains(entry.Branch, "/unchanged/") {
			ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPut, version+"/asks/"+id+"/state", actRowJSON(body))
			if ans.status != 200 {
				t.Fatalf("seed equal PUT ask state: status=%d body=%s", ans.status, string(ans.body))
			}
		}
	case strings.Contains(pattern, "/comments/"):
		issue := actRowSeedIssue(t, env, "Comment owner")
		var id string
		isSuggestion := strings.HasSuffix(pattern, "/accept") || strings.HasSuffix(pattern, "/reject") || strings.HasPrefix(entry.Branch, "state:accepted/") || strings.HasPrefix(entry.Branch, "state:rejected/")
		if isSuggestion {
			_, slug := actRowSeedIssueDoc(t, env, issue.Key, fmt.Sprintf("suggestion-%d.md", env.Seq), "The quick brown fox.\n")
			id = actRowSeedSuggestionComment(t, env, issue.Key, slug)
		} else {
			id = actRowSeedPersonComment(t, env, issue.Key, "Original comment.")
		}
		actRowNoteSeedTimes(t, env, "comments", []string{"created_at"}, "id = $1::uuid", id)
		path = strings.ReplaceAll(path, "{id}", id)
		if strings.HasSuffix(pattern, "/reopen") || strings.HasPrefix(entry.Branch, "state:open/") {
			ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/comments/"+id+"/resolve", "{}")
			if ans.status != 200 {
				t.Fatalf("seed closed comment before reopening: status=%d", ans.status)
			}
		}
		if strings.HasSuffix(pattern, "/state") {
			state, _, _ := strings.Cut(strings.TrimPrefix(entry.Branch, "state:"), "/")
			body["state"] = state
		} else if entry.Method == http.MethodPatch || strings.HasSuffix(pattern, "/body") {
			body["body"] = "Corrected comment."
			if strings.HasSuffix(pattern, "/body") {
				readAns := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodGet, "/api/v2/comments/"+id+"/body", "")
				if readAns.status != http.StatusOK {
					t.Fatalf("%s read comment body ETag for %s: status=%d body=%s", env.Stack.Role, id, readAns.status, string(readAns.body))
				}
				etag := strings.TrimSpace(readAns.header.Get("ETag"))
				if etag == "" {
					t.Fatalf("%s GET /api/v2/comments/%s/body returned empty ETag", env.Stack.Role, id)
				}
				headers = http.Header{"If-Match": {etag}}
			}
		}
	case strings.Contains(pattern, "/messages/{id}"):
		issue := actRowSeedIssue(t, env, "Message owner")
		id := actRowSeedPersonMessage(t, env, issue.Key, "Original message.")
		path = strings.ReplaceAll(path, "{id}", id)
		if entry.Method == http.MethodPatch {
			body["body"] = "Corrected message."
		}
	case strings.Contains(pattern, "/artifacts/{id}") || strings.Contains(pattern, "/decisions/{block_id}/state"):
		issue := actRowSeedIssue(t, env, "Document owner")
		var id string
		if entry.Method == http.MethodDelete && strings.HasSuffix(pattern, "/artifacts/{id}") {
			// The removal deletes the document's own search_term_queue row, the one its
			// document_search insert queued (20261101182522_search_term_queue_triggers.up.sql:140-158 at
			// B 7e7470c1 and H), in its window (artifact_removal.go:605 at B and H, :505 at W). The
			// related-terms refresh the issue's related check started for the case's new project drops
			// every queue row of the project its snapshot sees (searchTermStatsRebuild, related_terms.go
			// :276-279 at W, B and H), so the document waits for that refresh to commit and its row
			// stands at the request on every build.
			served, err := env.Stack.servingSince()
			if err != nil {
				t.Fatalf("%s %s/%s: read when the serving process registered: %v", env.Stack.Role, entry.ID, form, err)
			}
			if err := identifierAwaitTermStatsRefresh(context.Background(), env.Stack.Pool, served, env.Project, r4WindowSettleBound); err != nil {
				t.Fatalf("%s %s/%s: %v", env.Stack.Role, entry.ID, form, err)
			}
			id = actRowSeedEmptyIssueDoc(t, env, issue.Key, fmt.Sprintf("document-%d.md", env.Seq))
		} else {
			id, _ = actRowSeedIssueDoc(t, env, issue.Key, fmt.Sprintf("document-%d.md", env.Seq), "Original document.\n")
		}
		path = strings.ReplaceAll(path, "{key}", issue.Key)
		switch {
		case strings.Contains(pattern, "/blocks/") || strings.Contains(pattern, "/decisions/"):
			block := "actrow-decision"
			var sum string
			id, sum = actRowSeedDecision(t, env, issue.Key, block)
			actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.ArtifactID = id; r.DecisionBlockID = block })
			path = strings.ReplaceAll(path, "{block_id}", block)
			body["text_sha256"] = sum
			if entry.Version == 2 {
				body["state"] = "kept"
			}
		case strings.Contains(pattern, "/review"):
			body["state"] = "changes_requested"
			body["reason"] = "A revision is needed."
			if entry.Version == 2 {
				body["version"] = 1
			}
			path = strings.ReplaceAll(path, "{number}", "1")
		case strings.HasSuffix(pattern, "/rebuild") || strings.HasSuffix(pattern, "/rebuilds"):
			slug := fmt.Sprintf("rebuild-%d-md", env.Seq)
			name := fmt.Sprintf("rebuild-%d.md", env.Seq)
			ctx := context.Background()
			if err := env.Stack.Pool.QueryRow(ctx, `
				INSERT INTO artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				VALUES ($1, $2, $3, $4, 'doc', false, '{"kind":"user","id":"`+idRefPersonEmail+`"}')
				RETURNING id::text`, issue.Key, env.Project, slug, name).Scan(&id); err != nil {
				t.Fatalf("seed non-live artifact for rebuild: %v", err)
			}
			if _, err := env.Stack.Pool.Exec(ctx, `
				INSERT INTO artifact_versions (artifact_id, number, markdown, authors)
				VALUES ($1, 1, 'Before rebuild.\n', '[{"kind":"user","id":"`+idRefPersonEmail+`"}]')`, id); err != nil {
				t.Fatalf("seed non-live artifact version for rebuild: %v", err)
			}
			if _, err := env.Stack.Pool.Exec(ctx, `
				INSERT INTO doc_updates (artifact_id, version, update, content_changed)
				VALUES ($1, 1, '\xff'::bytea, true)`, id); err != nil {
				t.Fatalf("seed corrupt non-live doc_updates for %s: %v", id, err)
			}
			actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.ArtifactID = id })
			body["markdown"] = "Rebuilt document.\n"
		case strings.HasSuffix(pattern, "/restores"):
			// B and H refuse the restore of every document, a live one too, 409
			// RESTORE_NOT_AVAILABLE, and W serves no restore, so each build answers the restore of
			// this live document by its own rule.
		case entry.Method == http.MethodPatch:
			body["name"] = fmt.Sprintf("renamed-%d.md", env.Seq)
		}
		actRowNoteSeedTimes(t, env, "artifacts", []string{"created_at"}, "id = $1::uuid", id)
		path = strings.ReplaceAll(path, "{id}", id)
	case strings.Contains(pattern, "/projects/{key}"):
		project := fmt.Sprintf("AR%d", env.Seq)
		env.Stack.ensureSeedProject(t, project)
		actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.ProjectKey = project })
		path = strings.ReplaceAll(path, "{key}", project)
		switch {
		case strings.Contains(pattern, "/spec-sources/"):
			seedEnv := *env
			seedEnv.Project = project
			actRowSeedSpecSource(t, &seedEnv)
			actRowNoteSeedTimes(t, env, "spec_sources", []string{"created_at", "updated_at"}, "project_key = $1 AND repo = $2",
				project, idRefGitHubOwner+"/"+idRefGitHubRepo)
			path = strings.ReplaceAll(strings.ReplaceAll(path, "{owner}", idRefGitHubOwner), "{repo}", idRefGitHubRepo)
		case strings.HasSuffix(pattern, "/default-assignee"):
			body["assignee"] = idRefPersonEmail
		case strings.HasPrefix(entry.Branch, "default_assignee/"):
			body["default_assignee"] = idRefPersonEmail
		case entry.Method == http.MethodPatch:
			body["proven_sessions"] = false
		}
	case strings.Contains(pattern, "/steps/{id}"):
		// The issue's assignee, the seeded person, records its acceptance of a pull request
		// (requireStepWriter): the step write makes the run, and the commits write names the head it
		// accepts of a run the person made first, under the case's own id, which the two sides of
		// one case share.
		issue := actRowSeedIssue(t, env, "Acceptance owner")
		id := actRowStepID(entry.ID, form, env.Seq)
		path = strings.ReplaceAll(strings.ReplaceAll(path, "{key}", issue.Key), "{id}", id)
		acceptance := map[string]any{
			"task": "default", "step": 4, "kind": "step", "role": "acceptance", "generation": 1,
			"result": "passed", "ended_at": "2026-01-02T03:04:05Z", "repo": idRefGitHubOwner + "/" + idRefGitHubRepo, "pull_request": 12,
		}
		if !strings.HasSuffix(pattern, "/commit-set") {
			body = acceptance
			break
		}
		// W serves no person writer, so its step write refuses the seed as it refuses the commits
		// write; every later build takes it.
		seed := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPut, version+"/issues/"+issue.Key+"/steps/"+id, actRowJSON(acceptance))
		seededOnW := strings.HasPrefix(env.Stack.Role, "W") && seed.status == http.StatusForbidden && seed.code() == "STEP_WRITER"
		if seed.status != http.StatusOK && !seededOnW {
			t.Fatalf("%s seed the assignee's acceptance run %s: status=%d body=%s", env.Stack.Role, id, seed.status, string(seed.body))
		}
		body["end_commit"] = idRefGitHubCommit
	case strings.Contains(pattern, "/nodes/{id}/"):
		issue := actRowSeedIssue(t, env, "Node owner")
		var id string
		if strings.HasSuffix(pattern, "/settle") {
			id = actRowSeedProposedNode(t, env, issue.Key)
		} else {
			id = actRowSeedNodeForIssue(t, env, issue.Key)
			body["state"] = "proposed"
		}
		path = strings.ReplaceAll(strings.ReplaceAll(path, "{key}", issue.Key), "{id}", id)
	case strings.HasSuffix(pattern, "/definitions"):
		id, _ := actRowSeedProjectDoc(t, env, fmt.Sprintf("definition-%d.md", env.Seq), "A transaction commits all writes together.\n")
		actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.DefinitionDocID = id })
		body["document"], body["words"] = id, []string{"transaction"}
	case strings.HasPrefix(pattern, "/api/v1/me/inbox/"):
		if strings.Contains(pattern, "dismiss") {
			body["dismiss_through"] = "2020-01-01T00:00:00Z"
		} else {
			body["read_through"] = "2020-01-01T00:00:00Z"
		}
		if strings.HasSuffix(pattern, "by-type") {
			body["type"] = []string{"comment"}
		}
	case strings.Contains(pattern, "/me/marks"):
		return actRowBuildMark(t, env, entry, session)
	case strings.Contains(pattern, "/me/"):
		issue := actRowSeedIssue(t, env, "Person state owner")
		path = strings.ReplaceAll(path, "{key}", issue.Key)
		switch {
		case strings.Contains(pattern, "/me/issues/"):
			body["pinned"] = true
		case strings.Contains(pattern, "/me/agents/"):
			path = strings.ReplaceAll(path, "{session_id}", idRefBrokerSession)
			body["pinned"] = true
		case strings.Contains(pattern, "/me/documents/"):
			path = strings.ReplaceAll(path, "{id}", issue.PrimaryDocID)
			actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.ArtifactID = issue.PrimaryDocID })
			body["version"] = 1
		case strings.Contains(pattern, "/me/asks/"):
			id := actRowSeedAsk(t, env, issue.Key, "Which state should be snoozed?")
			path = strings.ReplaceAll(path, "{id}", id)
			if entry.Method != http.MethodDelete {
				body["snoozed_until"] = "2090-01-01T00:00:00Z"
			}
		case strings.Contains(pattern, "/me/threads/"):
			id := actRowSeedPersonComment(t, env, issue.Key, "Read this thread.")
			path = strings.ReplaceAll(path, "{id}", id)
			body["read_through"] = "2020-01-01T00:00:00Z"
		}
	default:
		t.Fatalf("no act-row request fixture for %s %s", entry.Method, entry.Pattern)
	}
	req := actRowSetInput(entry, path, body, session)
	if len(headers) > 0 {
		req.Headers = headers
	}
	if strings.HasSuffix(pattern, "/definitions") {
		stored := actRowDefineUseStored(env.Project)
		req.AfterWarningWrite, req.AfterBaseWrite = stored, stored
	}
	return req
}

// actRowDefineUseStored checks the Define use row of the case's project, the reader word a later
// Define of the same person shows: an accepted Define records the asked word once
// (store.RecordDefineUse), and an answer that is no success records none.
func actRowDefineUseStored(project string) func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
	return func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
		t.Helper()
		var rows int
		var words string
		if err := stack.Pool.QueryRow(context.Background(), `
			select count(*), coalesce(string_agg(array_to_string(words, ','), ';'), '')
			from word_questions where source = 'define' and project = $1`, project).Scan(&rows, &words); err != nil {
			t.Fatalf("%s read the Define use of project %s: %v", stack.Role, project, err)
		}
		if ans.status >= 200 && ans.status < 300 {
			if rows != 1 || words != "transaction" {
				t.Errorf("%s accepted Define (status %d) recorded %d use rows with words %q in project %s, want one with %q", stack.Role, ans.status, rows, words, project, "transaction")
			}
		} else if rows != 0 {
			t.Errorf("%s refused Define (status %d) recorded %d use rows with words %q in project %s, want none", stack.Role, ans.status, rows, words, project)
		}
	}
}

func actRowBuildMark(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, session string) identifierBuiltRequest {
	t.Helper()
	issue := actRowSeedIssue(t, env, "Mark owner")
	kind := "issue"
	if strings.HasPrefix(entry.Branch, "kind:") {
		kind, _, _ = strings.Cut(strings.TrimPrefix(entry.Branch, "kind:"), "/")
	}
	id := issue.Key
	body := map[string]any{}
	switch kind {
	case "issue":
		body["pinned"] = true
	case "agent":
		id, body["pinned"] = idRefBrokerSession, true
	case "document":
		id, body["read_version"] = issue.PrimaryDocID, 1
	case "thread":
		id = actRowSeedPersonComment(t, env, issue.Key, "Marked thread.")
		body["dismissed"] = false
	case "message":
		id = actRowSeedPersonMessage(t, env, issue.Key, "Marked message.")
		body["dismissed"] = false
	case "ask":
		id = actRowSeedAsk(t, env, issue.Key, "Which mark should be snoozed?")
		body["snoozed_until"] = "2090-01-01T00:00:00Z"
	}
	actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) { r.MarkKind = kind; r.MarkTargetID = id })
	if entry.Field != "?session" {
		body["actor"] = map[string]string{"kind": "session", "id": session}
	}
	path := strings.ReplaceAll(strings.ReplaceAll(entry.Pattern, "{kind}", kind), "{id}", id)
	if strings.HasSuffix(entry.Pattern, "/marks") {
		if strings.HasPrefix(entry.Branch, "filter/") {
			body = map[string]any{"filter": map[string]any{"kind": []string{"reply"}}, "set": map[string]any{"read_through": "2020-01-01T00:00:00Z"}}
		} else {
			body["kind"], body["id"] = kind, id
			body = map[string]any{"items": []any{body}}
		}
	}
	if entry.Field == "?session" {
		path = actRowAppendQueryParam(path, "session", session)
	}
	return identifierBuiltRequest{Method: entry.Method, Path: path, Body: actRowJSON(body)}
}
