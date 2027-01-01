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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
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
		plain, err := renderV2OpenAPIDocument(document.routes, document.invocationsDeclared)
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
