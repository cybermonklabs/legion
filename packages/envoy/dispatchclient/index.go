package dispatchclient

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/dispatchwire/tools"
)

// NewIndex keeps the public and internal Dispatch OpenAPI documents independently. The
// Cache directory in opts, when set, lets separate calls reuse a document and its validator.
func NewIndex(opts Options) Index { return newRouteIndex(opts.defaults()) }

type routeIndex struct {
	opts    Options
	mu      sync.Mutex
	kept    map[tools.Document]*cachedDocument
	fetched map[tools.Document]bool
}

type cachedDocument struct {
	ETag    string          `json:"etag,omitempty"`
	Body    json.RawMessage `json:"body"`
	doc     Document
	missing bool
}

func newRouteIndex(opts Options) *routeIndex {
	return &routeIndex{opts: opts, kept: make(map[tools.Document]*cachedDocument), fetched: make(map[tools.Document]bool)}
}

func (i *routeIndex) Check(ctx context.Context, route tools.Route, queryKeys, bodyMembers []string) error {
	if route.Document == tools.Unlisted {
		return nil
	}
	if route.Document != tools.Public && route.Document != tools.Internal {
		return localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, fmt.Sprintf("unknown OpenAPI document %q", route.Document))
	}
	kept := i.load(route.Document)
	if kept != nil && kept.check(route, queryKeys, bodyMembers) == nil {
		return nil
	}
	ctx, cancel := i.opts.callContext(ctx)
	defer cancel()
	fresh, err := i.refresh(ctx, route.Document, kept)
	if err != nil {
		return err
	}
	return fresh.check(route, queryKeys, bodyMembers)
}

func (c *cachedDocument) check(route tools.Route, queryKeys, bodyMembers []string) error {
	if c.missing {
		return nil
	}
	op, ok := c.doc.Operation(route.Method, route.Path)
	if !ok {
		return localError("SERVER_LACKS_OPERATION", http.StatusNotFound, NotApplied, false,
			fmt.Sprintf("the server's OpenAPI document does not declare %s %s", route.Method, route.Path))
	}
	for _, names := range []struct {
		kind     string
		actual   []string
		declared []string
	}{{"query key", queryKeys, op.QueryKeys}, {"request body member", bodyMembers, op.BodyMembers}} {
		for _, name := range names.actual {
			if !slices.Contains(names.declared, name) {
				return localError("SERVER_REFUSED_FLAG", http.StatusBadRequest, NotApplied, false,
					fmt.Sprintf("the server's OpenAPI document does not declare %s %q for %s %s", names.kind, name, route.Method, route.Path))
			}
		}
	}
	return nil
}

func (i *routeIndex) refresh(ctx context.Context, name tools.Document, kept *cachedDocument) (*cachedDocument, error) {
	req, err := i.opts.request(ctx, http.MethodGet, string(name), nil)
	if err != nil {
		return nil, err
	}
	if kept != nil && kept.ETag != "" {
		req.Header.Set("If-None-Match", kept.ETag)
	}
	resp, err := Retry(ctx, i.opts.Doer, i.opts.Clock, req)
	answer, err := readAnswer(resp, err, http.MethodGet, false)
	if err != nil {
		return nil, err
	}
	switch answer.Status {
	case http.StatusNotModified:
		if kept != nil && kept.ETag != "" {
			i.remember(name, kept)
			return kept, nil
		}
		return nil, localError("INVALID_OPENAPI", http.StatusBadGateway, NotApplied, false, "the server returned 304 for an OpenAPI document without a cached validator")
	case http.StatusNotFound:
		missing := &cachedDocument{missing: true}
		i.remember(name, missing)
		return missing, nil
	case http.StatusOK:
		parsed, err := ParseDocument(answer.Body)
		if err != nil {
			return nil, localError("INVALID_OPENAPI", http.StatusBadGateway, NotApplied, false, fmt.Sprintf("read %s: %v", name, err))
		}
		fresh := &cachedDocument{ETag: answer.Header.Get("ETag"), Body: answer.Body, doc: parsed}
		i.remember(name, fresh)
		i.store(name, fresh)
		return fresh, nil
	default:
		if answer.Status < 400 {
			return nil, localError("INVALID_OPENAPI", http.StatusBadGateway, NotApplied, false, fmt.Sprintf("read %s: unexpected HTTP %d", name, answer.Status))
		}
		refusal := problemOf(answer, http.MethodGet)
		refusal.Sent = false
		return nil, refusal
	}
}

func (i *routeIndex) remember(name tools.Document, doc *cachedDocument) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.kept[name] = doc
	i.fetched[name] = true
}

func (i *routeIndex) served(name tools.Document) *cachedDocument {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.fetched[name] {
		return nil
	}
	return i.kept[name]
}

func (i *routeIndex) load(name tools.Document) *cachedDocument {
	i.mu.Lock()
	defer i.mu.Unlock()
	if kept := i.kept[name]; kept != nil {
		return kept
	}
	if i.opts.Cache == "" {
		return nil
	}
	data, err := os.ReadFile(i.cachePath(name))
	if err != nil {
		return nil
	}
	var cached cachedDocument
	if err := json.Unmarshal(data, &cached); err != nil {
		return nil
	}
	cached.doc, err = ParseDocument(cached.Body)
	if err != nil {
		return nil
	}
	i.kept[name] = &cached
	return &cached
}

func (i *routeIndex) store(name tools.Document, cached *cachedDocument) {
	if i.opts.Cache == "" {
		return
	}
	data, err := json.Marshal(cached)
	if err != nil || os.MkdirAll(i.opts.Cache, 0700) != nil {
		return
	}
	file, err := os.CreateTemp(i.opts.Cache, ".dispatch-openapi-*")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr == nil && closeErr == nil {
		_ = os.Rename(file.Name(), i.cachePath(name))
	}
}

func (i *routeIndex) cachePath(name tools.Document) string {
	sum := sha256.Sum256([]byte(i.opts.BaseURL + string(name)))
	return filepath.Join(i.opts.Cache, fmt.Sprintf("dispatch-openapi-%x.json", sum))
}
