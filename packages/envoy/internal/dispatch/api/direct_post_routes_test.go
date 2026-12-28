package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// directPostRule is how a route that takes a comment's or a message's id answers a post of a
// direct conversation, a rule of the closed list a direct post's routes keep.
type directPostRule string

const (
	// ruleSessionRead is a read by id: 400 SESSION_REQUIRED to a credential without the person
	// scope that names no session, 403 THREAD_FORBIDDEN to one that names a session outside the
	// conversation, and the post to the conversation's session and to a person.
	ruleSessionRead directPostRule = "the session rule of a read"
	// ruleRefusedWrite is every other write of the post through a comment route, the follow among
	// them: 409 NOT_AN_ISSUE_MESSAGE with no text of the post, and nothing stored.
	ruleRefusedWrite directPostRule = "a refused write"
	// ruleReply is an answer: the conversation's session's is taken, and a session outside it is
	// refused 403 REPLY_FORBIDDEN; on a carried post to a role no session owns, the role's live
	// holder's answer is taken, and sets the post's owner.
	ruleReply directPostRule = "the reply rule"
	// ruleRetry is a Retry, which the conversation's session and a person make, and on a carried
	// post no session owns the person scope alone, opening an attempt and appending no event.
	ruleRetry directPostRule = "a Retry"
	// ruleTake is the take, the conversation's session's alone, under a bearer credential; a post
	// no session owns is refused 409 COMMENT_HAS_NO_OWNER.
	ruleTake directPostRule = "the take"
	// ruleNotOnTheIssue is a read within an issue, which holds no direct post: 404 to everyone.
	ruleNotOnTheIssue directPostRule = "a read within an issue"
)

// directPostRoute is one route's row: its rule, and the body a call of it sends, nil for none, with
// the headers it needs. text marks a read whose 200 answer carries the post's words; the reads of
// its history, its corrections, its followers and its block index answer a fresh post with none.
type directPostRoute struct {
	rule   directPostRule
	body   func(text string) map[string]any
	header map[string]string
	text   bool
}

// answering is an answer to attempt 1 of the post's one mention, which the route reads where the
// body names no target.
func answering(text string) map[string]any {
	return map[string]any{"attempt": 1, "body": "An answer: " + text}
}

