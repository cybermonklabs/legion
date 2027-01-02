//go:build testhooks

package issuelists_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// TestALongFirstBlockLeavesInPartsOfOneGzipMember holds the answer of a list whose first block is long
// enough to encode and compress in parts at one time. Its plain body is the one that a list with a
// short first block writes in one part. Its gzip body is one member, since a browser ignores what
// follows the first one. An issue that does not encode, in the last part too, is refused with 500
// before the first byte.
func TestALongFirstBlockLeavesInPartsOfOneGzipMember(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const issues = 1300
	seedLongStreamIssues(t, database, "PARTS", issues)
	seedSmallPriority(t, database, "parts", "PARTS")
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Identity: apitest.HeaderIdentity(database)})
	read := func(filter, coding string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues?"+filter, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Accept-Encoding", coding)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	flushed := []byte{0, 0, 0xff, 0xff}
	for _, tc := range []struct {
		name, filter   string
		largest, parts int
	}{
		{"one block", "project=PARTS", 4000, 3},
		{"one block of a priority", "advances=parts", 4000, 3},
		{"two blocks of a priority", "advances=parts", 800, 6},
		{"a block too short for three parts", "advances=parts&open=true", 4000, 2},
	} {
		if tc.parts == 2 {
			if _, err := database.Pool.Exec(t.Context(), `update priority_members set status = 'done', closed_at = now() where issue_key in (select key from issues where number > 600)`); err != nil {
				t.Fatalf("close all but 600 issues: %v", err)
			}
		}
		setIssueStreamBlocks(served, 1, 100)
		whole := read(tc.filter, "identity").Body.Bytes()
		setIssueStreamBlocks(served, 50, tc.largest)
		if plain := read(tc.filter, "identity"); plain.Code != http.StatusOK || !bytes.Equal(plain.Body.Bytes(), whole) {
			t.Errorf("%s: status %d, a plain body of %d bytes that is not the %d of a list written in one part", tc.name, plain.Code, plain.Body.Len(), len(whole))
		}
		packed := read(tc.filter, "gzip")
		if coding := packed.Header().Get("Content-Encoding"); packed.Code != http.StatusOK || coding != "gzip" {
			t.Fatalf("%s: status %d with Content-Encoding %q, want 200 with gzip", tc.name, packed.Code, coding)
		}
		if got := bytes.Count(packed.Body.Bytes(), flushed) + 1; got != tc.parts {
			t.Errorf("%s: the gzip body holds %d parts, want %d", tc.name, got, tc.parts)
		}
		rest := bytes.NewReader(packed.Body.Bytes())
		member, err := gzip.NewReader(rest)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		member.Multistream(false)
		if text, err := io.ReadAll(member); err != nil || !bytes.Equal(text, whole) || rest.Len() != 0 {
			t.Errorf("%s: the first gzip member holds %d bytes (%v) with %d bytes behind it, want the %d bytes of the plain body and nothing behind", tc.name, len(text), err, rest.Len(), len(whole))
		}
	}

	if _, err := database.Pool.Exec(t.Context(), `update issues set created_at = '12000-01-01' where key = 'PARTS-1290'`); err != nil {
		t.Fatalf("give an issue a time that does not encode: %v", err)
	}
	for _, coding := range []string{"identity", "gzip"} {
		refused := read("project=PARTS", coding)
		if refused.Code != http.StatusInternalServerError || refused.Header().Get("Content-Encoding") != "" || bytes.Contains(refused.Body.Bytes(), []byte("PARTS-")) {
			t.Errorf("an issue of the last part that does not encode (%s): status %d, Content-Encoding %q, body %.200q, want 500 and no issue", coding, refused.Code, refused.Header().Get("Content-Encoding"), refused.Body.Bytes())
		}
	}
	issuestest.RequireStreamPoolClean(t, database, 0)
}
