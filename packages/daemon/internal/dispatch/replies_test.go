package dispatch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestAnAnswerIsPostedAsTheAgentsSession(t *testing.T) {
	const tester, architect = `{"kind":"session","id":"ses_tester"}`, `{"kind":"session","id":"ses_architect"}`
	bodies := map[string]string{
		"/api/v2/messages/m-1/replies":        `{"attempt":2,"body":"Plum.","actor":` + tester + `}`,
		"/api/v2/comments/c-1/replies":        `{"target":"role:legion-legion-legion-9-tester","attempt":1,"body":"Pear.","actor":` + tester + `}`,
		"/api/v2/issues/LEGION-9/comments":    `{"body":"Fig.","ask_id":"a-1","actor":` + architect + `}`,
		"/api/v2/issues/LEGION-10/comments":   `{"body":"Kiwi.","reply_to":"c-6","actor":` + tester + `}`,
		"/api/v2/comments/c-7/direct-replies": `{"actor":` + tester + `,"attempt":2,"target":"session:ses_tester","body":"Quince."}`,
	}
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s with the content type %q, want POST and application/json", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != bodies[r.URL.Path] {
			t.Errorf("%s sent the body\n%s\nwant\n%s (%v)", r.URL.Path, body, bodies[r.URL.Path], err)
		}
		status := http.StatusCreated
		if slices.Contains(got, r.URL.Path) {
			status = http.StatusOK
		}
		got = append(got, r.URL.Path)
		writeJSONStatus(t, w, status, map[string]any{"id": "reply"})
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil), WritesAs("legion-daemon:LEGION"))
	ctx := context.Background()
	if err := client.ReplyToMessage(ctx, "m-1", "session:ses_tester", 2, "ses_tester", "Plum."); err != nil {
		t.Fatal(err)
	}
	if err := client.ReplyToComment(ctx, "c-1", "role:legion-legion-legion-9-tester", 1, "ses_tester", "Pear."); err != nil {
		t.Fatal(err)
	}
	if err := client.ReplyOnAsk(ctx, "LEGION-9", "a-1", "ses_architect", "Fig."); err != nil {
		t.Fatal(err)
	}
	if err := client.ReplyInThread(ctx, "LEGION-10", "c-6", "ses_tester", "Kiwi."); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := client.ReplyToDirectPost(ctx, "c-7", "session:ses_tester", 2, "ses_tester", "Quince."); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 6 {
		t.Fatalf("routes called = %v, want all five, the direct reply twice", got)
	}
}

func TestAnAnswerToAMessageGoesToItsCommentOnlyWhereTheAddressEnded(t *testing.T) {
	const message, comment = "/api/v2/messages/m-1/replies", "/api/v2/comments/m-1/replies"
	const agent = `"actor":{"kind":"session","id":"ses_tester"}`
	for _, tc := range []struct {
		name, target, code string
		status             int
		commentStatus      int
		asked              []string
		fails              string
		refusal            int
	}{
		{name: "a message that Dispatch takes the answer of", target: "session:ses_tester", status: http.StatusCreated, asked: []string{message}},
		{name: "an address that ended, for a session", target: "session:ses_tester", status: http.StatusGone, code: "API_ROUTE_ENDED",
			commentStatus: http.StatusCreated, asked: []string{message, comment}},
		{name: "an address that ended, for a role", target: "role:legion-legion-legion-9-tester", status: http.StatusGone, code: "API_ROUTE_ENDED",
			commentStatus: http.StatusCreated, asked: []string{message, comment}},
		{name: "an address that ended, and a comment that refuses the answer", target: "session:ses_tester", status: http.StatusGone, code: "API_ROUTE_ENDED",
			commentStatus: http.StatusForbidden, asked: []string{message, comment}, fails: "refused the comment", refusal: http.StatusForbidden},
		{name: "an address that ended, for a message whose target is not known", status: http.StatusGone, code: "API_ROUTE_ENDED",
			asked: []string{message}, fails: "answer Dispatch message m-1 as a comment: the message's event names no target", refusal: http.StatusGone},
		{name: "a message that Dispatch does not have", target: "session:ses_tester", status: http.StatusNotFound, code: "MESSAGE_NOT_FOUND",
			asked: []string{message}, fails: "refused the message", refusal: http.StatusNotFound},
		{name: "a session that may not answer", target: "session:ses_tester", status: http.StatusForbidden, code: "REPLY_FORBIDDEN",
			asked: []string{message}, fails: "refused the message", refusal: http.StatusForbidden},
		{name: "a Dispatch that failed", target: "session:ses_tester", status: http.StatusInternalServerError, code: "INTERNAL",
			asked: []string{message}, fails: "refused the message", refusal: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := map[string]string{
				message: `{"attempt":2,"body":"Plum.",` + agent + `}`,
				comment: `{"target":"` + tc.target + `","attempt":2,"body":"Plum.",` + agent + `}`,
			}
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				asked = append(asked, r.URL.Path)
				if body, err := io.ReadAll(r.Body); r.Method != http.MethodPost || err != nil || string(body) != bodies[r.URL.Path] {
					t.Errorf("%s %s sent the body\n%s\nwant a POST of\n%s (%v)", r.Method, r.URL.Path, body, bodies[r.URL.Path], err)
				}
				status, code, refused := tc.status, tc.code, "refused the message"
				if r.URL.Path == comment {
					status, code, refused = tc.commentStatus, "REPLY_FORBIDDEN", "refused the comment"
				}
				if status == http.StatusCreated {
					writeJSONStatus(t, w, status, map[string]any{"id": "reply"})
					return
				}
				writeJSONStatus(t, w, status, map[string]string{"code": code, "error": refused})
			}))
			defer server.Close()
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
			err := client.ReplyToMessage(context.Background(), "m-1", tc.target, 2, "ses_tester", "Plum.")
			if !slices.Equal(asked, tc.asked) {
				t.Errorf("addresses asked = %v, want %v", asked, tc.asked)
			}
			if tc.fails == "" {
				if err != nil {
					t.Fatalf("the answer = %v, want it stored", err)
				}
				return
			}
			var refusal *Error
			if err == nil || !strings.Contains(err.Error(), tc.fails) || !errors.As(err, &refusal) || refusal.Status != tc.refusal {
				t.Fatalf("the answer = %v, want %q with Dispatch's %d", err, tc.fails, tc.refusal)
			}
		})
	}
}