// directPostRoutes is every route of the table that takes the id of a comment or of a message,
// at each version and under each method, with its rule. A route the table serves and this list
// leaves out fails TestEveryCommentIDRouteActsOnADirectPostByItsRule.
var directPostRoutes = map[string]directPostRoute{
	"GET /api/v1/comments/{id}":                           {rule: ruleSessionRead, text: true},
	"GET /api/v2/comments/{id}":                           {rule: ruleSessionRead, text: true},
	"GET /api/v1/comments/{id}/blocks":                    {rule: ruleSessionRead},
	"GET /api/v1/comments/{id}/history":                   {rule: ruleSessionRead},
	"GET /api/v2/comments/{id}/body":                      {rule: ruleSessionRead, text: true},
	"GET /api/v2/comments/{id}/corrections":               {rule: ruleSessionRead},
	"GET /api/v2/comments/{id}/followers":                 {rule: ruleSessionRead},
	"GET /api/v1/comments/{id}/followers":                 {rule: ruleSessionRead},
	"PATCH /api/v1/comments/{id}":                         {rule: ruleRefusedWrite, body: func(string) map[string]any { return map[string]any{"body": "An edit."} }},
	"PATCH /api/v2/comments/{id}":                         {rule: ruleRefusedWrite, body: func(string) map[string]any { return map[string]any{"body": "An edit."} }},
	"PUT /api/v2/comments/{id}/body":                      {rule: ruleRefusedWrite, body: func(string) map[string]any { return map[string]any{"body": "An edit."} }, header: map[string]string{"If-Match": `"a-read"`}},
	"DELETE /api/v1/comments/{id}":                        {rule: ruleRefusedWrite},
	"DELETE /api/v2/comments/{id}":                        {rule: ruleRefusedWrite},
	"PUT /api/v2/comments/{id}/state":                     {rule: ruleRefusedWrite, body: func(string) map[string]any { return map[string]any{"state": "resolved"} }},
	"POST /api/v1/comments/{id}/accept":                   {rule: ruleRefusedWrite},
	"POST /api/v1/comments/{id}/reject":                   {rule: ruleRefusedWrite},
	"POST /api/v1/comments/{id}/resolve":                  {rule: ruleRefusedWrite},
	"POST /api/v1/comments/{id}/reopen":                   {rule: ruleRefusedWrite},
	"PUT /api/v1/comments/{id}/followers/{session_id}":    {rule: ruleRefusedWrite},
	"DELETE /api/v1/comments/{id}/followers/{session_id}": {rule: ruleRefusedWrite},
	"POST /api/v1/comments/{id}/reply":                    {rule: ruleReply, body: answering},
	"POST /api/v2/comments/{id}/replies":                  {rule: ruleReply, body: answering},
	"POST /api/v1/comments/{id}/direct-replies":           {rule: ruleReply, body: answering},
	"POST /api/v2/comments/{id}/direct-replies":           {rule: ruleReply, body: answering},
	"POST /api/v1/comments/{id}/deliveries": {rule: ruleRetry, body: func(string) map[string]any {
		return map[string]any{"delivery": "aside"}
	}},
	"POST /api/v2/comments/{id}/deliveries": {rule: ruleRetry, body: func(string) map[string]any {
		return map[string]any{"delivery": "aside"}
	}},
	"PUT /api/v1/comments/{id}/deliveries/{attempt}/state":   {rule: ruleTake, body: func(string) map[string]any { return map[string]any{"state": "accepted"} }},
	"PUT /api/v2/comments/{id}/deliveries/{attempt}/state":   {rule: ruleTake, body: func(string) map[string]any { return map[string]any{"state": "accepted"} }},
	"GET /api/v1/issues/{key}/messages/{id}":                 {rule: ruleNotOnTheIssue},
	"GET /api/v1/messages/{id}":                              {rule: ruleSessionRead, text: true},
	"GET /api/v2/messages/{id}":                              {rule: ruleSessionRead, text: true},
	"GET /api/v1/messages/{id}/blocks":                       {rule: ruleSessionRead},
	"GET /api/v1/messages/{id}/history":                      {rule: ruleSessionRead},
	"GET /api/v2/messages/{id}/corrections":                  {rule: ruleSessionRead},
	"PATCH /api/v1/messages/{id}":                            {rule: ruleRefusedWrite, body: func(string) map[string]any { return map[string]any{"body": "An edit."} }},
	"PATCH /api/v2/messages/{id}":                            {rule: ruleRefusedWrite, body: func(string) map[string]any { return map[string]any{"body": "An edit."} }},
	"DELETE /api/v1/messages/{id}":                           {rule: ruleRefusedWrite},
	"DELETE /api/v2/messages/{id}":                           {rule: ruleRefusedWrite},
	"POST /api/v1/messages/{id}/reply":                       {rule: ruleReply, body: answering},
	"POST /api/v2/messages/{id}/replies":                     {rule: ruleReply, body: answering},
	"POST /api/v1/messages/{id}/deliveries":                  {rule: ruleRetry, body: func(string) map[string]any { return map[string]any{"delivery": "aside"} }},
	"POST /api/v2/messages/{id}/deliveries":                  {rule: ruleRetry, body: func(string) map[string]any { return map[string]any{"delivery": "aside"} }},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": {rule: ruleTake, body: func(string) map[string]any { return map[string]any{} }},
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state":   {rule: ruleTake, body: func(string) map[string]any { return map[string]any{"state": "accepted"} }},
}

// directCaller is one of the four a direct post's route is called by: a credential without the
// person scope that names no session, one that names a session outside the conversation, one that
// names the conversation's session, and a person. The three without the person scope are the
// shared agent token, which proves no session and names one in the request: its session
// parameter, and the actor of a body.
type directCaller struct {
	name    string
	session string
	person  bool
}

var directCallers = []directCaller{
	{name: "a credential naming no session"},
	{name: "a session outside the conversation", session: outsideSession},
	{name: "the conversation's session", session: directSession},
	{name: "a person", person: true},
}

// directAnswer is what one caller is answered: status, where anyStatus2xx and anyStatus4xx stand
// for any of the class, and code, "" for any.
type directAnswer struct {
	status int
	code   string
}

const (
	anyStatus2xx = 2
	anyStatus4xx = 4
)

func (want directAnswer) holds(response *httptest.ResponseRecorder) bool {
	switch want.status {
	case anyStatus2xx:
		if response.Code < 200 || response.Code > 299 {
			return false
		}
	case anyStatus4xx:
		if response.Code < 400 || response.Code > 499 {
			return false
		}
	default:
		if response.Code != want.status {
			return false
		}
	}
	return want.code == "" || refusalCode(response.Body.Bytes()) == want.code
}

