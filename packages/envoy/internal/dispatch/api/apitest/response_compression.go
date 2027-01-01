//go:build testhooks

package apitest

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func Gunzip(tb testing.TB, compressed []byte) []byte {
	tb.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		tb.Fatalf("read the gzip header of %d bytes: %v", len(compressed), err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		tb.Fatalf("decompress the answer: %v", err)
	}
	if err := reader.Close(); err != nil {
		tb.Fatalf("close the gzip reader: %v", err)
	}
	return decoded
}

var commentSentences = []string{
	"The deploy waits on the migration, which waits on the backfill.",
	"Staging is green since the rollout began; production is not.",
	"I read the plan again and the second step reverses the first.",
	"Nothing in the log says which replica answered that request.",
	"The reviewer asked for the numbers before the branch merges.",
	"We counted 412 rows, of which nine carry no project at all.",
	"That path is only reached from the importer, never the page.",
}

func IssueWithComments(tb testing.TB, handler http.Handler, project string, comments int) string {
	tb.Helper()
	WriteAs(tb, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": project + " project"}, http.StatusCreated)
	created := WriteAs(tb, handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": project, "title": "Compression", "spec": "A spec"}, http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &issue); err != nil {
		tb.Fatalf("decode the created issue %s: %v", created.Body.String(), err)
	}
	var body strings.Builder
	for comment := range comments {
		body.Reset()
		for line := range 8 {
			fmt.Fprintf(&body, "%s (%d)\n", commentSentences[(comment+line)%len(commentSentences)], comment)
		}
		WriteAs(tb, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": body.String()}, http.StatusCreated)
	}
	return issue.Key
}

func WriteAs(tb testing.TB, handler http.Handler, method, target string, body any, want int) *httptest.ResponseRecorder {
	tb.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		tb.Fatalf("encode the body of %s %s: %v", method, target, err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want {
		tb.Fatalf("%s %s: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), want)
	}
	return response
}