func TestAnAskReadsWithItsAuthorAndReplies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v2/asks/a-1?include=thread" {
			t.Fatalf("request = %s %s, want GET /api/v2/asks/a-1?include=thread", r.Method, r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"a-1","issue_key":"LEGION-9","author":{"kind":"session","id":"ses_architect"},"question":"Which?",` +
			`"thread":{"replies":[{"id":"c-1","author":{"kind":"user","id":"p@example.com"},"body":"Why?"}],"edits":[],"answers":[],"followers":[]}}`))
	}))
	defer server.Close()
	ask, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).AskThread(context.Background(), "a-1")
	if err != nil {
		t.Fatal(err)
	}
	if ask.ID != "a-1" || ask.IssueKey == nil || *ask.IssueKey != "LEGION-9" || ask.Author != (Actor{"session", "ses_architect"}) ||
		len(ask.Replies) != 1 || ask.Replies[0].Body != "Why?" || ask.Replies[0].Author.Kind != "user" {
		t.Fatalf("ask = %+v", ask)
	}
}

func TestACommentReadsWithItsThread(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/comments/c-1" {
			t.Fatalf("request = %s %s, want GET /api/v2/comments/c-1", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c-1","issue_key":"LEGION-9","artifact_id":null,"author":{"kind":"session","id":"ses_tester"},` +
			`"body":"Tested: plum.","reply_to":null,"answers":null,"ask_id":null,"created_at":"2026-10-26T12:00:00.123456Z","mentions":[],"body_tree":{},` +
			`"replies":[{"id":"c-2","author":{"kind":"user","id":"p@example.com"},"body":"Why plum?","reply_to":"c-1","answers":"c-1",` +
			`"created_at":"2026-10-26T12:01:00Z"},{"id":"c-3","author":{"kind":"session","id":"ses_reviewer"},"body":"Because.",` +
			`"reply_to":"c-1","answers":"c-2","created_at":"2026-10-26T12:02:00Z"}]}`))
	}))
	defer server.Close()
	thread, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).Thread(context.Background(), "c-1")
	if err != nil {
		t.Fatal(err)
	}
	want := Thread{
		Root: Comment{ID: "c-1", Author: Actor{"session", "ses_tester"}, Body: "Tested: plum."},
		Replies: []Comment{
			{ID: "c-2", Author: Actor{"user", "p@example.com"}, Body: "Why plum?"},
			{ID: "c-3", Author: Actor{"session", "ses_reviewer"}, Body: "Because."},
		},
	}
	if !reflect.DeepEqual(thread, want) {
		t.Fatalf("thread = %+v\nwant %+v", thread, want)
	}
}
