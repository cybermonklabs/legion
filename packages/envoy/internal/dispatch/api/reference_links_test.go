package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnUploadKeepsAReferenceStyleLink(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	const (
		content = "See [text][ref].\n\n[ref]: https://example.com/a\n"
		stored  = "See [text](https://example.com/a).\n"
		address = "https://example.com/a"
	)
	type markdownAnswer struct {
		Markdown string `json:"markdown"`
	}
	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"

	upload := dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]string{"name": "links.md", "content": content}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("the upload answers %d %s, want 201", upload.Code, upload.Body)
	}
	if compared := storedMarkdown(content); compared != stored {
		t.Errorf("the search for duplicates compares %q, want the text the upload stores", compared)
	}
	id := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, upload).Artifact.ID
	text := treesRequest(t, handler, "/api/v1/artifacts/"+id+"/text", true)
	if got := decodeBody[markdownAnswer](t, text).Markdown; got != stored {
		t.Fatalf("the document stores %q, want %q", got, stored)
	}
	requireLinkInTree(t, text, "markdown_tree", "text", address)

	body, err := json.Marshal(map[string]string{"body": content})
	if err != nil {
		t.Fatal(err)
	}
	post := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", bytes.NewReader(body))
	post.Header.Set("Content-Type", "application/json")
	post.Header.Set("X-Dispatch-User", "alice")
	post.Header.Set("Dispatch-Trees", "1")
	comment := httptest.NewRecorder()
	handler.ServeHTTP(comment, post)
	if comment.Code != http.StatusCreated {
		t.Fatalf("the comment answers %d %s, want 201", comment.Code, comment.Body)
	}
	requireLinkInTree(t, comment, "body_tree", "text", address)

	roundTrip := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{"markdown": content}, "alice")
	if roundTrip.Code != http.StatusOK || decodeBody[markdownAnswer](t, roundTrip).Markdown != stored {
		t.Fatalf("the round-trip route answers %d %s, want 200 and %q", roundTrip.Code, roundTrip.Body, stored)
	}

	replacement := dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "links.md", "content": content, "precondition": uploadBaseNamed(t, handler, artifacts, "links.md"),
	}, "alice")
	if replacement.Code != http.StatusCreated {
		t.Fatalf("the replacement upload answers %d %s, want 201", replacement.Code, replacement.Body)
	}
	if got := decodeBody[markdownAnswer](t, treesRequest(t, handler, "/api/v1/artifacts/"+id+"/text", false)).Markdown; got != stored {
		t.Fatalf("the document stores %q after the replacement upload, want %q", got, stored)
	}
}

func requireLinkInTree(t *testing.T, response *httptest.ResponseRecorder, field, text, address string) {
	t.Helper()
	raw, held := valueAt(t, response, field)
	if !held {
		t.Fatalf("the answer carries no %s: %s", field, response.Body)
	}
	type node struct {
		Text  string `json:"text"`
		Marks []struct {
			Type  string         `json:"type"`
			Attrs map[string]any `json:"attrs"`
		} `json:"marks"`
		Content []json.RawMessage `json:"content"`
	}
	for unread := []json.RawMessage{raw}; len(unread) > 0; unread = unread[1:] {
		var read node
		if err := json.Unmarshal(unread[0], &read); err != nil {
			t.Fatalf("read %s: %v", unread[0], err)
		}
		for _, mark := range read.Marks {
			if read.Text == text && mark.Type == "link" && mark.Attrs["href"] == address {
				return
			}
		}
		unread = append(unread, read.Content...)
	}
	t.Fatalf("%s holds no link from %q to %s: %s", field, text, address, raw)
}