// directPostAnswers is what each of directCallers, in order, is answered under rule on a post S
// owns.
var directPostAnswers = map[directPostRule][4]directAnswer{
	ruleSessionRead:   {{400, "SESSION_REQUIRED"}, {403, "THREAD_FORBIDDEN"}, {200, ""}, {200, ""}},
	ruleRefusedWrite:  {{409, "NOT_AN_ISSUE_MESSAGE"}, {409, "NOT_AN_ISSUE_MESSAGE"}, {409, "NOT_AN_ISSUE_MESSAGE"}, {409, "NOT_AN_ISSUE_MESSAGE"}},
	ruleReply:         {{anyStatus4xx, ""}, {403, "REPLY_FORBIDDEN"}, {anyStatus2xx, ""}, {403, "REPLY_FORBIDDEN"}},
	ruleRetry:         {{anyStatus4xx, ""}, {403, "THREAD_FORBIDDEN"}, {anyStatus2xx, ""}, {anyStatus2xx, ""}},
	ruleTake:          {{anyStatus4xx, ""}, {403, "ACCEPT_FORBIDDEN"}, {anyStatus2xx, ""}, {403, "ACCEPT_FORBIDDEN"}},
	ruleNotOnTheIssue: {{404, ""}, {404, ""}, {404, ""}, {404, ""}},
}

// ownerlessPostAnswers is what each caller is answered under rule on a carried post to directRole
// that no session owns, read by the person scope alone; the conversation's session of
// directCallers is then S, the role's live holder, which answers the post (setting its owner) and
// reads it by id only once it owns it.
var ownerlessPostAnswers = map[directPostRule][4]directAnswer{
	ruleSessionRead:   {{400, "SESSION_REQUIRED"}, {403, "THREAD_FORBIDDEN"}, {403, "THREAD_FORBIDDEN"}, {200, ""}},
	ruleRefusedWrite:  directPostAnswers[ruleRefusedWrite],
	ruleReply:         {{anyStatus4xx, ""}, {403, "REPLY_FORBIDDEN"}, {anyStatus2xx, ""}, {403, "REPLY_FORBIDDEN"}},
	ruleRetry:         {{anyStatus4xx, ""}, {403, "THREAD_FORBIDDEN"}, {403, "THREAD_FORBIDDEN"}, {anyStatus2xx, ""}},
	ruleTake:          {{anyStatus4xx, ""}, {409, "COMMENT_HAS_NO_OWNER"}, {409, "COMMENT_HAS_NO_OWNER"}, {403, "ACCEPT_FORBIDDEN"}},
	ruleNotOnTheIssue: directPostAnswers[ruleNotOnTheIssue],
}

