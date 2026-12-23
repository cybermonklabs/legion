//go:build e2e

package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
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
			{http.MethodPut, p + "/members/{email}", nil, false, true},
			{http.MethodPut, p + "/projects/{key}/access", nil, false, true},
			{http.MethodPut, p + "/projects/{key}/access/persons/{email}", nil, false, true},
			{http.MethodDelete, p + "/projects/{key}/access/persons/{email}", nil, false, true},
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
		{http.MethodPost, "/api/v1/asks/{id}/resolve", []string{"?session|other-session-ask", "actor.id|other-session-ask"}, false, false},
		{http.MethodPut, "/api/v1/asks/{id}/agreement", nil, false, false},
		{http.MethodPut, "/api/v2/asks/{id}/state", []string{"?session|state:answered", "actor.id|state:answered", "?session|state:declined", "actor.id|state:declined", "actor.id|state:answered/unchanged", "actor.id|state:declined/unchanged",
			"?session|state:resolved/other-session-ask", "actor.id|state:resolved/other-session-ask", "?session|state:retracted/other-session-ask", "actor.id|state:retracted/other-session-ask"}, false, false},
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
		{http.MethodPost, "/api/v2/going-runs", nil, true, false},
		{http.MethodPut, "/api/v2/going-runs/{id}/state", nil, false, false},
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
			// A close of another session's ask reads the body actor first (requireActor), as a
			// reword does, before askCloser reaches the act.
			if strings.Contains(prefix, "reword") || strings.Contains(prefix, "other-session-ask") {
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
	var exchange identifierExchangeHook
	var rewriteRun *identifierWToBRewriteRun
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
		exchange = actRowHoldBroadcast(t, env, bcBody)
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
		question := "Which option should the actor select?"
		rewrite := strings.HasSuffix(pattern, "/rewrites")
		if rewrite {
			question += " (" + actRowRewriteMark(env.Seq) + ")"
		}
		id := actRowSeedAsk(t, env, issue.Key, question)
		path = strings.ReplaceAll(path, "{id}", id)
		if rewrite {
			exchange = actRowHoldRewrite(t, env, id)
			rewriteRun = &identifierWToBRewriteRun{Outcome: actRowRewriteOutcome(actRowRewriteReply)}
		}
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
		case strings.Contains(entry.Branch, "other-session-ask/"):
			// The seeded ask is the shared agent session's, so the closing session is another's.
			state, _, _ := strings.Cut(strings.TrimPrefix(entry.Branch, "state:"), "/")
			if entry.Version == 2 {
				body["state"], body["reason"] = state, "Settled elsewhere."
			} else {
				body["kind"], body["reason"] = "resolved", "Settled elsewhere."
			}
			if entry.Field == "?session" && cred == actRowCredPersonal {
				actorSession := strings.TrimSpace(session)
				if actorSession == "" {
					actorSession = actRowRewordSession
				}
				body["actor"] = map[string]string{"kind": "session", "id": actorSession}
			}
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
			// document_search insert queued (20261101182522_search_term_queue_triggers.up.sql:144-162 at
			// B d00d0711 and H), in its window (artifact_removal.go:366 at B and H, :505 at W). The
			// related-terms refresh the issue's related check started for the case's new project drops
			// every queue row of the project its snapshot sees (searchTermStatsRebuild, related_terms.go
			// :276-279 at W, :169-172 at B and H), so the document waits until that refresh has committed or
			// logged its failure (awaitTermStats), and its row stands at the request on every build.
			if err := env.Stack.awaitTermStats(t.Name(), t.Logf, "seed", env.Project, true); err != nil {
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
		case strings.HasSuffix(pattern, "/access"):
			actRowOwnProject(t, env, project)
			body["visibility"] = "public"
		case strings.Contains(pattern, "/access/persons/"):
			actRowOwnProject(t, env, project)
			listed := fmt.Sprintf("actrow-listed-%d@example.com", env.Seq)
			path = strings.ReplaceAll(path, "{email}", listed)
			if entry.Method == http.MethodDelete {
				seed := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPut, path, "")
				if seed.status != http.StatusOK && !(strings.HasPrefix(env.Stack.Role, "W") && seed.status == http.StatusNotFound) {
					t.Fatalf("%s seed the person the removal takes off %s: status=%d body=%s", env.Stack.Role, project, seed.status, string(seed.body))
				}
			}
		case entry.Method == http.MethodPatch:
			body["proven_sessions"] = false
		}
	case strings.Contains(pattern, "/members/{email}"):
		path = strings.ReplaceAll(path, "{email}", idRefPersonEmail)
		body["member_kind"] = "full"
	case strings.HasSuffix(pattern, "/going-runs"):
		body["words"] = fmt.Sprintf("Which way does act row run %d go?", env.Seq)
	case strings.Contains(pattern, "/going-runs/{id}"):
		path = strings.ReplaceAll(path, "{id}", actRowSeedGoingRun(t, env))
		body["state"] = "stopped"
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
	if strings.Contains(pattern, "/access/persons/") {
		// The person's listing route declares no body; actRowSetInput gives every PUT a {} one.
		req.Body = ""
	}
	if len(headers) > 0 {
		req.Headers = headers
	}
	if strings.HasSuffix(pattern, "/definitions") {
		stored := actRowDefineUseStored(env.Project)
		req.AfterWarningWrite, req.AfterBaseWrite = stored, stored
		exchange = actRowModelCalls(env)
	}
	req.RecipientSeeds = actRowRecipientSeeds(entry)
	if exchange.Read != nil {
		req.ExchangeHook = exchange
	}
	req.RewriteRun = rewriteRun
	return req
}

