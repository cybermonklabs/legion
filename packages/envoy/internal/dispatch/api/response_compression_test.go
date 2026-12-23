package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
)

func answerUnder(tb testing.TB, handler http.Handler, target, encoding string) *httptest.ResponseRecorder {
	tb.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if encoding != "" {
		request.Header.Set("Accept-Encoding", encoding)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func gunzip(tb testing.TB, compressed []byte) []byte {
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

func issueWithComments(tb testing.TB, handler http.Handler, project string, comments int) string {
	tb.Helper()
	writeAs(tb, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": project + " project"}, http.StatusCreated)
	created := writeAs(tb, handler, http.MethodPost, "/api/v1/issues",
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
		writeAs(tb, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": body.String()}, http.StatusCreated)
	}
	return issue.Key
}

func writeAs(tb testing.TB, handler http.Handler, method, target string, body any, want int) *httptest.ResponseRecorder {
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

// If this test fails because it is brittle, delete it.
func TestAnAnswerIsGzippedForACallerThatTakesGzip(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	target := "/api/v1/issues/" + issueWithComments(t, handler, "GZIP", 4) + "/comments"

	plain := answerUnder(t, handler, target, "")
	if plain.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, plain.Code, plain.Body.String())
	}
	if got := plain.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("GET %s with no Accept-Encoding: Content-Encoding = %q, want none", target, got)
	}
	if plain.Body.Len() <= compressibleMinimum {
		t.Fatalf("GET %s answers %d bytes, which is under the %d this test must be above", target, plain.Body.Len(), compressibleMinimum)
	}

	compressed := answerUnder(t, handler, target, "gzip")
	if compressed.Code != plain.Code {
		t.Errorf("GET %s under gzip: status=%d, want %d", target, compressed.Code, plain.Code)
	}
	if got := compressed.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("GET %s under gzip: Content-Encoding = %q, want gzip", target, got)
	}
	if decoded := gunzip(t, compressed.Body.Bytes()); !bytes.Equal(decoded, plain.Body.Bytes()) {
		t.Errorf("GET %s under gzip decodes to %d bytes, want the %d bytes the same request is answered without the header", target, len(decoded), plain.Body.Len())
	}
	if compressed.Body.Len() >= plain.Body.Len() {
		t.Errorf("GET %s under gzip is %d bytes, want fewer than the %d it answers uncompressed", target, compressed.Body.Len(), plain.Body.Len())
	}
	for name, want := range plain.Header() {
		if name == "Content-Encoding" {
			continue
		}
		if got := compressed.Header().Values(name); strings.Join(got, ", ") != strings.Join(want, ", ") {
			t.Errorf("GET %s under gzip: %s = %v, want %v", target, name, got, want)
		}
	}
	for name := range compressed.Header() {
		if name != "Content-Encoding" && plain.Header().Values(name) == nil {
			t.Errorf("GET %s under gzip carries %s, which the uncompressed answer does not", target, name)
		}
	}
	if got := compressed.Header().Get("Content-Length"); got != "" {
		t.Errorf("GET %s under gzip: Content-Length = %q, want none on a compressed answer", target, got)
	}
}

func TestEveryAnswerCarriesNosniffAndAMediaType(t *testing.T) {
	t.Parallel()
	answers := []struct {
		name      string
		serve     http.HandlerFunc
		code      int
		mediaType string
	}{
		{
			name: "a handler that names its own type",
			serve: func(w http.ResponseWriter, _ *http.Request) {
				WriteJSON(w, http.StatusOK, map[string]any{"body": strings.Repeat("a stored text. ", 200)})
			},
			code:      http.StatusOK,
			mediaType: "application/json",
		},
		{
			name: "a handler that names none",
			serve: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("<" + strings.Repeat("markup a person wrote. ", 200)))
			},
			code:      http.StatusOK,
			mediaType: "application/octet-stream",
		},
		{
			name: "an answer with no body",
			serve: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			},
			code: http.StatusNoContent,
		},
	}
	for _, answer := range answers {
		for _, encoding := range []string{"", "gzip"} {
			caller := "a caller that takes gzip"
			if encoding == "" {
				caller = "a caller that takes none"
			}
			t.Run(answer.name+", "+caller, func(t *testing.T) {
				response := answerUnder(t, compressAnswers(answer.serve), "/", encoding)
				if response.Code != answer.code {
					t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), answer.code)
				}
				if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
					t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
				}
				got := response.Header().Get("Content-Type")
				if answer.mediaType == "" {
					if got != "" {
						t.Errorf("Content-Type = %q, want none on an answer with no body", got)
					}
					return
				}
				if !strings.HasPrefix(got, answer.mediaType) {
					t.Errorf("Content-Type = %q, want %s", got, answer.mediaType)
				}
			})
		}
	}
}

