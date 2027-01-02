package dispatchclient

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/tools"
)

type multipartFixture struct {
	Fields []multipartFieldFixture
	Files  []multipartFileFixture
}

type multipartFieldFixture struct {
	Name, Value string
}

type multipartFileFixture struct {
	Field, Name, ContentType string
	Body                     []byte
}

func TestSendMultipart(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/upload"
	const document = `{"paths":{"/api/v2/upload":{"post":{"requestBody":{"content":{"multipart/form-data":{"schema":{"properties":{"caption":{},"upload":{}}}}}}}}}}`
	type exchange struct {
		contentType string
		body        []byte
	}
	received := make(chan exchange, 3)
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/openapi" {
			_, _ = io.WriteString(w, document)
			return
		}
		writes.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != path {
			t.Errorf("request = %s %s, read error = %v", r.Method, r.URL.Path, err)
		}
		received <- exchange{r.Header.Get("Content-Type"), body}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := New(Options{BaseURL: server.URL, Doer: server.Client()})
	form := multipartFixture{
		Fields: []multipartFieldFixture{{Name: "caption", Value: "first"}, {Name: "caption", Value: "second"}},
		Files: []multipartFileFixture{{
			Field: "upload", Name: `résumé "a".bin`, ContentType: "application/x-fixture", Body: []byte{0, '\r', '\n', 255},
		}},
	}
	req := Request{Route: tools.Route{Method: http.MethodPost, Path: path, Document: tools.Public}, Key: "upload"}
	var first exchange
	for _, body := range []any{form, &form} {
		req.Body = body
		answer, err := client.Send(t.Context(), req, nil)
		if err != nil || answer.Status != http.StatusNoContent {
			t.Fatalf("send multipart %T = %d, %v", body, answer.Status, err)
		}
		got := <-received
		if first.body == nil {
			first = got
		} else if got.contentType != first.contentType || !bytes.Equal(got.body, first.body) {
			t.Fatal("equal multipart values produced different HTTP bodies or boundaries")
		}
	}
	media, params, err := mime.ParseMediaType(first.contentType)
	if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
		t.Fatalf("Content-Type = %q, %v", first.contentType, err)
	}
	reader := multipart.NewReader(bytes.NewReader(first.body), params["boundary"])
	for _, want := range []struct{ field, file, media, content string }{
		{"caption", "", "", "first"},
		{"caption", "", "", "second"},
		{"upload", `résumé "a".bin`, "application/x-fixture", "\x00\r\n\xff"},
	} {
		part, err := reader.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(part)
		if err != nil || part.FormName() != want.field || part.FileName() != want.file || part.Header.Get("Content-Type") != want.media || string(body) != want.content {
			t.Errorf("part = %v with body %q, error = %v; want %+v", part.Header, body, err, want)
		}
	}
	if _, err := reader.NextPart(); err != io.EOF {
		t.Fatalf("end of parts = %v, want EOF", err)
	}

	req.Body = multipartFixture{Files: []multipartFileFixture{{Field: "undeclared", Name: "up.bin"}}}
	_, err = client.Send(t.Context(), req, nil)
	refusal := requireClientError(t, err, "SERVER_REFUSED_FLAG", NotApplied, false)
	if !strings.Contains(refusal.Problem.Detail, `"undeclared"`) || writes.Load() != 2 {
		t.Errorf("undeclared part refusal = %q, writes = %d", refusal.Problem.Detail, writes.Load())
	}
}

func TestSendMultipartRejectsAnInjectedPartHeader(t *testing.T) {
	t.Parallel()
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	form := multipartFixture{Files: []multipartFileFixture{{
		Field: "upload", Name: "up.bin", ContentType: "text/plain\r\nX-Injected: yes",
	}}}
	req := Request{Route: tools.Route{Method: http.MethodPost, Path: "/upload", Document: tools.Unlisted}, Body: form}
	_, err := New(Options{BaseURL: server.URL, Doer: server.Client()}).Send(t.Context(), req, nil)
	requireClientError(t, err, "INVALID_REQUEST", NotApplied, false)
	if writes.Load() != 0 {
		t.Errorf("invalid multipart wrote %d requests", writes.Load())
	}
}
