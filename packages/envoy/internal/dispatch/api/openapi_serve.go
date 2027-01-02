package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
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
		plain, err := document.render(document.routes, document.invocationsDeclared)
		if err == nil && document.join != nil {
			plain, err = document.join(plain)
		}
		document.routes, document.join = nil, nil
		if err != nil {
			document.err = fmt.Errorf("emit the %s OpenAPI document: %w", document.root, err)
			return
		}
		if document.root == core.VersionPrefix(core.ApiV2) {
			plain, err = withoutDurableReportRouteForPlant(plain)
			if err != nil {
				document.err = err
				return
			}
			slog.Info("row93 plant: omitted durable report PUT from the public OpenAPI document")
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

func withoutDurableReportRouteForPlant(data []byte) ([]byte, error) {
	const reportPath = "/api/v2/issues/{key}/runs/{run}/reports"
	const bindingPath = "/api/v2/issues/{key}/runs/{run}/launches/{number}"
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	var paths map[string]json.RawMessage
	if err := json.Unmarshal(document["paths"], &paths); err != nil {
		return nil, err
	}
	var route map[string]json.RawMessage
	if err := json.Unmarshal(paths[reportPath], &route); err != nil {
		return nil, err
	}
	if route["put"] == nil || paths[bindingPath] == nil {
		return nil, fmt.Errorf("row93 plant: expected both the durable report PUT and its launch binding")
	}
	delete(route, "put")
	if len(route) == 0 {
		delete(paths, reportPath)
	} else {
		body, err := json.Marshal(route)
		if err != nil {
			return nil, err
		}
		paths[reportPath] = body
	}
	body, err := json.Marshal(paths)
	if err != nil {
		return nil, err
	}
	document["paths"] = body
	return json.Marshal(document)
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