// actRowRecipientSeeds is what the act-row seeds give B's recipient selection for entry's write
// (identifierRecipientSeeds) on an item route refusal-build has no class for, and nil on every
// other route. Each of these handlers resolves a person credential to the person
// (actingPerson, api/server.go:3126-3170 at d00d0711; a comment's correction through
// correctionActor, api/comment_actions.go:44-54), so the actor is the fixture person and each event
// notifies (events.Broker.Notify, events/broker.go:661-672). The seeds are actRowSeedIssue's issue,
// created by idRefSharedAgentSess with no route and no claim, whose primary document credits that
// session; actRowSeedAsk's ask, opened by that session, which follows it (asks.PlanFollowNewAsk,
// api/asks.go:347), and asked of the seed project's default assignee, the fixture person
// (askedOfPersonExpression, inbox/inboxsql/asks.go:97); and actRowSeedPersonComment's comment, the
// person's own. An ask rewrite's run answers after the request (actRowHoldRewrite), so its answer
// names the run's start alone, quiet (events/broker.go:583-587), with an unknown audience. An agent
// message and a broadcast, both a person's (actingPerson; api/messages.go:119, broadcasts.go:93),
// open one steer attempt each of a message in no issue, so with no owner and no route; the
// attempt's item is the message the write minted, which their answer names (MintedMessage). The
// agent message answers once that attempt has settled (sendAgentMessage, api/messages.go:135-158):
// the listener keeps it, queued, for actRowMessageTarget, a session it does not know
// (unknownSessionTarget, envoy_resolve.go:87-93), so the write appends message.created and the
// attempt's message.delivery. The broadcast opens its attempt pending for the session
// actRowEnsureBroadcastSession registered (broadcasts.go:353-392) and appends message.created alone;
// B's relay sends it after the commit (:374-385), and only after the answer (actRowHoldBroadcast).
func actRowRecipientSeeds(entry identifierInventoryEntry) *identifierRecipientSeeds {
	person := identifierSelectActor{Kind: "user", ID: idRefPersonEmail}
	onIssue := func(kind string) []identifierSelectEvent {
		return []identifierSelectEvent{{Kind: kind, Notify: true, Owned: true, OnIssue: true}}
	}
	comment := func(kind string) *identifierRecipientSeeds {
		return &identifierRecipientSeeds{Events: onIssue(kind), Actor: person, PrimaryDocumentAuthors: []string{idRefSharedAgentSess}}
	}
	// An open ask stays in the Inbox of the person it is asked of; an answer or a decline closes
	// it, and the Inbox lists it no more.
	ask := func(kind, askPerson string) *identifierRecipientSeeds {
		return &identifierRecipientSeeds{Events: onIssue(kind), Actor: person, AskFollowers: []string{idRefSharedAgentSess}, AskPerson: askPerson}
	}
	minted := func(session, state, member string, kinds ...string) *identifierRecipientSeeds {
		seeds := &identifierRecipientSeeds{Actor: person, MintedMessage: member,
			Deliveries: []expectedRecipientAttempt{{Target: "session:" + session, SessionID: &session, State: state, Delivery: "steer", Attempt: 1}}}
		for _, kind := range kinds {
			seeds.Events = append(seeds.Events, identifierSelectEvent{Kind: kind, Targeted: kind == "message.created"})
		}
		return seeds
	}
	switch strings.Replace(entry.Method+" "+entry.Pattern, "/api/v2/", "/api/v1/", 1) {
	case "PATCH /api/v1/comments/{id}", "PUT /api/v1/comments/{id}/body":
		return comment("comment.edited")
	case "DELETE /api/v1/comments/{id}":
		return comment("comment.deleted")
	case "PATCH /api/v1/asks/{id}":
		if strings.HasPrefix(entry.Branch, "asked_of") {
			return ask("ask.asked_of", idRefPersonEmail)
		}
		return ask("ask.edited", idRefPersonEmail)
	case "PUT /api/v1/asks/{id}/asked-of":
		return ask("ask.asked_of", idRefPersonEmail)
	case "POST /api/v1/asks/{id}/answer":
		return ask("ask.answered", "")
	case "POST /api/v1/asks/{id}/decline", "POST /api/v1/asks/{id}/resolve":
		return ask("ask.resolved", "")
	case "PUT /api/v1/asks/{id}/state":
		switch {
		case strings.Contains(entry.Branch, "/unchanged"):
			// The builder sets the state first, so this write changes nothing and appends no event.
			return &identifierRecipientSeeds{Actor: person}
		case strings.HasPrefix(entry.Branch, "state:declined"), strings.HasPrefix(entry.Branch, "state:resolved"), strings.HasPrefix(entry.Branch, "state:retracted"):
			return ask("ask.resolved", "")
		}
		return ask("ask.answered", "")
	case "PUT /api/v1/asks/{id}/followers/{session_id}":
		return &identifierRecipientSeeds{Events: onIssue("ask.follower_added"), Actor: person, AuthorSessions: []string{actRowFollowerTarget}}
	case "DELETE /api/v1/asks/{id}/followers/{session_id}":
		return &identifierRecipientSeeds{Events: onIssue("ask.follower_removed"), Actor: person, AuthorSessions: []string{actRowFollowerTarget}}
	case "DELETE /api/v1/issues/{key}/subscribers/{session_id}":
		// The removal appends subscription.remove_requested (api/subscribers.go:531 at d00d0711),
		// which the answer does not name, then subscription.removed (:450), whose author route
		// names the removed session (addAuthorRoutes).
		return &identifierRecipientSeeds{Events: onIssue("subscription.removed"), Actor: person, AuthorSessions: []string{actRowSubscriberTarget}}
	case "DELETE /api/v1/artifacts/{id}/subscribers/{session_id}":
		return &identifierRecipientSeeds{Events: []identifierSelectEvent{{Kind: "subscription.removed", Notify: true, Owned: true}}, Actor: person, AuthorSessions: []string{actRowSubscriberTarget}}
	case "POST /api/v1/asks/{id}/rewrites":
		return &identifierRecipientSeeds{Events: []identifierSelectEvent{{Kind: "ask.rewriting", Owned: true, OnIssue: true}},
			Unknown: true, Actor: person, AskPerson: idRefPersonEmail}
	case "POST /api/v1/agents/{session_id}/interrupts":
		return &identifierRecipientSeeds{Unknown: true, Actor: person}
	case "POST /api/v1/agents/{session_id}/messages":
		return minted(actRowMessageTarget, "queued", "id", "message.created", "message.delivery")
	case "POST /api/v1/broadcasts":
		return minted(actRowBroadcastTarget, "pending", "recipients.0.message.id", "message.created")
	}
	return nil
}

