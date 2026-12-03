package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// openAPIRepresentation is one coding of the served /api/v2 document: its bytes as they are sent,
// and the strong ETag of those bytes (RFC 9110 section 8.8.3), the quoted lowercase hex of their
// SHA-256. Each coding has its own tag, so a 304 answers only a tag of the coding it would send.
type openAPIRepresentation struct {
	body []byte
	tag  string
}

// servedOpenAPI is the server's own /api/v2 OpenAPI document (GET /api/v2/openapi). register
// keeps the mounted /api/v2 routes in it, and load renders the document of exactly those routes,
// its gzip coding and the tag of each once per server, so no request renders or compresses: main
// calls load before the server listens (Background.PrepareOpenAPI), and a server a test builds
// renders at its first request to the route. A failed render is kept and answered on each request.
type servedOpenAPI struct {
	routes []apiRoute
	once   sync.Once
	plain  openAPIRepresentation
	gzip   openAPIRepresentation
	err    error
}

// load renders the document once, logging one line with its sizes, the time it took and both
// tags, and answers the render's error on every call.
func (document *servedOpenAPI) load() error {
	document.once.Do(func() {
		started := time.Now()
		plain, err := renderV2OpenAPIDocument(document.routes)
		document.routes = nil
		if err != nil {
			document.err = err
			return
		}
		compressed, err := gzipOpenAPIDocument(plain)
		if err != nil {
			document.err = fmt.Errorf("gzip the /api/v2 OpenAPI document: %w", err)
			return
		}
		document.plain = openAPIRepresentation{body: plain, tag: fmt.Sprintf(`"%x"`, sha256.Sum256(plain))}
		document.gzip = openAPIRepresentation{body: compressed, tag: fmt.Sprintf(`"%x"`, sha256.Sum256(compressed))}
		slog.Info("dispatch: rendered the /api/v2 OpenAPI document",
			"bytes", len(plain), "gzip_bytes", len(compressed), "took_ms", time.Since(started).Milliseconds(),
			"etag", document.plain.tag, "gzip_etag", document.gzip.tag)
	})
	return document.err
}

// gzipOpenAPIDocument is the gzip coding of the plain document, at gzip.DefaultCompression since
// it is compressed once per server and sent many times (compressAnswers takes BestSpeed for the
// answers it compresses on each request). The header carries no name, comment, extra field or
// time, so two servers of one build and one setting write the same bytes and so the same tag.
func gzipOpenAPIDocument(plain []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer, err := gzip.NewWriterLevel(&buffer, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	// Leave the header's name, comment, extra field and time unset for reproducible bytes.
	if _, err := writer.Write(plain); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// ifNoneMatchMatches compares opaque tags weakly (RFC 9110 §13.1.2): W/ is ignored, but
// the quoted text is compared byte for byte. A comma inside quotes is part of the tag, and
// a backslash has no escaping role.
func ifNoneMatchMatches(lines []string, tag string) bool {
	if len(lines) == 1 && strings.Trim(lines[0], " \t") == "*" {
		return true
	}
	for _, line := range lines {
		for line != "" {
			end, quoted := 0, false
			for ; end < len(line); end++ {
				if line[end] == ',' && !quoted {
					break
				}
				if line[end] == '"' {
					quoted = !quoted
				}
			}
			candidate, _ := strings.CutPrefix(strings.Trim(line[:end], " \t"), "W/")
			if candidate == tag {
				return true
			}
			if end == len(line) {
				break
			}
			line = line[end+1:]
		}
	}
	return false
}

// getOpenAPIV2 answers GET /api/v2/openapi. It chooses the coding first, as compressAnswers would
// (AcceptsEncoding), and then compares If-None-Match with that coding's own tag: a match answers
// 304 with no body, and anything else the coding's kept bytes with Content-Encoding set on the
// gzip one, so compressAnswers passes the answer through rather than compressing it again.
func (s *server) getOpenAPIV2(w http.ResponseWriter, r *http.Request) {
	if err := s.openAPI.load(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	representation := &s.openAPI.plain
	gzip := AcceptsEncoding(r.Header.Get("Accept-Encoding"), compressedEncoding)
	if gzip {
		representation = &s.openAPI.gzip
	}
	header := w.Header()
	header.Set("Cache-Control", "max-age=300")
	header.Set("ETag", representation.tag)
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), representation.tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Type", "application/json")
	if gzip {
		header.Set("Content-Encoding", compressedEncoding)
	}
	_, _ = w.Write(representation.body)
}
