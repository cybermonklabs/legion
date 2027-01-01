package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

type openAPIRepresentation struct {
	body []byte
	tag  string
}

type ServedOpenAPI struct {
	routes              []core.ApiRoute
	invocationsDeclared bool
	once                sync.Once
	plain               openAPIRepresentation
	gzip                openAPIRepresentation
	err                 error
}

func (document *ServedOpenAPI) load() error {
	document.once.Do(func() {
		started := time.Now()
		plain, compressed, err := servedOpenAPIRepresentations(document.routes, document.invocationsDeclared)
		document.routes = nil
		if err != nil {
			document.err = err
			return
		}
		document.plain, document.gzip = plain, compressed
		slog.Info("dispatch: rendered the /api/v2 OpenAPI document",
			"bytes", len(plain.body), "gzip_bytes", len(compressed.body), "took_ms", time.Since(started).Milliseconds(),
			"etag", document.plain.tag, "gzip_etag", document.gzip.tag)
	})
	return document.err
}

// renderServedOpenAPI renders the /api/v2 document that a server with these routes serves, as
// JSON and as gzip, each with its strong ETag.
func renderServedOpenAPI(routes []core.ApiRoute, invocationsDeclared bool) (plain, compressed openAPIRepresentation, err error) {
	body, err := renderV2OpenAPIDocument(routes, invocationsDeclared)
	if err != nil {
		return plain, compressed, err
	}
	zipped, err := gzipOpenAPIDocument(body)
	if err != nil {
		return plain, compressed, fmt.Errorf("gzip the /api/v2 OpenAPI document: %w", err)
	}
	return openAPIRepresentation{body: body, tag: fmt.Sprintf(`"%x"`, sha256.Sum256(body))},
		openAPIRepresentation{body: zipped, tag: fmt.Sprintf(`"%x"`, sha256.Sum256(zipped))}, nil
}

func gzipOpenAPIDocument(plain []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer, err := gzip.NewWriterLevel(&buffer, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := writer.Write(plain); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func (s *server) getOpenAPIV2(w http.ResponseWriter, r *http.Request) {
	if err := s.openAPI.load(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	representation := &s.openAPI.plain
	gzipped := core.AcceptsEncoding(r.Header.Get("Accept-Encoding"), core.CompressedEncoding)
	if gzipped {
		representation = &s.openAPI.gzip
	}
	header := w.Header()
	header.Set("Cache-Control", "max-age=300")
	header.Set("ETag", representation.tag)
	if requestkit.CallerAllowsNotModified(r) && core.IfNoneMatchMatches(r.Header.Values("If-None-Match"), representation.tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Type", "application/json")
	if gzipped {
		header.Set("Content-Encoding", core.CompressedEncoding)
	}
	_, _ = w.Write(representation.body)
}
