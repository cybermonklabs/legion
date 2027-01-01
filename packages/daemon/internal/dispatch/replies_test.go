package dispatch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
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
	if err := client.ReplyToMessage(ctx, "m-1", 2, "ses_tester", "Plum."); err != nil {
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