// TestEveryCommentIDRouteActsOnADirectPostByItsRule: every route of the table whose {id} the table
// names a comment's or a message's, under each method and at each version, is a row of
// directPostRoutes, which names its rule, and each row, called on a post of a direct conversation
// four ways (directCallers), answers by its rule: a read by the session rule, an answer by the
// reply rule, a Retry and the take by the conversation, and every other write refused with no
// text. Each row is called again on a carried post to a role that no session owns, which the
// person scope alone reads, and an id prefix of each post is answered by the same rule as the
// whole id, or as no id at all where the caller may not read the post. Every refusal holds none of
// the post's text, and a refused write stores nothing. A route the table serves and the list leaves
// out fails.
func TestEveryCommentIDRouteActsOnADirectPostByItsRule(t *testing.T) {
	t.Parallel()
	served := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if route.IDs != nil && (route.IDs.Kind == "comment" || route.IDs.Kind == "message") {
			served[route.Method+" "+route.Pattern] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(served)) {
		if _, listed := directPostRoutes[name]; !listed {
			t.Errorf("%s takes the id of a comment or a message, and directPostRoutes names no rule of it", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(directPostRoutes)) {
		if !served[name] {
			t.Errorf("directPostRoutes names %s, which the table does not serve as a route of a comment's or a message's id", name)
		}
	}
	rig := newDirectPostRig(t)
	for _, kind := range []struct {
		name    string
		answers map[directPostRule][4]directAnswer
		post    func(t *testing.T, text string) string
	}{
		{"a post S owns", directPostAnswers, func(t *testing.T, text string) string { return rig.post(t, "v1", directSession, text) }},
		{"a carried role post no session owns", ownerlessPostAnswers, rig.ownerlessRolePost},
	} {
		t.Run(kind.name, func(t *testing.T) {
			for _, name := range slices.Sorted(maps.Keys(directPostRoutes)) {
				row := directPostRoutes[name]
				t.Run(string(row.rule)+" "+strings.ReplaceAll(name, "/", "."), func(t *testing.T) {
					text := directText("A post of " + name)
					post := kind.post(t, text)
					method, pattern, _ := strings.Cut(name, " ")
					for index, caller := range directCallers {
						before := directPostState(t, rig, post)
						response := rig.callAs(t, caller, method, directPath(pattern, post, rig.issue), row, text)
						want := kind.answers[row.rule][index]
						if !want.holds(response) {
							t.Errorf("%s: status=%d body=%s, want %d %s", caller.name, response.Code, response.Body.String(), want.status, want.code)
						}
						if response.Code >= 400 {
							if strings.Contains(response.Body.String(), text) {
								t.Errorf("%s: the refusal holds the post's text: %s", caller.name, response.Body.String())
							}
							if method != http.MethodGet {
								if after := directPostState(t, rig, post); after != before {
									t.Errorf("%s: the refused %s wrote:\nbefore %s\nafter  %s", caller.name, name, before, after)
								}
							}
						}
						if method == http.MethodGet && response.Code == http.StatusOK && row.text && !strings.Contains(response.Body.String(), text) {
							t.Errorf("%s: the read answers 200 without the post's text: %s", caller.name, response.Body.String())
						}
					}
				})
			}
			t.Run("the blocks beside the post", func(t *testing.T) {
				text := directText("A post read with its blocks")
				post := kind.post(t, text)
				for _, read := range []string{"/api/v2/comments/", "/api/v2/messages/"} {
					for index, caller := range directCallers {
						response := rig.callAs(t, caller, http.MethodGet, read+post+"?include=blocks", directPostRoute{rule: ruleSessionRead}, text)
						if want := kind.answers[ruleSessionRead][index]; !want.holds(response) {
							t.Errorf("%s of %s: status=%d body=%s, want %d %s", read, caller.name, response.Code, response.Body.String(), want.status, want.code)
						}
						if response.Code == http.StatusOK && !strings.Contains(response.Body.String(), `"blocks":`) {
							t.Errorf("%s of %s: the read answers 200 without the blocks it asked for: %s", read, caller.name, response.Body.String())
						}
					}
				}
			})
			t.Run("an id prefix", func(t *testing.T) {
				text := directText("A post read by a prefix")
				post := kind.post(t, text)
				answers := kind.answers[ruleSessionRead]
				if kind.name != "a post S owns" {
					// A caller that may not read the post by its prefix is answered as one that
					// names no post at all: an open viewer and a session alike.
					answers = [4]directAnswer{{404, "COMMENT_NOT_FOUND"}, {404, "COMMENT_NOT_FOUND"}, {404, "COMMENT_NOT_FOUND"}, {200, ""}}
				}
				for index, caller := range directCallers {
					response := rig.callAs(t, caller, http.MethodGet, "/api/v2/comments/"+post[:13], directPostRoute{rule: ruleSessionRead}, text)
					if want := answers[index]; !want.holds(response) {
						t.Errorf("%s: status=%d body=%s, want %d %s", caller.name, response.Code, response.Body.String(), want.status, want.code)
					}
					if response.Code >= 400 && strings.Contains(response.Body.String(), text) {
						t.Errorf("%s: the refusal holds the post's text: %s", caller.name, response.Body.String())
					}
				}
			})
		})
	}
}

// directPath is pattern with post as its {id}, issue as its {key}, attempt 1 and T as the session
// a follow names.
func directPath(pattern, post, issue string) string {
	return strings.NewReplacer("{id}", post, "{key}", issue, "{attempt}", "1", "{session_id}", outsideSession).Replace(pattern)
}

// callAs calls path as caller: a person at a browser, or the shared agent token naming the
// caller's session in the session parameter and as the body's actor.
func (rig *directPostRig) callAs(t *testing.T, caller directCaller, method, path string, row directPostRoute, text string) *httptest.ResponseRecorder {
	t.Helper()
	var body map[string]any
	if row.body != nil {
		body = row.body(text)
	}
	var request *http.Request
	if caller.person {
		request = newDispatchRequest(t, method, path, body, "alice")
	} else {
		if caller.session != "" {
			separator := "?"
			if strings.Contains(path, "?") {
				separator = "&"
			}
			path += separator + "session=" + caller.session
			if body != nil {
				body["actor"] = sessionActorOf(caller.session)
			}
		}
		request = newDispatchRequest(t, method, path, body, "")
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	for key, value := range row.header {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

// directPostState is everything a write of post could change, as one line: its row, its
// attempts, its mentions, the comments that answer it and the follows of its thread.
func directPostState(t *testing.T, rig *directPostRig, post string) string {
	t.Helper()
	var state string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select concat_ws(' | ',
			(select row(c.body, c.edited_at, c.deleted_at, c.resolved, c.direct_session_id, c.suggestion)::text from comments c where c.id = $1),
			(select string_agg(row(d.target, d.attempt, d.state, d.session_id, d.accepted_at)::text, ',' order by d.target, d.attempt) from comment_deliveries d where d.comment_id = $1),
			(select string_agg(m.target, ',' order by m.target) from comment_mentions m where m.comment_id = $1),
			(select count(*)::text from comments r where r.reply_to = $1 or r.answers = $1),
			(select count(*)::text from comment_thread_follows f where f.comment_id = $1))`, post).Scan(&state); err != nil {
		t.Fatalf("read what the writes of %s could change: %v", post, err)
	}
	return state
}