func TestOnlyAnAcceptEncodingThatTakesGzipIsAnsweredWithIt(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	target := "/api/v1/issues/" + issueWithComments(t, handler, "ENCO", 4) + "/comments"
	plain := answerUnder(t, handler, target, "").Body.Bytes()

	for _, test := range []struct {
		encoding string
		gzipped  bool
	}{
		{"", false},
		{"identity", false},
		{"deflate", false},
		{"br", false},
		{"gzip;q=0", false},
		{"gzip;q=0, *", false},
		{"*;q=0", false},
		{"gzip", true},
		{"GZIP", true},
		{"gzip, deflate, br", true},
		{"deflate;q=0.5, gzip;q=0.9", true},
		{"br;q=1.0, *;q=0.1", true},
	} {
		t.Run(test.encoding, func(t *testing.T) {
			answer := answerUnder(t, handler, target, test.encoding)
			if answer.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", answer.Code, answer.Body.String())
			}
			switch encoding := answer.Header().Get("Content-Encoding"); {
			case test.gzipped && encoding != "gzip":
				t.Fatalf("Content-Encoding = %q, want gzip", encoding)
			case !test.gzipped && encoding != "":
				t.Fatalf("Content-Encoding = %q, want none", encoding)
			}
			got := answer.Body.Bytes()
			if test.gzipped {
				got = gunzip(t, got)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("the answer under %q is not the answer without it: %d bytes against %d", test.encoding, len(got), len(plain))
			}
		})
	}
}

