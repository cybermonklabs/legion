package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const listAnswerCacheBytes = 64 << 20

const listAnswerEntryBytes = 256

const (
	commentListRoute   = http.MethodGet + " /api/v1/issues/{key}/comments"
	commentListV2Route = http.MethodGet + " /api/v2/issues/{key}/comments"
	eventFeedRoute     = http.MethodGet + " /api/v1/issues/{key}/events"
)

type listAnswerKey struct {
	route string
	owner string
	etag  string
	sight string
	gzip  bool
}

type listAnswerBytes []byte

type preparedListAnswer struct {
	key         listAnswerKey
	etag        string
	body        listAnswerBytes
	notModified bool
	cached      bool
	keep        bool
	private     bool
}

func (s *server) prepareListAnswer(r *http.Request, key listAnswerKey) (preparedListAnswer, bool) {
	answer := preparedListAnswer{key: key, etag: key.etag}
	if requestETagMatches(r, key.etag) {
		answer.notModified = true
		return answer, true
	}
	if s.listAnswers != nil {
		if body, held := s.listAnswers.Get(key); held {
			answer.body, answer.cached = body, true
			return answer, true
		}
	}
	return answer, false
}

func (s *server) writePreparedListAnswer(w http.ResponseWriter, answer preparedListAnswer) {
	if answer.private {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	if answer.etag != "" {
		w.Header().Set("ETag", answer.etag)
	}
	switch {
	case answer.notModified:
		w.WriteHeader(http.StatusNotModified)
	case answer.cached:
		s.listAnswers.writes.Add(1)
		writeListAnswerBytes(w, answer.key.gzip, answer.body)
	default:
		s.writeListAnswer(w, answer.key, answer.body, answer.keep)
	}
}

type listAnswerCache struct {
	*bytelru.Cache[listAnswerKey, listAnswerBytes]
	writes atomic.Uint64
}

func newListAnswerCache(bound int64) *listAnswerCache {
	return &listAnswerCache{Cache: bytelru.New[listAnswerKey, listAnswerBytes](bound)}
}

func (c *listAnswerCache) answer(w http.ResponseWriter, key listAnswerKey) bool {
	if c == nil {
		return false
	}
	kept, held := c.Get(key)
	if !held {
		return false
	}
	writeListAnswerBytes(w, key.gzip, kept)
	c.writes.Add(1)
	return true
}

func (c *listAnswerCache) keep(key listAnswerKey, body listAnswerBytes) {
	if c == nil {
		return
	}
	key.owner = strings.Clone(key.owner)
	c.PutSize(key, body, listAnswerEntrySize(key, body))
}

func listAnswerEntrySize(key listAnswerKey, body listAnswerBytes) int64 {
	return int64(cap(body)) + int64(len(key.route)+len(key.owner)+len(key.etag)+len(key.sight)) + listAnswerEntryBytes
}

func (c *listAnswerCache) answered() uint64 {
	if c == nil {
		return 0
	}
	return c.writes.Load()
}

func writeListAnswerBytes(w http.ResponseWriter, gzipped bool, body listAnswerBytes) {
	w.Header().Set("Content-Type", "application/json")
	if gzipped {
		w.Header().Set("Content-Encoding", compressedEncoding)
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write list answer failed", "error", err)
	}
}

func (s *server) writeListAnswer(w http.ResponseWriter, key listAnswerKey, encoded listAnswerBytes, ownerHeld bool) {
	body, gzipped := encoded, false
	if key.gzip && len(encoded) >= compressibleMinimum {
		compressed, err := gzipListAnswer(encoded)
		if err != nil {
			slog.Warn("dispatch: compress list answer failed", "route", key.route, "error", err)
		} else {
			body, gzipped = compressed, true
		}
	}
	s.writeKeptListAnswer(w, key, body, gzipped, ownerHeld)
}

func (s *server) writeKeptListAnswer(w http.ResponseWriter, key listAnswerKey, body listAnswerBytes, gzipped, ownerHeld bool) {
	if ownerHeld && gzipped == key.gzip {
		keepDisplayResponse(w, func() { s.listAnswers.keep(key, body) })
	}
	writeListAnswerBytes(w, gzipped, body)
}

func (s *server) pastListETag(cut asof.Cut, encoded listAnswerBytes, trees bool, schema pmdoc.Schema) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "as_of=%s\n", cut)
	_, _ = hash.Write(encoded)
	return s.listETagUnder(hash, trees, schema)
}

func encodeListAnswer(body any) (listAnswerBytes, error) {
	var encoded bytes.Buffer
	if err := json.NewEncoder(&encoded).Encode(body); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	return encoded.Bytes(), nil
}

func gzipListAnswer(encoded listAnswerBytes) (listAnswerBytes, error) {
	var compressed bytes.Buffer
	compressed.Grow(len(encoded)/8 + 64)
	writer := acquireGzip(&compressed)
	defer releaseGzip(writer)
	if _, err := writer.Write(encoded); err != nil {
		return nil, fmt.Errorf("compress the list answer: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close the compressed list answer: %w", err)
	}
	return compressed.Bytes(), nil
}

func listAnswerKeyFor(r *http.Request, route, owner, etag string) listAnswerKey {
	return listAnswerKey{
		route: route,
		owner: owner,
		etag:  etag,
		sight: listAnswerSight(r.Context()),
		gzip:  AcceptsEncoding(r.Header.Get("Accept-Encoding"), compressedEncoding),
	}
}

func listAnswerSight(ctx context.Context) string {
	viewer, held := viewerFrom(ctx)
	switch {
	case !held:
		return "unresolved"
	case access.SeesEveryRow(viewer):
		return ""
	}
	digest := sha256.New()
	for _, project := range viewer.Sees {
		digest.Write([]byte(project))
		digest.Write([]byte{0})
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func (s *server) listETag(hash hash.Hash, trees bool) string {
	return s.listETagUnder(hash, trees, pmdoc.ServedSchema())
}

func (s *server) listETagUnder(hash hash.Hash, trees bool, schema pmdoc.Schema) string {
	_, _ = fmt.Fprintf(hash, "trees=%t\nparser=%d\nschema=%q\nbuild=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), schema.Digest(), s.deps.BuildCommit)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

func answerNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	if !requestETagMatches(r, etag) {
		return false
	}
	w.WriteHeader(http.StatusNotModified)
	return true
}

func requestETagMatches(r *http.Request, etag string) bool {
	if requestAPIVersion(r) == apiV1 {
		return r.Header.Get("If-None-Match") == etag
	}
	return ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag)
}