// actRowRewriteOutcome is the ask_rewrites state a rewrite run ends in on B when the stand-in
// answers its model call with reply: the run reads the rewritten question from the reply's body
// (reviewer.Text, reviewer/record.go:40-51 at d00d0711), and an empty question breaks a question's
// bound (validateAskQuestion, api/asks.go:72-76; rewriteTrouble, api/ask_rewrite.go:381), so the
// run fails (failAskRewrite, :772); a reply with a question is written (:562).
func actRowRewriteOutcome(reply string) string {
	var text struct {
		Body string `json:"body"`
	}
	if json.Unmarshal([]byte(reply), &text) != nil || strings.TrimSpace(text.Body) == "" {
		return "failed"
	}
	return "rewritten"
}

const (
	actRowRewritePrompt = "You write a text again for its reader."
	actRowRewriteReply  = `{"question":"Which option should proceed?","options":[{"label":"Option A","description":"Take option A."}],"multiple":false}`
	// actRowRewriteHoldMark is in the question of a rewrite case's ask, so the stand-in answers that
	// case's call by the rule actRowHoldRewrite scripts for it alone.
	actRowRewriteHoldMark = "actrow-held-rewrite-"
)

var (
	actRowRewriteModelsMu sync.Mutex
	// actRowRewriteModels is each stack's stand-in model, by role.
	actRowRewriteModels = map[string]*modeltest.Model{}
)

func actRowRewriteMark(seq int64) string { return fmt.Sprintf("%s%d", actRowRewriteHoldMark, seq) }

// actRowModelTexts is the text of each request role's stand-in model got from its from-th on whose
// text holds mark ("" for any), in the order it got them (modeltest.Model.Requests): what WB-75
// holds each model call's input_tokens to (identifierWToBFixture.ModelTexts).
func actRowModelTexts(role string, from int, mark string) []string {
	actRowRewriteModelsMu.Lock()
	model := actRowRewriteModels[role]
	actRowRewriteModelsMu.Unlock()
	if model == nil {
		return nil
	}
	requests := model.Requests()
	texts := []string{}
	for _, request := range requests[min(from, len(requests)):] {
		if strings.Contains(request.Text, mark) {
			texts = append(texts, request.Text)
		}
	}
	return texts
}

// actRowModelCalls reads the texts the stand-in model of the stack serving the case's request got
// while the request ran: how many requests it had got just before the request is written, then
// each one from there right after the answer is read. A definition's calls end before it answers
// (createDefinition, api/definitions.go:170-231 at d00d0711).
func actRowModelCalls(env *identifierCaseEnv) identifierExchangeHook {
	var mu sync.Mutex
	from := map[string]int{}
	return identifierExchangeHook{Key: fmt.Sprintf("actrow-model-calls-%d", env.Seq), Read: func(_ context.Context, at identifierExchangePoint) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if at.Moment == identifierBeforeExchange {
			from[at.Stack.Role] = len(actRowModelTexts(at.Stack.Role, 0, ""))
			return nil, nil
		}
		return actRowModelTexts(at.Stack.Role, from[at.Stack.Role], ""), nil
	}}
}