func TestAcceptsEncodingReadsEachCoding(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		header   string
		br, gzip bool
	}{
		{header: "br, gzip", br: true, gzip: true},
		{header: "gzip", br: false, gzip: true},
		{header: "br;q=0, gzip", br: false, gzip: true},
		{header: "*", br: true, gzip: true},
		{header: "identity", br: false, gzip: false},
		{header: "", br: false, gzip: false},
		{header: "gzip;q=0, *", br: true, gzip: false},
		{header: "*;q=0", br: false, gzip: false},
		{header: "BR;q=0.5", br: true, gzip: false},
		{header: "gzip, deflate, br, zstd", br: true, gzip: true},
	} {
		t.Run(test.header, func(t *testing.T) {
			if got := AcceptsEncoding(test.header, "br"); got != test.br {
				t.Errorf("AcceptsEncoding(%q, br) = %t, want %t", test.header, got, test.br)
			}
			if got := AcceptsEncoding(test.header, "gzip"); got != test.gzip {
				t.Errorf("AcceptsEncoding(%q, gzip) = %t, want %t", test.header, got, test.gzip)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerUnderTheThresholdIsNotCompressed(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const target = "/api/v1/issues/GONE-1"

	answer := answerUnder(t, handler, target, "gzip")
	if answer.Code != http.StatusNotFound {
		t.Fatalf("GET %s: status=%d body=%s, want 404", target, answer.Code, answer.Body.String())
	}
	if answer.Body.Len() >= compressibleMinimum {
		t.Fatalf("GET %s answers %d bytes, which is over the %d threshold this test must be under", target, answer.Body.Len(), compressibleMinimum)
	}
	if got := answer.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("GET %s under gzip: Content-Encoding = %q, want none under the threshold", target, got)
	}
	if !bytes.Equal(answer.Body.Bytes(), answerUnder(t, handler, target, "").Body.Bytes()) {
		t.Errorf("GET %s under gzip is not the answer the same request gets without the header", target)
	}
}

func TestADownloadIsNotCompressed(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := issueWithComments(t, handler, "DOWN", 0)
	pixels := strings.Repeat("pixels, and plenty of them, all alike. ", 100)
	uploaded := uploadImage(t, handler, issue, "picture.png", pixels)
	target := "/api/v1/issues/" + issue + "/artifacts/" + uploaded.Artifact.Slug + "/versions/1"

	answer := answerUnder(t, handler, target, "gzip")
	if answer.Code != http.StatusOK {
		t.Fatalf("download: status=%d body=%s", answer.Code, answer.Body.String())
	}
	if got := answer.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("download under gzip: Content-Encoding = %q, want none", got)
	}
	if !bytes.Equal(answer.Body.Bytes(), pngBytes(pixels)) {
		t.Errorf("download under gzip is %d bytes, want the %d stored", answer.Body.Len(), len(pngBytes(pixels)))
	}
	if got := answer.Header().Get("Content-Length"); got == "" {
		t.Error("download under gzip carries no Content-Length, which an uncompressed answer keeps")
	}
}

func TestTheLiveSocketUpgradesForACallerThatTakesGzip(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	seedHubSettings(t, rig.database)
	header := asUser("alice")
	header.Set("Accept-Encoding", "gzip")
	client := rig.dialBuild(t, "dev", header)
	client.send(t, deliverySubscribe("live", presetView(deliveryLiveTimeline, 7, "")))
	client.snapshot(t, "live")
}

func BenchmarkCompressingAnAnswer(b *testing.B) {
	handler, _, _ := newTestServer(b, testServerOptions{})
	target := "/api/v1/issues/" + issueWithComments(b, handler, "BENCH", 113) + "/comments"
	answer := answerUnder(b, handler, target, "").Body.Bytes()
	if len(answer) < 90_000 || len(answer) > 130_000 {
		b.Fatalf("the comment list is %d bytes, want about 100 KB; change the comment count", len(answer))
	}
	written := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}
	compressing := compressAnswers(written)
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Accept-Encoding", "gzip")

	measured := &countingWriter{header: http.Header{}}
	compressing(measured, request)

	b.ResetTimer()
	for range b.N {
		compressing(&countingWriter{header: http.Header{}}, request)
	}
	b.StopTimer()
	b.ReportMetric(float64(len(answer)), "bytes-plain")
	b.ReportMetric(float64(measured.written), "bytes-gzip")
}

type countingWriter struct {
	header  http.Header
	written int
}

func (w *countingWriter) Header() http.Header { return w.header }

func (w *countingWriter) Write(body []byte) (int, error) {
	w.written += len(body)
	return len(body), nil
}

func (w *countingWriter) WriteHeader(int) {}

// failAfterArmedWriter is a ResponseWriter that succeeds until armed is set, after which every
// Write fails with err. It models a connection that breaks during the gzip trailer write after
// the handler has returned.
type failAfterArmedWriter struct {
	*httptest.ResponseRecorder
	armed bool
	err   error
}

func (w *failAfterArmedWriter) Write(p []byte) (int, error) {
	if w.armed {
		return 0, w.err
	}
	return w.ResponseRecorder.Write(p)
}

// TestAGzippedAnswerWhoseTrailerFailsIsAnEarlyEnd checks that when compressingWriter.finish fails
// to write the gzip trailer after a handler returns on any route:
//   - with a live request context, compressAnswers records stream_end=write and panics with
//     http.ErrAbortHandler so the access log line marks aborted=true and stream_end=write;
//   - with a cancelled request context (client closed), it marks the client's close (status=499)
//     with no aborted and no stream_end.
//
// Base verdict: fails at the base commit (compressingWriter.finish keeps the error in w.err and
// returns normally, so both subtests log status=200 with no aborted and no stream_end).
//
//nolint:paralleltest // its rows swap the default logger (captureLog, logtest.SetDefault).
func TestAGzippedAnswerWhoseTrailerFailsIsAnEarlyEnd(t *testing.T) {
	payload := []byte(`{"text":"` + strings.Repeat("compressible-body-", 128) + `"}` + "\n")
	if len(payload) < compressibleMinimum {
		t.Fatalf("test payload is %d bytes, want at least %d", len(payload), compressibleMinimum)
	}
	trailerErr := errors.New("broken pipe writing gzip trailer")

	runCase := func(t *testing.T, cancelBeforeReturn bool) (line string, panicked any) {
		t.Helper()
		logged := captureLog(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sink := &failAfterArmedWriter{ResponseRecorder: httptest.NewRecorder(), err: trailerErr}
		handler := accesslog.Handler("/api/v1/issues/{key}/comments", compressAnswers(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write(payload); err != nil {
				t.Fatalf("write body: %v", err)
			}
			// Flush the body through gzip so only the trailer bytes remain for finish().
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Fatalf("flush body before trailer: %v", err)
			}
			sink.armed = true
			if cancelBeforeReturn {
				cancel()
			}
		}))
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues/PA-1/comments", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		return serveWith(t, handler, logged, sink, req)
	}

	t.Run("live context", func(t *testing.T) {
		line, panicked := runCase(t, false)
		if panicked != http.ErrAbortHandler {
			t.Errorf("panic = %v, want http.ErrAbortHandler", panicked)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		line, panicked := runCase(t, true)
		if panicked != nil {
			t.Errorf("panic = %v, want nil (client closed)", panicked)
		}
		if status, ok := horizontest.Field(line, "status"); !ok || status != "499" {
			t.Errorf("line %q: status=%q (%v), want 499", line, status, ok)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted=%q on client close", line, aborted)
		}
		if end, ok := horizontest.Field(line, "stream_end"); ok {
			t.Errorf("line %q: unexpected stream_end=%q on client close", line, end)
		}
	})
}
