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
	root                string
	render              func(routes []core.ApiRoute, invocationsDeclared bool) ([]byte, error)
	routes              []core.ApiRoute
	invocationsDeclared bool
	join                func(rendered []byte) ([]byte, error)
	once                sync.Once
	plain               openAPIRepresentation
	gzip                openAPIRepresentation
	err                 error
}

func (document *ServedOpenAPI) load() error {
	document.once.Do(func() {
		started := time.Now()
		plain, compressed, err := servedOpenAPIRepresentations(document)
		document.routes, document.join = nil, nil
		if err != nil {
			document.err = err
			return
		}
		document.plain, document.gzip = plain, compressed
		slog.Info("dispatch: rendered an OpenAPI document", "root", document.root,
			"bytes", len(plain.body), "gzip_bytes", len(compressed.body), "took_ms", time.Since(started).Milliseconds(),
			"etag", document.plain.tag, "gzip_etag", document.gzip.tag)
	})
	return document.err
}

// renderOpenAPIRepresentations renders the document, without the modules' operations that the
// server's join adds, as JSON and as gzip, each with its strong ETag.
func renderOpenAPIRepresentations(document *ServedOpenAPI) (plain, compressed openAPIRepresentation, err error) {
	body, err := document.render(document.routes, document.invocationsDeclared)
	if err != nil {
		return plain, compressed, fmt.Errorf("emit the %s OpenAPI document: %w", document.root, err)
	}
	return openAPIRepresentationsOf(document, body)
}

// joinedOpenAPIRepresentations joins the modules' operations into the rendered document, as the
// server's join states them, and answers the result as JSON and as gzip.
func joinedOpenAPIRepresentations(document *ServedOpenAPI, rendered []byte) (plain, compressed openAPIRepresentation, err error) {
	joined, err := document.join(rendered)
	if err != nil {
		return plain, compressed, fmt.Errorf("emit the %s OpenAPI document: %w", document.root, err)
	}
	return openAPIRepresentationsOf(document, joined)
}

func openAPIRepresentationsOf(document *ServedOpenAPI, body []byte) (plain, compressed openAPIRepresentation, err error) {
	zipped, err := gzipOpenAPIDocument(body)
	if err != nil {
		return plain, compressed, fmt.Errorf("gzip the %s OpenAPI document: %w", document.root, err)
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
	s.answerOpenAPI(w, r, &s.openAPI)
}

func (s *server) getOpenAPIInternal(w http.ResponseWriter, r *http.Request) {
	s.answerOpenAPI(w, r, &s.openAPIInternal)
}

func (s *server) prepareOpenAPI() error {
	if err := s.openAPI.load(); err != nil {
		return err
	}
	return s.openAPIInternal.load()
}

func (s *server) answerOpenAPI(w http.ResponseWriter, r *http.Request, document *ServedOpenAPI) {
	if err := document.load(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	representation := &document.plain
	gzipped := core.AcceptsEncoding(r.Header.Get("Accept-Encoding"), core.CompressedEncoding)
	if gzipped {
		representation = &document.gzip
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
