package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// flushRecorder records how much of the body had been written at each flush.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushedAt []int
}

func (r *flushRecorder) Flush() { r.flushedAt = append(r.flushedAt, r.Body.Len()) }

func decodedJSON(t *testing.T, what string, body []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("%s is no JSON document: %v\n%s", what, err, body)
	}
	return value
}

// The comment list of the thread an Inbox landing opens, where it holds landingLaterMinBytes or
// more, is written last, after a line break and a flush: the page draws its first row from what
// comes before it. The body stays the document WriteJSON writes, members aside, so every reader
// of the whole body reads the same answer. A shorter list is written in place, byte for byte as
// WriteJSON writes it, so the page parses it with the rest and draws the thread with its first row.
func TestTheLandingWritesTheOpenedThreadsCommentsLastAfterAFlush(t *testing.T) {
	t.Parallel()
	key, opened := "LAND-1", "reply:thread-1"
	comments := []string{`{"id":"c1","body":"cites LAND-2 \u003cb\u003e"}`}
	for size := len(comments[0]) + 2; size < landingLaterMinBytes; size += len(comments[len(comments)-1]) + 1 {
		comments = append(comments, fmt.Sprintf(`{"id":"c%d","body":"one of the owner's many comments"}`, len(comments)+1))
	}
	list := "[" + strings.Join(comments, ",") + "]"
	if len(list) < landingLaterMinBytes {
		t.Fatalf("the list holds %d bytes, want at least landingLaterMinBytes (%d)", len(list), landingLaterMinBytes)
	}
	answer := landingResponse{
		Viewer: landingViewer{EventHead: "41", Kind: "user", Login: "alice"},
		Page: landingPage{
			Inbox: &landingInboxPage{
				Opened: &opened,
				OpenedReads: &landingInboxOpenedReads{
					IssueKey: &key,
					// As the comments route keeps it (encodeListAnswer): with the encoder's
					// trailing line break.
					Comments: json.RawMessage(list + "\n"),
				},
				Cited: &landingCited{Issues: []landingCitedIssue{}},
			},
			CredentialRequests: json.RawMessage(`{"requests":[]}`),
		},
	}
	whole := httptest.NewRecorder()
	WriteJSON(whole, http.StatusOK, answer)

	written := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	writeLanding(written, answer)
	body := written.Body.Bytes()
	if written.Code != http.StatusOK || written.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, type %q, want 200 application/json", written.Code, written.Header().Get("Content-Type"))
	}
	if got, want := decodedJSON(t, "the landing", body), decodedJSON(t, "WriteJSON's landing", whole.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("the landing reads\n%s\nwant the document WriteJSON writes\n%s", body, whole.Body.Bytes())
	}

	head, rest, found := bytes.Cut(bytes.TrimRight(body, "\n"), []byte("\n"))
	if !found || bytes.Contains(rest, []byte("\n")) {
		t.Fatalf("the landing holds %d inner line breaks, want one before the comments:\n%s", bytes.Count(bytes.TrimRight(body, "\n"), []byte("\n")), body)
	}
	closers := strings.Repeat("}", len(landingLaterPath)+1)
	if want := `,"comments":` + list + closers; string(rest) != want {
		t.Fatalf("after the line break the landing writes\n%s\nwant\n%s", rest, want)
	}
	// What comes before the line break, closed, is the answer without the list.
	expected := decodedJSON(t, "WriteJSON's landing", whole.Body.Bytes()).(map[string]any)
	reads := expected["page"].(map[string]any)["inbox"].(map[string]any)["opened_reads"].(map[string]any)
	delete(reads, "comments")
	if got := decodedJSON(t, "the landing's head", append(append([]byte{}, head...), closers...)); !reflect.DeepEqual(got, any(expected)) {
		t.Fatalf("the head, closed, reads %v\nwant the answer without the comments %v", got, expected)
	}
	if len(written.flushedAt) == 0 || written.flushedAt[0] < len(head)+1 || written.flushedAt[0] > len(body)-len(list)-len(closers)-1 {
		t.Fatalf("flushes at %v of %d bytes, want one after the head's %d bytes and the line break and before the list", written.flushedAt, len(body), len(head))
	}

	// A landing that carries no comment list, or a list under landingLaterMinBytes, is WriteJSON's,
	// byte for byte.
	short := json.RawMessage(`[{"id":"c1","body":"cites LAND-2 \u003cb\u003e"},{"id":"c2","body":"two"}]` + "\n")
	for name, reads := range map[string]*landingInboxOpenedReads{
		"no opened row":         nil,
		"no comments":           {IssueKey: &key},
		"a list under the size": {IssueKey: &key, Comments: short},
	} {
		answer.Page.Inbox.OpenedReads = reads
		plain, alone := httptest.NewRecorder(), httptest.NewRecorder()
		writeLanding(plain, answer)
		WriteJSON(alone, http.StatusOK, answer)
		if !bytes.Equal(plain.Body.Bytes(), alone.Body.Bytes()) {
			t.Errorf("%s: the landing writes\n%s\nwant WriteJSON's\n%s", name, plain.Body.Bytes(), alone.Body.Bytes())
		}
	}
}
