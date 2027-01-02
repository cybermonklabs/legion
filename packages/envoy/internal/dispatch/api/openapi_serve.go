package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/dispatchops/routeindex"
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
	join                func(root string, rendered []byte) ([]byte, error)
	once                sync.Once
	plain               openAPIRepresentation
	gzip                openAPIRepresentation
	err                 error
}

func (document *ServedOpenAPI) load() error {
	document.once.Do(func() {
		started := time.Now()
		plain, err := document.render(document.routes, document.invocationsDeclared)
		if err == nil && document.join != nil {
			plain, err = document.join(document.root, plain)
		}
		document.routes, document.join = nil, nil
		if err != nil {
			document.err = fmt.Errorf("emit the %s OpenAPI document: %w", document.root, err)
			return
		}
		compressed, err := gzipOpenAPIDocument(plain)
		if err != nil {
			document.err = fmt.Errorf("gzip the %s OpenAPI document: %w", document.root, err)
			return
		}
		document.plain = openAPIRepresentation{body: plain, tag: fmt.Sprintf(`"%x"`, sha256.Sum256(plain))}
		document.gzip = openAPIRepresentation{body: compressed, tag: fmt.Sprintf(`"%x"`, sha256.Sum256(compressed))}
		slog.Info("dispatch: rendered an OpenAPI document", "root", document.root,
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

func (s *server) getOpenAPIInternal(w http.ResponseWriter, r *http.Request) {
	answer, err := s.openAPIInternal.answer(r.Context(), r.Header)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for name, value := range map[string]string{
		"Cache-Control": answer.CacheControl, "ETag": answer.ETag,
		"Content-Type": answer.ContentType, "Content-Encoding": answer.ContentEncoding,
	} {
		if value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(answer.Status)
	if answer.Status == http.StatusOK {
		_, _ = w.Write(answer.Body)
	}
}

func (s *server) prepareOpenAPI() error {
	if err := s.openAPI.load(); err != nil {
		return err
	}
	return s.openAPIInternal.load()
}

func (document *ServedOpenAPI) answer(ctx context.Context, headers http.Header) (*routeindex.DocumentAnswer, error) {
	if err := document.load(); err != nil {
		return nil, err
	}
	representation, encoding := &document.plain, ""
	if core.AcceptsEncoding(headers.Get("Accept-Encoding"), core.CompressedEncoding) {
		representation, encoding = &document.gzip, core.CompressedEncoding
	}
	answer := &routeindex.DocumentAnswer{Status: http.StatusNotModified, CacheControl: "max-age=300", ETag: representation.tag}
	if requestkit.CallerAllowsNotModified(ctx, headers) && core.IfNoneMatchMatches(headers.Values("If-None-Match"), representation.tag) {
		return answer, nil
	}
	answer.Status, answer.ContentType, answer.ContentEncoding, answer.Body = http.StatusOK, "application/json", encoding, representation.body
	return answer, nil
}
