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
	passProjectedAnswer(w)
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
		s.listAnswers.keep(key, body)
	}
	writeListAnswerBytes(w, gzipped, body)
}

func (s *server) writePastListAnswer(w http.ResponseWriter, r *http.Request, cut asof.Cut, encoded listAnswerBytes, trees bool) {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "as_of=%s\n", cut)
	_, _ = hash.Write(encoded)
	if answerNotModified(w, r, s.listETag(hash, trees)) {
		return
	}
	writeListAnswerBytes(w, false, encoded)
}

func encodeListAnswer(ctx context.Context, body any) (listAnswerBytes, error) {
	var encoded bytes.Buffer
	if err := json.NewEncoder(&encoded).Encode(body); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	redacted, _, err := redactHiddenActors(ctx, encoded.Bytes())
	if err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	return redacted, nil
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
	case viewerSeesEveryRow(viewer):
		return ""
	}
	digest := sha256.New()
<<<<<<< 05a4f6ee
	_, _ = fmt.Fprintf(digest, "person=%q\nsession=%q\nopen=%t\nrestricted=%t\nall=%t\nheld_to=%q\nprivate=%t\nprojects=%q\nevery_project=%t\nlisted=%q\ncredential=%s\n",
		viewer.Person, viewer.Session, viewer.Open, viewer.Restricted, viewer.All, viewer.HeldTo,
		viewer.AnyPrivate, viewer.Sees, viewer.EveryProject, viewer.Lists, credential)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	_, _ = fmt.Fprintf(digest, "person=%q\nsession=%q\nopen=%t\nrestricted=%t\nall=%t\nheld_to=%q\nprivate=%t\nprojects=%q\nlisted=%q\ncredential=%s\n",
		viewer.Person, viewer.Session, viewer.Open, viewer.Restricted, viewer.All, viewer.HeldTo,
		viewer.AnyPrivate, viewer.Sees, viewer.Lists, credential)
=======
	for _, project := range viewer.Sees {
		digest.Write([]byte(project))
		digest.Write([]byte{0})
	}
	_, _ = fmt.Fprintf(digest, "restricted=%t\nheld_to=%q\n", viewer.Restricted, viewer.HeldTo)
>>>>>>> origin/legion/i19-e812
	return hex.EncodeToString(digest.Sum(nil))
}

func (s *server) listETag(hash hash.Hash, trees bool) string {
	_, _ = fmt.Fprintf(hash, "trees=%t\nparser=%d\nbuild=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), s.deps.BuildCommit)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

func answerNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	var matches bool
	if requestAPIVersion(r) == apiV1 {
		matches = r.Header.Get("If-None-Match") == etag
	} else {
		matches = ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag)
	}
	if !matches {
		return false
	}
	w.WriteHeader(http.StatusNotModified)
	return true
}