// actRowHoldRewrite holds the stand-in's answer to the rewrite run the case's request starts for
// ask askID on env's stack until the case has read that request's answer, so the run's end event
// (ask.edited or ask.rewrite_failed, api/ask_rewrite.go:649,785 at d00d0711) always comes after the
// answer that names its start. The exchange hook it returns runs right after the answer is read,
// inside the request's window (identifierAfterExchange): it fails the case by name where the run
// had already ended, which only a stand-in answer given before the request's own makes; then it
// lets the stand-in answer and waits for the run's end, so the rows the run writes are in the window
// and compare. Once the run ended it fails the case by name where the run sent a side question
// (actRowRewriteSideQuestion), and records the run on the stack, whose later quiesces fail an edit
// of the ask after the first one that ended past it (identifierRoleStack.lateRewriteEdits). It
// answers the texts the stand-in got for the case's own calls (actRowModelTexts).
func actRowHoldRewrite(t *testing.T, env *identifierCaseEnv, askID string) identifierExchangeHook {
	t.Helper()
	mark := actRowRewriteMark(env.Seq)
	actRowRewriteModelsMu.Lock()
	model := actRowRewriteModels[env.Stack.Role]
	actRowRewriteModelsMu.Unlock()
	if model == nil {
		t.Fatalf("%s has no stand-in model to hold the rewrite of %s", env.Stack.Role, mark)
	}
	hold := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	model.Script(modeltest.Rule{Contains: mark, Once: true, Reply: modeltest.Reply{Text: actRowRewriteReply, Hold: hold}})
	state := func(ctx context.Context, s *identifierRoleStack) (string, *string, error) {
		var (
			state    string
			question *string
		)
		err := s.Pool.QueryRow(ctx, `select state, question_message::text from ask_rewrites where ask_id::text = $1`, askID).Scan(&state, &question)
		return state, question, err
	}
	return identifierExchangeHook{Key: mark, Read: func(ctx context.Context, at identifierExchangePoint) (any, error) {
		if at.Moment != identifierAfterExchange {
			return nil, nil
		}
		before, _, err := state(ctx, at.Stack)
		if err != nil {
			// A request that started no run, refused or on a build without rewrites, has no call to hold.
			release()
			return nil, nil
		}
		if before != "rewriting" {
			t.Errorf("%s %s: the rewrite stand-in answered before the request's answer: the run had ended %s when the case read it", at.Stack.Role, mark, before)
		}
		release()
		for {
			after, question, err := state(ctx, at.Stack)
			if err == nil && after != "rewriting" {
				if err := actRowRewriteSideQuestion(askID, question); err != nil {
					t.Errorf("%s %s: %v", at.Stack.Role, mark, err)
				}
				at.Stack.recordRewriteRun(askID, t.Name())
				t.Logf("rewrite-run: role=%s ask=%s state=%s side_question=%t", at.Stack.Role, askID, after, question != nil)
				return actRowModelTexts(at.Stack.Role, 0, mark), nil
			}
			select {
			case <-ctx.Done():
				t.Errorf("%s %s: the rewrite run did not end inside the request's window: %v", at.Stack.Role, mark, cmp.Or(err, ctx.Err()))
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}}
}

// actRowRewriteSideQuestion is why a rewrite run of ask askID that ended holding question, its row's
// question_message (nil for none), breaks the case's inputs, nil where it holds none. The case's
// ask is idRefSharedAgentSess's (actRowSeedAsk), and registerListenerSession registers that session
// with no capabilities, so no build sends it a side question (sideQuestionSession,
// api/rewrite_define.go:32-40 at d00d0711, and askRewriteSideQuestion, api/ask_rewrite.go:449-459)
// and no quiesce waits for a refine. The error names the wait a case whose writer takes btw adds
// first.
func actRowRewriteSideQuestion(askID string, question *string) error {
	if question == nil {
		return nil
	}
	return fmt.Errorf("the rewrite run of ask %s sent the side question %s, which the case's inputs do not make: its writer %s is registered without btw. "+
		"A case whose writer takes btw first makes the quiesce wait for the refine's own fact, ask_rewrites.refined_at (applyAskRewriteRefine, api/ask_rewrite.go:567-573 at d00d0711), "+
		"bounded by the question's created_at plus sideQuestionWait (60 s, api/rewrite_define.go:13) plus the refine's model call (reviewer.Model.Timeout, 120 s by default, reviewer/model.go:21-22)",
		askID, *question, idRefSharedAgentSess)
}

// actRowHoldBroadcast holds the listener's send of the copy the case's broadcast, whose body is body,
// makes on env's stack until the case has read that request's answer
// (identifierListenerProxy.HoldSends), so the receipt B's relay appends for the send the write queued
// (api/broadcasts.go:370-381 at d00d0711) always comes after the answer, which names
// message.created alone. The exchange hook it returns runs right after the answer is read, inside
// the request's window (identifierAfterExchange): it fails the case by name where the copy's
// attempt had already left pending, which only a send the hold let through makes; then it releases
// the send and waits for the attempt to settle, so the rows the delivery writes are in the window
// and compare.
func actRowHoldBroadcast(t *testing.T, env *identifierCaseEnv, body string) identifierExchangeHook {
	t.Helper()
	if env.Stack.Probes == nil || env.Stack.Probes.ListenerProxy == nil {
		t.Fatalf("%s has no listener proxy to hold the broadcast's send", env.Stack.Role)
	}
	release := env.Stack.Probes.ListenerProxy.HoldSends(actRowBroadcastTarget)
	t.Cleanup(func() { release() })
	state := func(ctx context.Context, s *identifierRoleStack) (string, error) {
		var state string
		err := s.Pool.QueryRow(ctx, `
			select d.state from message_deliveries d join messages m on m.id = d.message_id
			where m.body = $1 and m.target = $2 order by d.attempt desc limit 1`, body, "session:"+actRowBroadcastTarget).Scan(&state)
		return state, err
	}
	key := fmt.Sprintf("actrow-held-broadcast-%d", env.Seq)
	return identifierExchangeHook{Key: key, Read: func(ctx context.Context, at identifierExchangePoint) (any, error) {
		if at.Moment != identifierAfterExchange {
			return nil, nil
		}
		before, err := state(ctx, at.Stack)
		if err != nil {
			// A request that made no copy, refused, has no send to hold.
			release()
			return nil, nil
		}
		if before != "pending" {
			t.Errorf("%s %s: the broadcast's send reached the listener before the request's answer: its attempt was %s when the case read it", at.Stack.Role, key, before)
		}
		release()
		for {
			after, err := state(ctx, at.Stack)
			if err == nil && after != "pending" {
				return nil, nil
			}
			select {
			case <-ctx.Done():
				t.Errorf("%s %s: the broadcast's attempt did not settle inside the request's window: %v", at.Stack.Role, key, cmp.Or(err, ctx.Err()))
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}}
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

// TestIdentifierActRowSeedsHoldWB1ToTheirRoutes drives refusal-build's W-to-B comparison
// (identifierRefusalBuildFixture, then identifierWarningComparison) of the act-row item routes with
// the seeds their builder gives (actRowRecipientSeeds): B's answer naming the predicted events and
// recipients compares equal, and a value a seed is missing from, a seed set to another value, and an
// event of a kind the seeds do not name each fail naming WB-1. A held rewrite's answer names its
// run's start alone; one that names the run's end, ask.rewrite_failed, fails naming WB-1. An agent
// message's and a broadcast's attempt is of the message the write minted: an answer naming another
// message than the one row the window added is an error naming it, and a broadcast answer naming
// the receipt of its relayed delivery fails naming WB-1.
func TestIdentifierActRowSeedsHoldWB1ToTheirRoutes(t *testing.T) {
	t.Parallel()
	routed := func(session string) string { return `{"kind":"session","id":"` + session + `","state":"routed"}` }
	inbox := `{"kind":"person","id":"` + idRefPersonEmail + `","state":"inbox"}`
	type route struct {
		name, method, pattern, path, branch, kind string
		items                                     []string
		known                                     bool
	}
	judge := func(t *testing.T, r route, seeds *identifierRecipientSeeds, value string, events ...r4TableRow) identifierComparisonResult {
		t.Helper()
		req := identifierBuiltRequest{Method: r.method, Path: r.path, Body: `{}`}
		sent := &identifierSentRequest{Method: r.method, Pattern: r.pattern, Path: r.path, ContentType: "application/json", Body: []byte(req.Body)}
		answer := `{"id":"x-1"`
		if strings.HasSuffix(r.pattern, "/rewrites") {
			// A rewrite's answer says the request started its run (wtobRewriteStarted).
			answer += `,"started":true`
		}
		w := wtobTestAnswer(0, http.StatusOK, answer+"}\n", nil)
		w.Method, w.RequestEffects = r.method, wtobTestDelta(0, map[string][]r4TableRow{"events": events}, nil)
		b := wtobTestAnswer(1, http.StatusOK, answer+`,"write_recipients":`+value+`}`+"\n", nil)
		b.Method, b.RequestEffects, b.Sent = r.method, wtobTestDelta(1, map[string][]r4TableRow{"events": events}, nil), sent
		fixture, err := identifierRefusalBuildFixture(compareWToB, b, seeds, identifierWToBFixture{})
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		return identifierWarningComparison(compareWToB, "refusal-build/"+r.name+"/ordinary", w, b, req, req, nil, fixture, newIdentifierIDBinder(), nil, identifierEffectConfig{})
	}
	failsNamingWB1 := func(t *testing.T, what string, res identifierComparisonResult) {
		t.Helper()
		if res.Equal || !strings.Contains(strings.Join(res.Differences, "\n"), "WB-1") {
			t.Errorf("%s: must fail naming WB-1: equal=%t %v", what, res.Equal, res.Differences)
		}
	}
	valueOf := func(r route, items []string, ids string) string {
		return fmt.Sprintf(`{"known":%t,"items":[%s],"event_ids":[%s]}`, r.known, strings.Join(items, ","), ids)
	}
	for _, r := range []route{
		{"comment-delete", http.MethodDelete, "/api/v1/comments/{id}", "/api/v1/comments/c-1", "person-token", "comment.deleted", []string{routed(idRefSharedAgentSess)}, true},
		{"comment-body", http.MethodPut, "/api/v2/comments/{id}/body", "/api/v2/comments/c-1/body", "person-token", "comment.edited", []string{routed(idRefSharedAgentSess)}, true},
		{"ask-reword", http.MethodPatch, "/api/v2/asks/{id}", "/api/v2/asks/a-1", "reword/person-token", "ask.edited", []string{routed(idRefSharedAgentSess), inbox}, true},
		{"ask-asked-of", http.MethodPatch, "/api/v2/asks/{id}", "/api/v2/asks/a-1", "asked_of/person-token", "ask.asked_of", []string{inbox}, true},
		{"ask-answer", http.MethodPost, "/api/v1/asks/{id}/answer", "/api/v1/asks/a-1/answer", "broker-own-session", "ask.answered", []string{routed(idRefSharedAgentSess)}, true},
		{"ask-declined", http.MethodPut, "/api/v2/asks/{id}/state", "/api/v2/asks/a-1/state", "state:declined/person-token", "ask.resolved", []string{routed(idRefSharedAgentSess)}, true},
		{"ask-follower", http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}", "/api/v2/asks/a-1/followers/" + actRowFollowerTarget, "other-session/person-token", "ask.follower_added", []string{routed(actRowFollowerTarget)}, true},
		{"ask-unfollow", http.MethodDelete, "/api/v2/asks/{id}/followers/{session_id}", "/api/v2/asks/a-1/followers/" + actRowFollowerTarget, "other-session/person-token", "ask.follower_removed", []string{routed(actRowFollowerTarget)}, true},
		{"issue-unsubscribe", http.MethodDelete, "/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/K-1/subscribers/" + actRowSubscriberTarget, "other-session/broker-own-session", "subscription.removed", []string{routed(actRowSubscriberTarget)}, true},
		{"document-unsubscribe", http.MethodDelete, "/api/v2/artifacts/{id}/subscribers/{session_id}", "/api/v2/artifacts/d-1/subscribers/" + actRowSubscriberTarget, "other-session/person-token", "subscription.removed", []string{routed(actRowSubscriberTarget)}, true},
	} {
		t.Run(r.name, func(t *testing.T) {
			seeds := actRowRecipientSeeds(identifierInventoryEntry{Method: r.method, Pattern: r.pattern, Branch: r.branch})
			if seeds == nil {
				t.Fatalf("%s %s gives no seeds", r.method, r.pattern)
			}
			event := wtobTestEvent(7, r.kind, map[string]any{"id": "x-1"})
			if res := judge(t, r, seeds, valueOf(r, r.items, "7"), event); !res.Equal {
				t.Fatalf("B's answer as the seeds predict it must compare equal: %v", res.Differences)
			}
			missing := *seeds
			missing.PrimaryDocumentAuthors, missing.AskFollowers, missing.AuthorSessions, missing.AskPerson = nil, nil, nil, ""
			failsNamingWB1(t, "a seed missing", judge(t, r, &missing, valueOf(r, r.items, "7"), event))
			wrong := *seeds
			switch {
			case seeds.AskPerson != "":
				wrong.AskPerson = "bob@example.test"
			case len(seeds.AskFollowers) > 0:
				wrong.AskFollowers = []string{actRowOtherSession}
			case len(seeds.AuthorSessions) > 0:
				wrong.AuthorSessions = []string{actRowOtherSession}
			default:
				wrong.PrimaryDocumentAuthors = []string{actRowOtherSession}
			}
			failsNamingWB1(t, "a seed set to another value", judge(t, r, &wrong, valueOf(r, r.items, "7"), event))
			failsNamingWB1(t, "an event of a kind the seeds do not name", judge(t, r, seeds, valueOf(r, r.items, "7,8"), event,
				wtobTestEvent(8, "comment.delivery", map[string]any{"comment_id": "x-1"})))
		})
	}
	t.Run("ask-state-unchanged", func(t *testing.T) {
		r := route{"ask-state-unchanged", http.MethodPut, "/api/v2/asks/{id}/state", "/api/v2/asks/a-1/state", "state:answered/unchanged/person-token", "", nil, true}
		seeds := actRowRecipientSeeds(identifierInventoryEntry{Method: r.method, Pattern: r.pattern, Branch: r.branch})
		if res := judge(t, r, seeds, valueOf(r, nil, "")); !res.Equal {
			t.Fatalf("an unchanged state's answer naming no event must compare equal: %v", res.Differences)
		}
		failsNamingWB1(t, "an event the unchanged state does not append", judge(t, r, seeds, valueOf(r, nil, "7"), wtobTestEvent(7, "ask.answered", map[string]any{"id": "a-1"})))
	})
	t.Run("interrupt", func(t *testing.T) {
		r := route{"interrupt", http.MethodPost, "/api/v2/agents/{session_id}/interrupts", "/api/v2/agents/" + actRowInterruptTarget + "/interrupts", "person-token", "", nil, false}
		seeds := actRowRecipientSeeds(identifierInventoryEntry{Method: r.method, Pattern: r.pattern, Branch: r.branch})
		if res := judge(t, r, seeds, valueOf(r, nil, "")); !res.Equal {
			t.Fatalf("an interrupt's unknown audience must compare equal: %v", res.Differences)
		}
		known := r
		known.known = true
		failsNamingWB1(t, "a known audience on an interrupt", judge(t, r, seeds, valueOf(known, nil, "")))
	})
	t.Run("ask-rewrite", func(t *testing.T) {
		r := route{"ask-rewrite", http.MethodPost, "/api/v2/asks/{id}/rewrites", "/api/v2/asks/a-1/rewrites", "person-token", "", []string{inbox}, false}
		seeds := actRowRecipientSeeds(identifierInventoryEntry{Method: r.method, Pattern: r.pattern, Branch: r.branch})
		rewriting := wtobTestEvent(7, "ask.rewriting", map[string]any{"id": "a-1"})
		if res := judge(t, r, seeds, valueOf(r, r.items, "7"), rewriting); !res.Equal {
			t.Fatalf("a held rewrite's answer naming its start must compare equal: %v", res.Differences)
		}
		failsNamingWB1(t, "an answer naming the run's end", judge(t, r, seeds, valueOf(r, r.items, "7,8"), rewriting,
			wtobTestEvent(8, "ask.rewrite_failed", map[string]any{"id": "a-1"})))
		failsNamingWB1(t, "the asked person missing", judge(t, r, seeds, valueOf(r, nil, "7"), rewriting))
	})
	t.Run("minted-message", func(t *testing.T) {
		for _, c := range []struct {
			name, pattern, path, answer, session, state string
			kinds                                       []string
		}{
			{"agent-message", "/api/v2/agents/{session_id}/messages", "/api/v2/agents/" + actRowMessageTarget + "/messages",
				`{"id":"%s"`, actRowMessageTarget, "queued", []string{"message.created", "message.delivery"}},
			{"broadcast", "/api/v2/broadcasts", "/api/v2/broadcasts",
				`{"id":"bc-1","recipients":[{"session_id":"` + actRowBroadcastTarget + `","message":{"id":"%s"}}]`, actRowBroadcastTarget, "pending", []string{"message.created"}},
		} {
			t.Run(c.name, func(t *testing.T) {
				seeds := actRowRecipientSeeds(identifierInventoryEntry{Method: http.MethodPost, Pattern: c.pattern, Branch: "person-token"})
				if seeds == nil {
					t.Fatalf("POST %s gives no seeds", c.pattern)
				}
				var events []r4TableRow
				var ids []string
				for i, kind := range c.kinds {
					events = append(events, wtobTestEvent(int64(7+i), kind, map[string]any{"id": "m-1", "message_id": "m-1"}))
					ids = append(ids, fmt.Sprint(7+i))
				}
				item := func(state string) string {
					return fmt.Sprintf(`{"kind":"session","id":%q,"state":"attempted","attempts":[{"item_id":"m-1","target":%q,"session_id":%q,"state":%q,"kept":%t,"attempt":1,"delivery":"steer"}]}`,
						c.session, "session:"+c.session, c.session, state, state == "queued")
				}
				value := func(state string, ids []string) string {
					return `{"known":true,"items":[` + item(state) + `],"event_ids":[` + strings.Join(ids, ",") + `]}`
				}
				// answered is the message B's answer names, created the one messages row its window added.
				answers := func(answered, created, value string, events ...r4TableRow) (identifierObservedAnswer, identifierObservedAnswer, identifierBuiltRequest) {
					req := identifierBuiltRequest{Method: http.MethodPost, Path: c.path, Body: `{}`}
					tables := func(side int) *identifierRequestEffectDelta {
						row := r4TableRow{Key: "id=" + created, Columns: map[string]any{"operation": "added", "after": map[string]any{"id": created}}}
						return wtobTestDelta(side, map[string][]r4TableRow{"events": events, "messages": {row}}, nil)
					}
					body := fmt.Sprintf(c.answer, answered)
					w := wtobTestAnswer(0, http.StatusCreated, body+"}\n", nil)
					w.Method, w.RequestEffects = http.MethodPost, tables(0)
					b := wtobTestAnswer(1, http.StatusCreated, body+`,"write_recipients":`+value+`}`+"\n", nil)
					b.Method, b.RequestEffects = http.MethodPost, tables(1)
					b.Sent = &identifierSentRequest{Method: http.MethodPost, Pattern: c.pattern, Path: c.path, ContentType: "application/json", Body: []byte(req.Body)}
					return w, b, req
				}
				judgeMinted := func(state string, ids []string, events ...r4TableRow) identifierComparisonResult {
					w, b, req := answers("m-1", "m-1", value(state, ids), events...)
					fixture, err := identifierRefusalBuildFixture(compareWToB, b, seeds, identifierWToBFixture{})
					if err != nil {
						t.Fatal(err)
					}
					return identifierWarningComparison(compareWToB, "refusal-build/"+c.name+"/ordinary", w, b, req, req, nil, fixture, newIdentifierIDBinder(), nil, identifierEffectConfig{})
				}
				if res := judgeMinted(c.state, ids, events...); !res.Equal {
					t.Fatalf("B's answer naming the minted message's %s attempt must compare equal: %v", c.state, res.Differences)
				}
				failsNamingWB1(t, "the attempt in another state", judgeMinted("sent", ids, events...))
				extra := wtobTestEvent(int64(7+len(c.kinds)), "message.withdrawn", map[string]any{"id": "m-1"})
				if c.name == "broadcast" {
					// The receipt of the relay's delivery, which comes after the answer.
					extra = wtobTestEvent(int64(7+len(c.kinds)), "message.delivery", map[string]any{"message_id": "m-1"})
				}
				failsNamingWB1(t, "an event of a kind the seeds do not name", judgeMinted(c.state, append(slices.Clone(ids), fmt.Sprint(7+len(c.kinds))), append(slices.Clone(events), extra)...))
				_, other, _ := answers("m-2", "m-1", value(c.state, ids), events...)
				if _, err := identifierRefusalBuildFixture(compareWToB, other, seeds, identifierWToBFixture{}); err == nil || !strings.Contains(err.Error(), `B's answer names message "m-2", but the write created [m-1]`) {
					t.Errorf("an answer naming another message than the one its write minted: got %v, want an error naming m-2", err)
				}
			})
		}
	})
}

// TestIdentifierV1SubscriberRemovalSeedsBindBsRecordedWindow holds the seeds of the v1 subscriber
// removals to B's window as the final run at H 3d119549 recorded it (r02-delete-patch-1 and -2 for
// the act rows, r01-other-1 for the actor rows' own session): B answers 204 with no body and adds
// subscription.remove_requested, then subscription.removed. Refusal-build takes the seeds, binds
// the predicted event to the subscription.removed row alone, and predicts the removed session
// routed for a person's removal of another session, and no item for a session's removal of its
// own. A window without subscription.removed fails naming the kind.
func TestIdentifierV1SubscriberRemovalSeedsBindBsRecordedWindow(t *testing.T) {
	t.Parallel()
	const own = "sess-ord-8d5e7d31"
	actor := &actorRowCase{actorID: own}
	act := func(pattern string) *identifierRecipientSeeds {
		return actRowRecipientSeeds(identifierInventoryEntry{Method: http.MethodDelete, Pattern: pattern})
	}
	routed := []expectedRecipientItem{{Kind: "session", ID: actRowSubscriberTarget, State: "routed"}}
	for _, c := range []struct {
		name, pattern, path string
		seeds               *identifierRecipientSeeds
		items               []expectedRecipientItem
	}{
		{"act-row/issue", "/api/v1/issues/{key}/subscribers/{session_id}", "/api/v1/issues/A54-1/subscribers/" + actRowSubscriberTarget,
			act("/api/v1/issues/{key}/subscribers/{session_id}"), routed},
		{"act-row/document", "/api/v1/artifacts/{id}/subscribers/{session_id}", "/api/v1/artifacts/d-1/subscribers/" + actRowSubscriberTarget,
			act("/api/v1/artifacts/{id}/subscribers/{session_id}"), routed},
		{"actor-row/issue", "/api/v1/issues/{key}/subscribers/{session_id}", "/api/v1/issues/AR40AAC8EC-1/subscribers/" + own,
			actor.recipientSeeds(true, "subscription.removed"), nil},
		{"actor-row/document", "/api/v1/artifacts/{id}/subscribers/{session_id}", "/api/v1/artifacts/d-1/subscribers/" + own,
			actor.recipientSeeds(false, "subscription.removed"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			removal := func(rows ...r4TableRow) identifierObservedAnswer {
				b := wtobTestAnswer(1, http.StatusNoContent, "", wtobTestHeaders("Deprecation", []string{"@1795824000"}, "Vary", wtobVaryMergedPrefer))
				b.Method, b.Sent = http.MethodDelete, &identifierSentRequest{Method: http.MethodDelete, Pattern: c.pattern, Path: c.path}
				b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": rows}, nil)
				return b
			}
			requested := wtobTestEvent(30, "subscription.remove_requested", map[string]any{"pending": true})
			removed := wtobTestEvent(31, "subscription.removed", map[string]any{"pending": false, "request_event_id": json.Number("30")})
			b := removal(requested, removed)
			fixture, err := identifierRefusalBuildFixture(compareWToB, b, c.seeds, identifierWToBFixture{})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := fixture.Predicted[""]; !ok {
				t.Fatalf("refusal-build must take the seeds of %s", c.pattern)
			}
			want, err := wtobPredictedWant(&identifierWToBCase{B: b, Fixture: fixture})
			if err != nil || !want.Known || fmt.Sprint(want.EventIDs) != "[31]" || fmt.Sprint(want.Items) != fmt.Sprint(c.items) {
				t.Errorf("got %+v, %v; want subscription.removed alone and items %+v", want, err, c.items)
			}
			if _, err := wtobPredictedWant(&identifierWToBCase{B: removal(requested), Fixture: fixture}); err == nil || !strings.Contains(err.Error(), "subscription.removed") {
				t.Errorf("a window without subscription.removed must fail naming it, got %v", err)
			}
		})
	}
}

// TestIdentifierActRowRewriteRunHoldsWB52ToItsScript drives refusal-build's W-to-B comparison
// (identifierRefusalBuildFixture with the rewrite case's scripted run, as compareWarningAnswer
// gives it, then identifierWarningComparison) of a rewrite case's ask_rewrites row. The stand-in's
// scripted reply holds no question, so the run is predicted failed (actRowRewriteOutcome), and B's
// failed row, its model aid times and draft null and its heartbeat its start, compares equal under
// WB-52; a rewritten row, a failed row holding a time or a draft, and the same row with no scripted
// run each fail.
func TestIdentifierActRowRewriteRunHoldsWB52ToItsScript(t *testing.T) {
	t.Parallel()
	if got := actRowRewriteOutcome(actRowRewriteReply); got != "failed" {
		t.Fatalf("the stand-in's scripted reply holds no question, so its run must be predicted failed, got %s", got)
	}
	if got := actRowRewriteOutcome(`{"kind":"ask","body":"Which option should proceed?"}`); got != "rewritten" {
		t.Fatalf("a reply with a question must be predicted rewritten, got %s", got)
	}
	const pattern, path = "/api/v2/asks/{id}/rewrites", "/api/v2/asks/a-1/rewrites"
	inbox := `{"kind":"person","id":"` + idRefPersonEmail + `","state":"inbox"}`
	rewriting := wtobTestEvent(7, "ask.rewriting", map[string]any{"id": "a-1"})
	seeds := actRowRecipientSeeds(identifierInventoryEntry{Method: http.MethodPost, Pattern: pattern, Branch: "person-token"})
	judge := func(run *identifierWToBRewriteRun, wImage, bImage map[string]any) identifierComparisonResult {
		t.Helper()
		req := identifierBuiltRequest{Method: http.MethodPost, Path: path, Body: `{}`, RewriteRun: run}
		sent := &identifierSentRequest{Method: http.MethodPost, Pattern: pattern, Path: path, ContentType: "application/json", Body: []byte(req.Body)}
		side := func(i int, image map[string]any, body string) identifierObservedAnswer {
			a := wtobTestAnswer(i, http.StatusOK, body, nil)
			a.Method = http.MethodPost
			a.RequestEffects = wtobTestDelta(i, map[string][]r4TableRow{
				"events":       {rewriting},
				"ask_rewrites": {wtobFxRow("ask_id=a-1", "added", nil, image)},
			}, nil)
			return a
		}
		w := side(0, wImage, `{"id":"x-1","started":true}`+"\n")
		b := side(1, bImage, `{"id":"x-1","started":true,"write_recipients":{"known":false,"items":[`+inbox+`],"event_ids":[7]}}`+"\n")
		b.Sent = sent
		fixture, err := identifierRefusalBuildFixture(compareWToB, b, seeds, identifierWToBFixture{RewriteRun: req.RewriteRun})
		if err != nil {
			t.Fatal(err)
		}
		return identifierWarningComparison(compareWToB, "refusal-build/r02-post-api-v2-asks-id-rewrites-q-session-person-token/ordinary", w, b, req, req, nil, fixture,
			newIdentifierIDBinder(), nil, identifierEffectConfig{})
	}
	scripted := &identifierWToBRewriteRun{Outcome: actRowRewriteOutcome(actRowRewriteReply)}
	started, finished := wtobTestWindows[1].Start.Add(100*time.Millisecond).Format(time.RFC3339Nano), wtobTestWindows[1].Start.Add(time.Second).Format(time.RFC3339Nano)
	row := func(state string, times ...any) map[string]any {
		image := map[string]any{"ask_id": "a-1", "state": state, "started_at": started, "finished_at": finished}
		if len(times) == 2 {
			image["first_text_at"], image["refined_at"], image["draft"], image["heartbeat_at"] = times[0], times[1], nil, started
		}
		return image
	}
	if res := judge(scripted, row("failed"), row("failed", nil, nil)); !res.Equal {
		t.Fatalf("the scripted failed run's row must compare equal under WB-52: %v", res.Differences)
	}
	failsNaming := func(what, want string, res identifierComparisonResult) {
		t.Helper()
		if res.Equal || !strings.Contains(strings.Join(res.Differences, "\n"), want) {
			t.Errorf("%s: must fail naming %q: equal=%t %v", what, want, res.Equal, res.Differences)
		}
	}
	failsNaming("a rewritten row where the stand-in scripts a failed run", "WB-52",
		judge(scripted, row("rewritten"), row("rewritten", finished, nil)))
	failsNaming("a failed row holding a time", "WB-52", judge(scripted, row("failed"), row("failed", finished, nil)))
	drafted := row("failed", nil, nil)
	drafted["draft"] = "Which option should proceed?"
	failsNaming("a failed row holding a draft", "WB-52", judge(scripted, row("failed"), drafted))
	failsNaming("the row with no scripted run", "first_text_at unexpected member on right", judge(nil, row("failed"), row("failed", nil, nil)))
}

// TestActRowRewriteSideQuestionFailsByName holds the rewrite case's input-side check to its row: a
// run that ended with no side question passes, and one whose writer a stand-in listener registered
// with btw, so that its row holds the question's message, fails naming the ask, the message, the
// writer and the refine wait a case that sends one adds first.
func TestActRowRewriteSideQuestionFailsByName(t *testing.T) {
	t.Parallel()
	if err := actRowRewriteSideQuestion("a-1", nil); err != nil {
		t.Fatalf("a run that sent no side question must pass, got %v", err)
	}
	sent := "5f0c2a14-8a3e-4d4b-9f7e-0c1d2e3f4a5b"
	err := actRowRewriteSideQuestion("a-1", &sent)
	if err == nil {
		t.Fatal("a run that sent a side question must fail")
	}
	for _, want := range []string{"ask a-1", "side question " + sent, "writer " + idRefSharedAgentSess, "ask_rewrites.refined_at", "sideQuestionWait"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure must name %q, got %v", want, err)
		}
	}
}

// actRowOwnProject makes the person the owner of project, whose access its owner changes
// (mayChangeAccess, api/project_access.go:139-155 at d00d0711); the project's create, through a
// personal token, names no owner of its own.
func actRowOwnProject(t *testing.T, env *identifierCaseEnv, project string) {
	t.Helper()
	if _, err := env.Stack.Pool.Exec(context.Background(), `UPDATE projects SET owner = $2 WHERE key = $1`, project, idRefPersonEmail); err != nil {
		t.Fatalf("%s make the person the owner of %s: %v", env.Stack.Role, project, err)
	}
}

// actRowSeedGoingRun is a run the person queued with their own sign-in, which their tokens stop
// (callGoingRun, api/going_run_stream.go:267-278 at d00d0711). W serves no run and answers the
// create 404, so a case of W names a run no build holds.
func actRowSeedGoingRun(t *testing.T, env *identifierCaseEnv) string {
	t.Helper()
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v2/going-runs",
		actRowJSON(map[string]any{"words": fmt.Sprintf("Which way does seeded run %d go?", env.Seq)}))
	if strings.HasPrefix(env.Stack.Role, "W") && ans.status == http.StatusNotFound {
		return actRowStepID("going-run", "", env.Seq)
	}
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed the person's run: status=%d body=%s", env.Stack.Role, ans.status, string(ans.body))
	}
	var run struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &run); err != nil || run.ID == "" {
		t.Fatalf("%s read the seeded run: %v (%s)", env.Stack.Role, err, string(ans.body))
	}
	return run.ID
}
